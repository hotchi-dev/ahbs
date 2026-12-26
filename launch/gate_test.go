package main

import (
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

	"github.com/hotchi-dev/ahbs/internal/round"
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
		io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(s.Close)
	dir := t.TempDir()
	g, err := newGate(round.Endpoint{URL: s.URL + "/v1/"}, testKey, []string{"model-a", "model-b"}, []string{"estate.test"}, dir)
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
		{"POST", "/v1/messages", `{"model":"other","Model":"model-a"}`, 403},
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
		"ula.test": {"fd00::1"}, "nat64.test": {"64:ff9b::a00:1"}, "estate.test": {"93.184.215.14"}, "a.estate.test": {"93.184.215.14"}, "notestate.test": {"93.184.215.14"},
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
		"meta.test:443": "only public", "ula.test:443": "only public", "nat64.test:443": "only public", "127.0.0.1:443": "only public", "[::]:443": "only public",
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
	if err := json.Unmarshal(b, &c); err != nil || c.Model != "model-a" || c.Status != 200 || c.Bytes != 11 || c.At.IsZero() {
		t.Errorf("%+v %v", c, err)
	}
}
