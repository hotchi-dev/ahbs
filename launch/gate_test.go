package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
	"github.com/hotchi-dev/ahbs/usage"
)

const testKey = "test-key-0123456789"

// upstream records what reaches the model service.
func upstream(t *testing.T) (*gate, *[]*http.Request, string) {
	t.Helper()
	var got []*http.Request
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		got = append(got, r)
		io.WriteString(w, `{"ok":true,"usage":{"input_tokens":7,"output_tokens":3}}`)
	}))
	t.Cleanup(s.Close)
	dir := t.TempDir()
	g, err := newGate(round.Endpoint{URL: s.URL + "/v1/"}, testKey, []string{"model-a", "model-b"}, []string{"Estate.test", "198.51.101.0/28"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	return g, &got, dir
}

func ask(g *gate, method, path, body string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://models"+path, strings.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	g.ServeHTTP(w, r)
	return w
}

func TestOnlyTheSessionsModels(t *testing.T) {
	g, got, dir := upstream(t)
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/v1/messages?beta=true", `{"model":"model-a"}`, 200},
		{"POST", "/v1/responses", `{"input":[{"model":"other"}],"model":"model-b"}`, 200},
		{"POST", "/v1beta/models/model-a:streamGenerateContent?alt=sse", `{}`, 200},
		{"GET", "/v1/models", ``, 200},
		{"POST", "/v1/messages", `{"model":"other"}`, 403},
		{"POST", "/v1/messages", `{"model":"model-a-large"}`, 403},
		{"POST", "/v1beta/models/other:generateContent", `{"model":"model-a"}`, 403},
		{"POST", "/v1/messages", `{"model":"other","model":"model-a"}`, 400}, // which one would be served?
		{"POST", "/v1/messages", `{"model":"model-a","Model":"other"}`, 400},
		{"POST", "/v1/messages", `{}`, 400},
		{"POST", "/v1/messages", `not json`, 400},
		{"GET", "/v0/management/config", ``, 404},
		{"POST", "/v1/models", `{"model":"model-a"}`, 404},
		{"DELETE", "/v1/models", ``, 404},
	} {
		before := len(*got)
		if w := ask(g, c.method, c.path, c.body); w.Code != c.want {
			t.Errorf("%s %s %s: %d, want %d", c.method, c.path, c.body, w.Code, c.want)
		}
		if passed := len(*got) > before; passed != (c.want == 200) {
			t.Errorf("%s %s %s: reached the service: %t", c.method, c.path, c.body, passed)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "models.jsonl"))
	if n := strings.Count(string(b), "\n"); n != 14 {
		t.Errorf("%d of 14 requests in the log", n)
	}
	if strings.Contains(string(b), testKey) {
		t.Error("the key is in the log")
	}
}

// Antigravity's own web search asks a small model that no lead may use itself.
func TestTheSearcherOnlySearches(t *testing.T) {
	const small, search = "/v1beta/models/" + searcher, `{"contents":[],"tools":[{"googleSearch":{}}]}`
	for _, c := range []struct {
		lead, path, body string
		want             int
	}{
		{"gemini-4-neon", small + ":generateContent", search, 200},
		{"gemini-4-neon", small + ":generateContent", `{"contents":[]}`, 403},
		{"gemini-4-neon", small + ":generateContent", `{"tools":[{"functionDeclarations":[]}]}`, 403},
		{"gemini-4-neon", small + ":generateContent", `{"tools":[{"googleSearch":{}},{"functionDeclarations":[]}]}`, 403},
		{"gemini-4-neon", small + ":generateContent", `{"tools":[{"googleSearch":{},"functionDeclarations":[]}]}`, 403},
		{"gemini-4-neon", small + ":generateContent", `not json`, 403},
		{"gemini-4-neon", small + ":streamGenerateContent", search, 403},
		{"gemini-4-neon", "/v1beta/models/gemini-3.1-flash:generateContent", search, 403},
		{"gemini-4-neon", "/v1/responses", `{"model":"` + searcher + `","tools":[{"googleSearch":{}}]}`, 403},
		{"claude-opus-5-6", small + ":generateContent", search, 403},
	} {
		g, got, _ := upstream(t)
		g.allowed = []string{c.lead}
		w := ask(g, "POST", c.path, c.body)
		if w.Code != c.want || (len(*got) == 1) != (c.want == 200) {
			t.Errorf("%s asks %s %s: %d and %d requests sent on, want %d", c.lead, c.path, c.body, w.Code, len(*got), c.want)
		}
		if c.want == 200 {
			if b, _ := io.ReadAll((*got)[0].Body); string(b) != c.body {
				t.Errorf("sent on as %s", b)
			}
		}
	}
	if r := usage.Sum([]usage.Metered{{Model: searcher, Tokens: usage.Tokens{Fresh: 1e6, Output: 1e6}}}); len(r.Rows) != 1 || !r.Rows[0].Priced || r.Rows[0].USD != 1.75 {
		t.Errorf("a search costs %+v", r.Rows)
	}
}

func TestTheKeyIsAddedHere(t *testing.T) {
	g, got, _ := upstream(t)
	body := `{"model":"model-a","x":1}`
	w := ask(g, "POST", "/v1/messages?beta=true&key=theirs", body, "Authorization", "Bearer theirs", "X-Api-Key", "theirs", "Cookie", "a=b", "Anthropic-Beta", "kept")
	if w.Code != 200 || len(*got) != 1 {
		t.Fatal(w.Code, len(*got))
	}
	r := (*got)[0]
	if a := r.Header.Get("Authorization"); a != "Bearer "+testKey {
		t.Errorf("Authorization %q", a)
	}
	if r.Header.Get("X-Api-Key") != "" || r.Header.Get("Cookie") != "" || r.URL.RawQuery != "beta=true" || r.Header.Get("Anthropic-Beta") != "kept" {
		t.Errorf("sent on: %v ?%s", r.Header, r.URL.RawQuery)
	}
	if b, _ := io.ReadAll(r.Body); string(b) != body || r.URL.Path != "/v1/messages" {
		t.Errorf("%s %s", r.URL.Path, b)
	}
}

func TestReach(t *testing.T) {
	g, _, _ := upstream(t)
	names := map[string][]string{
		"public.test": {"93.184.215.14", "2606:2800:21f:cb07:6820:80da:af6b:8b2c"}, "home.test": {"192.168.1.2"}, "mesh.test": {"100.64.0.1"},
		"mixed.test": {"93.184.215.14", "10.0.0.1"}, "loop.test": {"::1"}, "mapped.test": {"::ffff:10.0.0.1"}, "meta.test": {"169.254.169.254"},
		"ula.test": {"fd00::1"}, "nat64.test": {"64:ff9b::a00:1"}, "estate.test": {"93.184.215.14"}, "a.estate.test": {"93.184.215.14"}, "notestate.test": {"93.184.215.14"}, "blocked.test": {"198.51.101.7"},
	}
	g.resolve = func(_ context.Context, h string) (out []netip.Addr, err error) {
		if a, err := netip.ParseAddr(h); err == nil {
			return []netip.Addr{a}, nil
		}
		for _, a := range names[h] {
			out = append(out, netip.MustParseAddr(a))
		}
		if out == nil {
			err = &net.DNSError{Err: "no such host", Name: h}
		}
		return
	}
	for host, want := range map[string]string{
		"public.test:443": "", "PUBLIC.test.:443": "", "notestate.test:443": "", "public.test:22": "only port 443", "public.test": "only port 443",
		"home.test:443": "only public", "mesh.test:443": "only public", "mixed.test:443": "only public", "loop.test:443": "only public", "mapped.test:443": "only public",
		"meta.test:443": "only public", "ula.test:443": "only public", "nat64.test:443": "only public", "127.0.0.1:443": "host name", "93.184.215.14:443": "host name", "[::1]:443": "host name", "blocked.test:443": "not available",
		"estate.test:443": "not available", "A.Estate.test:443": "not available", "nowhere.test:443": "no such host",
	} {
		addrs, err := g.reach(context.Background(), host)
		if want == "" && (err != nil || len(addrs) == 0) || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v %v, want %q", host, addrs, err, want)
		}
	}
}

func TestReadKey(t *testing.T) {
	for text, want := range map[string]string{"abc\n": "abc", `{"baseURL":"x","apiKey":"def"}`: "def", "": "", `{"other":1}`: "", "two words": ""} {
		p := filepath.Join(t.TempDir(), "key")
		os.WriteFile(p, []byte(text), 0o600)
		k, err := readKey(round.Endpoint{URL: "http://x", KeyFile: p})
		if k != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q %v", text, k, err)
		}
	}
}

func TestCallsLogIsReadable(t *testing.T) {
	g, _, dir := upstream(t)
	ask(g, "POST", "/v1/responses", `{"model":"model-a"}`)
	b, _ := os.ReadFile(filepath.Join(dir, "models.jsonl"))
	var c call
	if err := json.Unmarshal(b, &c); err != nil || c.Model != "model-a" || c.Status != 200 || c.Bytes == 0 || c.At.IsZero() {
		t.Errorf("%+v %v", c, err)
	}
}

// The three services count in their own way. These are the shapes they stream.
func TestMeter(t *testing.T) {
	for name, c := range map[string]struct {
		reply string
		want  usage.Tokens
	}{
		"anthropic": {`event: message_start
data: {"type":"message_start","message":{"model":"m","usage":{"input_tokens":3,"cache_creation_input_tokens":500,"cache_read_input_tokens":9000,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":400},"output_tokens":1}}}

data: {"type":"content_block_delta","delta":{"text":"the \\"usage\\" of words"}}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":3,"cache_creation_input_tokens":500,"cache_read_input_tokens":9000,"output_tokens":42}}
`, usage.Tokens{Fresh: 3, CacheRead: 9000, CacheWrite: 100, CacheWriteLong: 400, Output: 42}},
		"openai": {`data: {"type":"response.created","response":{"usage":null}}

data: {"type":"response.completed","response":{"usage":{"input_tokens":1000,"input_tokens_details":{"cached_tokens":700},"output_tokens":50,"output_tokens_details":{"reasoning_tokens":20}}}}
`, usage.Tokens{Fresh: 300, CacheRead: 700, Output: 50, Reasoning: 20}},
		"google": {`data: {"candidates":[{}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":60}}

data: {"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":60,"candidatesTokenCount":9,"thoughtsTokenCount":5}}`, usage.Tokens{Fresh: 40, CacheRead: 60, Output: 14, Reasoning: 5}},
		"not streamed":          {`{"id":"x","usage":{"input_tokens":5,"output_tokens":6}}`, usage.Tokens{Fresh: 5, Output: 6}},
		"google, in one piece":  {"{\n  \"candidates\": [],\n  \"usageMetadata\": {\n    \"promptTokenCount\": 8,\n    \"candidatesTokenCount\": 2\n  }\n}\n", usage.Tokens{Fresh: 8, Output: 2}},
		"google, as a list":     {"[{\"usageMetadata\": {\"promptTokenCount\": 8}}\n,\r\n{\"usageMetadata\": {\"promptTokenCount\": 8, \"candidatesTokenCount\": 4}}\n]", usage.Tokens{Fresh: 8, Output: 4}},
		"cut, before any count": {"data: [DONE]\n\n", usage.Tokens{}},
		"cut, in one piece":     {`{"id":"x","usage":{"input_tokens":5,`, usage.Tokens{}},
		"cut, anthropic": {`data: {"type":"message_start","message":{"stop_reason":null,"usage":{"input_tokens":3,"output_tokens":1}}}

data: {"type":"content_block_delta","delta":{"text":"it sends \\"message_stop\\" and \\"stop_reason\\":\\"x\\" at the end"}}
`, usage.Tokens{Fresh: 3, Output: 1}},
	} {
		for _, step := range []int{1, 7, 1 << 20} { // replies arrive in pieces of any size
			var m meter
			for b := []byte(c.reply); len(b) > 0; b = b[min(step, len(b)):] {
				m.Write(b[:min(step, len(b))])
			}
			if got, whole := m.total(); got != c.want || whole == strings.HasPrefix(name, "cut") {
				t.Errorf("%s in steps of %d: %+v, whole %t, want %+v", name, step, got, whole, c.want)
			}
		}
	}
}

func TestMeteredCallsSurviveARestart(t *testing.T) {
	g, _, dir := upstream(t)
	ask(g, "POST", "/v1/responses", `{"model":"model-a"}`)
	ask(g, "POST", "/v1/responses", `{"model":"other"}`)
	again, err := newGate(round.Endpoint{URL: "http://x"}, testKey, nil, nil, dir)
	if err != nil || again.lastAnswer().IsZero() || !again.lastAnswer().Equal(g.lastAnswer()) {
		t.Errorf("last answer %v, want %v (%v)", again.lastAnswer(), g.lastAnswer(), err)
	}
	cs, _ := calls(filepath.Join(dir, "models.jsonl"))
	if r := metered(cs); len(cs) != 2 || len(r.Rows) != 1 || r.Total().Input() != 7 || r.Total().Output != 3 {
		t.Errorf("%d calls, %+v", len(cs), r)
	}
}

// Large requests of one session wait for each other.
func TestRoom(t *testing.T) {
	r := newRoom(10)
	if err := r.take(context.Background(), 8); err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() { got <- r.take(context.Background(), 5) }()
	select {
	case <-got:
		t.Fatal("more was taken than there is")
	case <-time.After(30 * time.Millisecond):
	}
	r.give(8)
	if err := <-got; err != nil || r.free != 5 {
		t.Error(err, r.free)
	}
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if r.take(ctx, 6) == nil || r.free != 5 {
		t.Error("a request that was given up took room")
	}
}

func TestLargeAndManyRequests(t *testing.T) {
	g, got, dir := upstream(t)
	r := httptest.NewRequest("POST", "http://models/v1/messages", strings.NewReader("{}"))
	r.ContentLength = largest + 1
	w := httptest.NewRecorder()
	if g.ServeHTTP(w, r); w.Code != 413 || len(*got) != 0 {
		t.Errorf("a request over the limit: %d", w.Code)
	}
	for range mostRefused + 50 {
		ask(g, "POST", "/v1/messages", `{"model":"other"}`)
	}
	ask(g, "POST", "/v1/messages", `{"model":"model-a"}`)
	cs, _ := calls(filepath.Join(dir, "models.jsonl"))
	if len(cs) != mostRefused+1 || cs[len(cs)-1].Status != 200 {
		t.Errorf("%d lines, want %d with the real call last", len(cs), mostRefused+1)
	}
	if g.busy.free != mostAnswers {
		t.Error("an answer still counts as under way")
	}
	if g.room.free != perSession {
		t.Errorf("%d bytes of room were not given back", perSession-g.room.free)
	}
}

// The memory of a request is gone when its room is free again.
func TestASentRequestLetsGo(t *testing.T) {
	freed := false
	b := &sent{from: bytes.NewReader([]byte("body")), done: func() { freed = true }}
	if b.Close(); b.from != nil || !freed {
		t.Error("the body is still held")
	}
	if _, err := b.Read(make([]byte, 1)); err == nil {
		t.Error("read after close")
	}
}

// Whatever a session sends, its logs stay readable and small.
func TestHugeNamesDoNotBreakTheLog(t *testing.T) {
	g, _, dir := upstream(t)
	ask(g, "POST", "/v1/messages", `{"model":"`+strings.Repeat("x", 3<<20)+`"}`)
	ask(g, "POST", "/"+strings.Repeat("y", 1<<20), `{}`)
	ask(g, "POST", "/v1/messages", `{"model":"model-a"}`)
	p := filepath.Join(dir, "models.jsonl")
	if i, err := os.Stat(p); err != nil || i.Size() > 4000 {
		t.Errorf("%v bytes %v", i.Size(), err)
	}
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(strings.Repeat("z", 2<<20) + "\n{\"Model\":")
	f.Close()
	if cs, err := calls(p); err != nil || len(cs) != 3 {
		t.Errorf("%d calls, %v", len(cs), err)
	}
	if _, err := newGate(round.Endpoint{URL: "http://x"}, testKey, nil, nil, dir); err != nil {
		t.Error(err)
	}
}

// Estimates and refusals are not work, and an earlier answer that arrives late
// does not move the time back.
func TestLastAnswer(t *testing.T) {
	g, _, _ := upstream(t)
	at := func(s int) time.Time { return time.Unix(int64(s), 0) }
	g.answered(call{At: at(100), Seconds: 5, Status: 200, Model: "model-a", Path: "/v1/messages"})
	g.answered(call{At: at(90), Seconds: 2, Status: 200, Model: "model-a", Path: "/v1/messages"})
	g.answered(call{At: at(200), Status: 200, Model: "model-a", Path: "/v1/messages/count_tokens"})
	g.answered(call{At: at(200), Status: 200, Model: "model-a", Path: "/v1beta/models/model-a:countTokens"})
	g.answered(call{At: at(200), Status: 429, Model: "model-a", Path: "/v1/messages"})
	g.answered(call{At: at(200), Status: 200, Path: "/v1/models"})
	if !g.lastAnswer().Equal(at(105)) {
		t.Error(g.lastAnswer())
	}
}

// What cannot be written is written later, so no tokens get lost.
func TestLogKeepsWhatItCannotWrite(t *testing.T) {
	g, _, dir := upstream(t)
	p := filepath.Join(dir, "models.jsonl")
	if err := os.MkdirAll(p+"/in-the-way", 0o755); err != nil {
		t.Fatal(err)
	}
	ask(g, "POST", "/v1/messages", `{"model":"model-a"}`)
	if err := g.log("models", nil); err == nil {
		t.Fatal("nobody would know")
	}
	os.RemoveAll(p)
	ask(g, "POST", "/v1/messages", `{"model":"model-b"}`)
	if err := g.log("models", nil); err != nil {
		t.Fatal(err)
	}
	if cs, err := calls(p); err != nil || len(cs) != 2 || cs[0].Model != "model-a" || cs[1].Model != "model-b" {
		t.Errorf("%+v %v", cs, err)
	}
}
