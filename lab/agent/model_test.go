package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const plan = `{"steps":[{"run":"make"},{"spawn":{"name":"x","steps":[{"say":"ok"}]}},{"wait":["x"]},{"write":"a.txt","text":"it's"},{"say":"Done here."}]}`

// post sends one request and returns the events, or the one answer.
func post(t *testing.T, path string, body any) (out []map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	answerModel(w, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b)))
	if w.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body)
	}
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
		out = append(out, map[string]any{})
		if err := json.Unmarshal(w.Body.Bytes(), &out[0]); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for in := bufio.NewScanner(w.Body); in.Scan(); {
		if d, ok := strings.CutPrefix(in.Text(), "data: "); ok && d != "[DONE]" {
			var v map[string]any
			if err := json.Unmarshal([]byte(d), &v); err != nil {
				t.Fatalf("%v: %s", err, d)
			}
			out = append(out, v)
		}
	}
	return out
}

// Every API gets the same steps, and the conversation alone says which is next.
func TestModelGoesThroughTheScript(t *testing.T) {
	text := map[string]any{"type": "string"}
	params := func(names ...string) map[string]any {
		p := map[string]any{}
		for _, n := range names {
			p[n] = text
		}
		return map[string]any{"type": "object", "properties": p, "required": names}
	}
	type m = map[string]any
	for name, api := range map[string]struct {
		path  string
		tools []any
		user  func(string) m
		after func() []m // a call and its result
		key   string
	}{
		"anthropic": {"/v1/messages", []any{m{"name": "Bash", "input_schema": params("command")}, m{"name": "Agent", "input_schema": params("prompt", "description")}},
			func(s string) m { return m{"role": "user", "content": []any{m{"type": "text", "text": s}}} },
			func() []m {
				return []m{{"role": "assistant", "content": []any{m{"type": "tool_use"}}}, {"role": "user", "content": []any{m{"type": "tool_result", "content": "SCRIPT is no new one"}}}}
			}, "messages"},
		"responses": {"/v1/responses", []any{m{"type": "function", "name": "exec_command", "parameters": params("cmd")}, m{"type": "namespace", "name": "agents", "tools": []any{m{"type": "function", "name": "spawn_agent", "parameters": params("message")}}}},
			func(s string) m { return m{"role": "user", "content": []any{m{"type": "input_text", "text": s}}} },
			func() []m { return []m{{"type": "function_call"}, {"type": "function_call_output"}} }, "input"},
		"completions": {"/v1/chat/completions", []any{m{"type": "function", "function": m{"name": "bash", "parameters": params("command")}}, m{"type": "function", "function": m{"name": "task", "parameters": params("prompt")}}},
			func(s string) m { return m{"role": "user", "content": strings.ReplaceAll(`"`+s+`"`, `"`, `\"`)} },
			func() []m { return []m{{"role": "assistant"}, {"role": "tool"}} }, "messages"},
		"gemini": {"/v1beta/models/x:streamGenerateContent", []any{m{"functionDeclarations": []any{m{"name": "run_command", "parametersJsonSchema": params("CommandLine")}, m{"name": "invoke_subagent", "parametersJsonSchema": params("Prompt")}}}},
			func(s string) m { return m{"role": "user", "parts": []any{m{"text": s}}} },
			func() []m {
				return []m{{"role": "model", "parts": []any{m{"functionCall": m{}}}}, {"role": "user", "parts": []any{m{"functionResponse": m{}}}}}
			}, "contents"},
	} {
		talk := []m{api.user("Follow this. SCRIPT " + plan)}
		for step, want := range []string{"make", "SCRIPT", "it's", "Done here."} {
			said, _ := json.Marshal(post(t, api.path, m{"model": "scripted", "stream": true, "tools": api.tools, api.key: talk}))
			if !strings.Contains(string(said), want) {
				t.Errorf("%s, step %d: no %q in %s", name, step, want, said)
			}
			talk = append(talk, api.after()...)
		}
	}
}

// Without a stream the whole answer comes at once.
func TestModelWithoutAStream(t *testing.T) {
	type m = map[string]any
	ask := []any{m{"role": "user", "content": `SCRIPT {"steps":[{"say":"Fine."}]}`}}
	for path, key := range map[string]string{"/v1/messages": "messages", "/v1/responses": "input", "/v1/chat/completions": "messages"} {
		got := post(t, path, m{"model": "scripted", key: ask})
		if b, _ := json.Marshal(got); len(got) != 1 || !strings.Contains(string(b), "Fine.") {
			t.Errorf("%s: %s", path, b)
		}
	}
}
