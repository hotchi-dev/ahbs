package main

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The scripted model lets real agent apps run without a real model. It speaks
// the APIs of Anthropic (/v1/messages), OpenAI (/v1/responses and
// /v1/chat/completions) and Gemini. The last message with "SCRIPT" and a script
// as in STANDIN.md says what to do. The conversation says how far it has come,
// so the model remembers nothing: an app that resumes with its whole history goes
// on with the next step, and one that lost some repeats it.
//
//	agent model [-listen ADDRESS]
func model(args []string) error {
	f := flag.NewFlagSet("agent model", flag.ExitOnError)
	listen := f.String("listen", "127.0.0.1:8317", "address")
	f.Parse(args)
	fmt.Fprintln(os.Stderr, "agent: the scripted model listens on", *listen)
	return http.ListenAndServe(*listen, http.HandlerFunc(answerModel))
}

// talk is a conversation in any of the APIs.
type talk struct {
	script *Script
	done   int    // tool calls that have a result since the script came
	tools  []tool // the app offers
}

type tool struct {
	Name     string
	Schema   schema
	Freeform bool   // OpenAI's tools that take plain text
	Space    string // and those it groups under a name
}

type schema struct {
	Properties map[string]struct {
		Type any
		Enum []any
	}
	Required []string
}

// move is what the model does next: one tool call, or its last words.
type move struct {
	say   string
	tool  string
	input map[string]any
	think time.Duration
}

var gemini = regexp.MustCompile(`^/v1beta/models/([^/:]+):(generateContent|streamGenerateContent|countTokens)$`)

func answerModel(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var v map[string]any
	json.Unmarshal(b, &v)
	stream, _ := v["stream"].(bool)
	name, _ := v["model"].(string)
	m := gemini.FindStringSubmatch(r.URL.Path)
	var t talk
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models"):
		reply(w, map[string]any{"object": "list", "data": []any{map[string]any{"id": "scripted", "object": "model", "type": "model", "display_name": "Scripted"}},
			"models": []any{map[string]any{"name": "models/scripted", "supportedGenerationMethods": []string{"generateContent"}}}})
		return
	case strings.HasSuffix(r.URL.Path, "/count_tokens") || m != nil && m[2] == "countTokens":
		reply(w, map[string]any{"input_tokens": len(b) / 4, "totalTokens": len(b) / 4})
		return
	case strings.HasSuffix(r.URL.Path, "/messages"):
		t = anthropic(v)
	case strings.HasSuffix(r.URL.Path, "/responses"):
		t = responses(v)
	case strings.HasSuffix(r.URL.Path, "/chat/completions"):
		t = completions(v)
	case m != nil:
		t, stream, name = google(v), m[2] == "streamGenerateContent", m[1]
	default:
		http.Error(w, "the scripted model does not know "+r.URL.Path, http.StatusNotFound)
		return
	}
	next, err := t.next()
	if err != nil {
		next = move{say: "The scripted model cannot go on: " + err.Error()}
	}
	select {
	case <-time.After(next.think):
	case <-r.Context().Done():
		return
	}
	say := sender(w, stream)
	switch {
	case m != nil:
		sayGoogle(say, next, len(b)/4)
	case strings.HasSuffix(r.URL.Path, "/messages"):
		sayAnthropic(say, next, name, len(b)/4)
	case strings.HasSuffix(r.URL.Path, "/responses"):
		sayResponses(say, next, name, t.named(next.tool), len(b)/4)
	default:
		sayCompletions(say, next, name, stream, len(b)/4)
	}
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// sender writes events, or only the last one when the app did not ask for a
// stream. An event without a name has only data.
func sender(w http.ResponseWriter, stream bool) func(event string, v any, last bool) {
	if stream {
		w.Header().Set("Content-Type", "text/event-stream")
	}
	return func(event string, v any, last bool) {
		if !stream {
			if last {
				reply(w, v)
			}
			return
		}
		if event != "" {
			fmt.Fprintf(w, "event: %s\n", event)
		}
		b, ok := v.(string)
		if !ok {
			j, _ := json.Marshal(v)
			b = string(j)
		}
		fmt.Fprintf(w, "data: %s\n\n", b)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

// heard takes a message of the user. A new script starts over.
func (t *talk) heard(text string) {
	i := strings.LastIndex(text, "SCRIPT")
	if i < 0 {
		return
	}
	text = text[i+len("SCRIPT"):]
	// OpenCode puts what comes from its command line in quotes.
	for _, x := range []string{text, strings.ReplaceAll(text, `\"`, `"`)} {
		var s Script
		if json.NewDecoder(strings.NewReader(x)).Decode(&s) == nil && len(s.Steps) > 0 {
			t.script, t.done = &s, 0
			return
		}
	}
}

var (
	shells = []string{"Bash", "bash", "shell", "exec_command", "shell_command", "run_command", "run_shell_command", "local_shell", "terminal"}
	spawns = []string{"Agent", "Task", "task", "spawn_agent", "subagent", "invoke_subagent"}
	waits  = []string{"wait_agent", "wait", "wait_for_agents"}
)

func (t talk) find(names []string) (tool, bool) {
	for _, n := range names {
		if i := slices.IndexFunc(t.tools, func(x tool) bool { return x.Name == n || strings.HasSuffix(x.Name, "."+n) }); i >= 0 {
			return t.tools[i], true
		}
	}
	return tool{}, false
}

func (t talk) named(name string) tool {
	x, _ := t.find([]string{name})
	return x
}

// next finds the step after the last one with a result. Thinking and waiting
// for a subagent that has answered already take no call of their own.
func (t talk) next() (m move, err error) {
	if t.script == nil {
		return move{say: "Ready."}, nil
	}
	left := t.done
	for _, s := range t.script.Steps {
		calls := s.Run != "" || s.Write != "" || s.Spawn != nil
		if len(s.Wait) > 0 {
			_, calls = t.find(waits)
		}
		switch {
		case s.Think > 0:
			if left == 0 {
				m.think += time.Duration(s.Think * float64(time.Second))
			}
		case s.Say != "":
			if left == 0 {
				m.say = s.Say
				return m, nil
			}
		case calls && left > 0:
			left--
		case calls:
			m.tool, m.input, err = t.call(s)
			return m, err
		}
	}
	m.say = "Done."
	return m, nil
}

func (t talk) call(s Step) (string, map[string]any, error) {
	kind, command := shells, s.Run
	switch {
	case s.Write != "":
		command = fmt.Sprintf("cat > %s <<'EOF'\n%s\nEOF", quoted(s.Write), s.Text)
	case s.Spawn != nil:
		kind = spawns
	case len(s.Wait) > 0:
		kind = waits
	}
	x, ok := t.find(kind)
	if !ok {
		var have []string
		for _, y := range t.tools {
			have = append(have, y.Name)
		}
		return "", nil, fmt.Errorf("no tool for %s among %s", s.kind(), strings.Join(have, ", "))
	}
	in := map[string]any{}
	set := func(value any, names ...string) {
		for _, n := range names {
			if p, ok := x.Schema.Properties[n]; ok {
				if _, text := value.(string); text && fmt.Sprint(p.Type) == "array" {
					value = []string{"bash", "-c", value.(string)}
				}
				in[n] = value
				return
			}
		}
	}
	if s.Spawn != nil {
		b, _ := json.Marshal(s.Spawn)
		set("SCRIPT "+string(b), "prompt", "message", "Prompt", "task", "input")
		set(s.Spawn.Name, "description", "task_name", "name")
		if p, ok := x.Schema.Properties["subagent_type"]; ok {
			in["subagent_type"] = "general-purpose"
			if x.Name == "task" { // OpenCode
				in["subagent_type"] = "general"
			}
			if len(p.Enum) > 0 {
				in["subagent_type"] = p.Enum[0]
			}
		}
		set(false, "run_in_background")
	} else if len(s.Wait) > 0 {
		set(60000, "timeout_ms")
	} else {
		set(command, "command", "cmd", "CommandLine", "input")
		set(s.kind(), "description", "toolSummary")
		if _, ok := x.Schema.Properties["Cwd"]; ok {
			in["Cwd"] = "."
		}
	}
	// Whatever else an app insists on gets a plain value of its type.
	for _, n := range x.Schema.Required {
		if _, ok := in[n]; ok {
			continue
		}
		switch p := x.Schema.Properties[n]; {
		case len(p.Enum) > 0:
			in[n] = p.Enum[0]
		case fmt.Sprint(p.Type) == "boolean" || fmt.Sprint(p.Type) == "BOOLEAN":
			in[n] = false
		case strings.EqualFold(fmt.Sprint(p.Type), "number") || strings.EqualFold(fmt.Sprint(p.Type), "integer"):
			in[n] = 5000
		default:
			in[n] = cmp.Or(s.kind(), "step")
		}
	}
	return x.Name, in, nil
}

func quoted(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// convert moves loosely typed JSON into a struct.
func convert(from, to any) error {
	b, err := json.Marshal(from)
	return errors.Join(err, json.Unmarshal(b, to))
}

func list(v any) []any { l, _ := v.([]any); return l }

func object(v any) map[string]any { m, _ := v.(map[string]any); return m }

// texts joins every text of a message, which is a string or a list of parts.
func texts(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	var out []string
	for _, p := range list(v) {
		if s, ok := object(p)["text"].(string); ok {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n")
}

func anthropic(v map[string]any) (t talk) {
	for _, x := range list(v["tools"]) {
		o := object(x)
		n, _ := o["name"].(string)
		y := tool{Name: n}
		convert(o["input_schema"], &y.Schema)
		t.tools = append(t.tools, y)
	}
	for _, x := range list(v["messages"]) {
		if o := object(x); o["role"] == "user" {
			for _, p := range list(o["content"]) {
				if object(p)["type"] == "tool_result" {
					t.done++
				}
			}
			t.heard(texts(o["content"]))
		}
	}
	return
}

func responses(v map[string]any) (t talk) {
	var take func(space string, l []any)
	take = func(space string, l []any) {
		for _, x := range l {
			o := object(x)
			n, _ := o["name"].(string)
			if inner := list(o["tools"]); len(inner) > 0 {
				take(n, inner)
				continue
			}
			y := tool{Name: cmp.Or(n, fmt.Sprint(o["type"])), Freeform: o["type"] == "custom", Space: space}
			convert(o["parameters"], &y.Schema)
			t.tools = append(t.tools, y)
		}
	}
	take("", list(v["tools"]))
	if s, ok := v["input"].(string); ok {
		t.heard(s)
	}
	for _, x := range list(v["input"]) {
		switch o := object(x); {
		case o["role"] == "user":
			t.heard(texts(o["content"]))
		case strings.HasSuffix(fmt.Sprint(o["type"]), "_call_output"):
			t.done++
		}
	}
	return
}

func completions(v map[string]any) (t talk) {
	for _, x := range list(v["tools"]) {
		o := object(object(x)["function"])
		n, _ := o["name"].(string)
		y := tool{Name: n}
		convert(o["parameters"], &y.Schema)
		t.tools = append(t.tools, y)
	}
	for _, x := range list(v["messages"]) {
		switch o := object(x); o["role"] {
		case "user":
			t.heard(texts(o["content"]))
		case "tool":
			t.done++
		}
	}
	return
}

func google(v map[string]any) (t talk) {
	for _, x := range list(v["tools"]) {
		o := object(x)
		for _, d := range append(list(o["functionDeclarations"]), list(o["function_declarations"])...) {
			n, _ := object(d)["name"].(string)
			y := tool{Name: n}
			convert(cmp.Or(object(d)["parametersJsonSchema"], object(d)["parameters"]), &y.Schema)
			t.tools = append(t.tools, y)
		}
	}
	for _, x := range list(v["contents"]) {
		o := object(x)
		for _, p := range list(o["parts"]) {
			if object(p)["functionResponse"] != nil {
				t.done++
			}
		}
		if o["role"] == "user" {
			t.heard(texts(o["parts"]))
		}
	}
	return
}

func id(kind string) string { return kind + "_" + strings.ToLower(rand.Text()[:20]) }

type say = func(event string, v any, last bool)

type o = map[string]any

func sayAnthropic(send say, m move, name string, in int) {
	usage := o{"input_tokens": in, "output_tokens": 20}
	block, delta, why := o{"type": "text", "text": ""}, o{"type": "text_delta", "text": m.say}, "end_turn"
	whole := o{"type": "text", "text": m.say}
	if m.tool != "" {
		b, _ := json.Marshal(m.input)
		tid := id("toolu")
		block, delta, why = o{"type": "tool_use", "id": tid, "name": m.tool, "input": o{}}, o{"type": "input_json_delta", "partial_json": string(b)}, "tool_use"
		whole = o{"type": "tool_use", "id": tid, "name": m.tool, "input": m.input}
	}
	msg := o{"id": id("msg"), "type": "message", "role": "assistant", "model": name, "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": usage}
	send("message_start", o{"type": "message_start", "message": msg}, false)
	send("content_block_start", o{"type": "content_block_start", "index": 0, "content_block": block}, false)
	send("content_block_delta", o{"type": "content_block_delta", "index": 0, "delta": delta}, false)
	send("content_block_stop", o{"type": "content_block_stop", "index": 0}, false)
	send("message_delta", o{"type": "message_delta", "delta": o{"stop_reason": why, "stop_sequence": nil}, "usage": usage}, false)
	last := o{"type": "message_stop"}
	msg["content"], msg["stop_reason"] = []any{whole}, why
	for k, v := range msg { // the answer without a stream, which a stream ignores
		if k != "type" {
			last[k] = v
		}
	}
	send("message_stop", last, true)
}

func sayResponses(send say, m move, name string, x tool, in int) {
	item := o{"id": id("msg"), "type": "message", "role": "assistant", "status": "completed", "content": []any{o{"type": "output_text", "text": m.say, "annotations": []any{}}}}
	if m.tool != "" {
		b, _ := json.Marshal(m.input)
		item = o{"id": id("fc"), "type": "function_call", "status": "completed", "call_id": id("call"), "name": m.tool, "arguments": string(b)}
		if x.Space != "" {
			item["namespace"] = x.Space
		}
		if x.Freeform {
			item = o{"id": id("ctc"), "type": "custom_tool_call", "status": "completed", "call_id": id("call"), "name": m.tool, "input": fmt.Sprint(m.input["input"])}
		}
	}
	r := o{"id": id("resp"), "object": "response", "created_at": time.Now().Unix(), "model": name, "status": "in_progress", "output": []any{}}
	send("response.created", o{"type": "response.created", "response": r}, false)
	send("response.output_item.added", o{"type": "response.output_item.added", "output_index": 0, "item": item}, false)
	if m.tool == "" {
		send("response.output_text.delta", o{"type": "response.output_text.delta", "item_id": item["id"], "output_index": 0, "content_index": 0, "delta": m.say}, false)
	}
	send("response.output_item.done", o{"type": "response.output_item.done", "output_index": 0, "item": item}, false)
	r["status"], r["output"] = "completed", []any{item}
	r["usage"] = o{"input_tokens": in, "input_tokens_details": o{"cached_tokens": 0}, "output_tokens": 20, "output_tokens_details": o{"reasoning_tokens": 0}, "total_tokens": in + 20}
	send("response.completed", o{"type": "response.completed", "response": r}, true)
}

func sayCompletions(send say, m move, name string, stream bool, in int) {
	part, why := o{"role": "assistant", "content": m.say}, "stop"
	if m.tool != "" {
		b, _ := json.Marshal(m.input)
		part, why = o{"role": "assistant", "content": nil, "tool_calls": []any{o{"index": 0, "id": id("call"), "type": "function", "function": o{"name": m.tool, "arguments": string(b)}}}}, "tool_calls"
	}
	usage := o{"prompt_tokens": in, "completion_tokens": 20, "total_tokens": in + 20}
	head := func(kind string, choice o) o {
		return o{"id": "chatcmpl-scripted", "object": kind, "created": time.Now().Unix(), "model": name, "choices": []any{choice}, "usage": usage}
	}
	if !stream {
		send("", head("chat.completion", o{"index": 0, "message": part, "finish_reason": why}), true)
		return
	}
	send("", head("chat.completion.chunk", o{"index": 0, "delta": part, "finish_reason": nil}), false)
	send("", head("chat.completion.chunk", o{"index": 0, "delta": o{}, "finish_reason": why}), false)
	send("", "[DONE]", true)
}

func sayGoogle(send say, m move, in int) {
	part := o{"text": m.say}
	if m.tool != "" {
		part = o{"functionCall": o{"id": id("call"), "name": m.tool, "args": m.input}}
	}
	send("", o{"candidates": []any{o{"index": 0, "content": o{"role": "model", "parts": []any{part}}, "finishReason": "STOP"}},
		"usageMetadata": o{"promptTokenCount": in, "candidatesTokenCount": 20, "totalTokenCount": in + 20}}, true)
}
