package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hotchi-dev/ahbs/internal/pipe"
)

// place points box at folders of the test.
func place(t *testing.T) *box {
	t.Helper()
	d := t.TempDir()
	runDir, varDir, home, work, cgroup = d+"/run", d+"/var", d+"/home", d+"/work/project", d+"/cgroup"
	for _, p := range []string{runDir, varDir, home, work, cgroup} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &box{up: make(chan struct{})}
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// launcher connects to box the way launch does and answers with its name.
func launcher(t *testing.T, name string) (drop func()) {
	t.Helper()
	c, err := net.Dial("unix", filepath.Join(runDir, "pipe.sock"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	go pipe.Serve(ctx, pipe.New(c, c, func() { c.Close() }), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "web" {
			if r.URL.Path != "/ok.test:443" {
				http.Error(w, "not allowed", http.StatusForbidden)
				return
			}
			out := http.NewResponseController(w)
			out.Flush()
			for in := bufio.NewScanner(r.Body); in.Scan(); out.Flush() {
				fmt.Fprintf(w, "echo %s\n", in.Text())
			}
			return
		}
		fmt.Fprint(w, name, " ", r.Host, r.URL.Path)
	}))
	return stop
}

func start(t *testing.T, b *box) (models, web *httptest.Server) {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(runDir, "pipe.sock"))
	if err != nil {
		t.Fatal(err)
	}
	go b.accept(l)
	models, web = httptest.NewServer(b.models()), httptest.NewServer(http.HandlerFunc(b.connect))
	t.Cleanup(func() { l.Close(); models.Close(); web.Close() })
	return
}

func get(t *testing.T, url string) string {
	t.Helper()
	r, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return string(b)
}

// When the launcher restarts, requests wait for the new one.
func TestRequestsSurviveALauncherRestart(t *testing.T) {
	b := place(t)
	models, _ := start(t, b)
	drop := launcher(t, "first")
	if s := get(t, models.URL+"/v1/models"); s != "first models/v1/models" {
		t.Fatalf("got %q", s)
	}
	drop()
	for end := time.Now().Add(3 * time.Second); b.get().Linked; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the loss was not noticed")
		}
	}
	got := make(chan string)
	go func() { got <- get(t, models.URL+"/x") }()
	select {
	case s := <-got:
		t.Fatalf("answered %q without a launcher", s)
	case <-time.After(100 * time.Millisecond):
	}
	launcher(t, "second")
	select {
	case s := <-got:
		if s != "second models/x" {
			t.Errorf("got %q", s)
		}
	case <-time.After(3 * time.Second):
		t.Error("the request never went through")
	}
}

func TestWebProxy(t *testing.T) {
	b := place(t)
	_, web := start(t, b)
	launcher(t, "l")
	ask := func(host string) (net.Conn, *bufio.Reader, *http.Response) {
		c, err := net.Dial("tcp", web.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(3 * time.Second))
		fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %[1]s\r\n\r\n", host)
		in := bufio.NewReader(c)
		r, err := http.ReadResponse(in, &http.Request{Method: "CONNECT"})
		if err != nil {
			t.Fatal(err)
		}
		return c, in, r
	}
	c, in, r := ask("ok.test:443")
	if r.StatusCode != 200 {
		t.Fatal(r.Status)
	}
	for _, w := range []string{"one", "two"} {
		fmt.Fprintln(c, w)
		if s, err := in.ReadString('\n'); s != "echo "+w+"\n" {
			t.Fatalf("sent %s, got %q %v", w, s, err)
		}
	}
	c.Close()
	if _, _, r := ask("home.test:443"); r.StatusCode != 403 {
		t.Errorf("a refused host gave %s", r.Status)
	}
	if r, err := http.Get(web.URL); err != nil || r.StatusCode != 403 {
		t.Errorf("plain http: %v %v", r, err)
	}
}

func names(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if err != nil {
			return m
		}
		b, _ := io.ReadAll(r)
		m[h.Name] = string(b)
	}
}

// clockwork runs what watches the time. The function it returns waits until
// all of that has ended.
func clockwork(b *box) func() {
	ctx, stop := context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() { b.times(ctx); close(over) }()
	return func() { stop(); <-over; b.tasks.Wait() }
}

func post(b *box, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	b.control(w, httptest.NewRequest("POST", "http://box/"+path, nil))
	return w
}

// The draft and the entry are what was there at those moments, once each.
func TestDraftAndEntry(t *testing.T) {
	b := place(t)
	put(t, work+"/main.go", "v1")
	put(t, work+"/web/node_modules/x/index.js", "big")
	put(t, work+"/target/debug/app", "big")
	put(t, work+"/targets.txt", "kept")
	for _, bad := range []string{"start", "start?draft=2s&end=1s", "start?draft=x&end=1s"} {
		if w := post(b, bad); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	if w := post(b, "start?draft=700ms&end=2s"); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if w := post(b, "start?draft=1h&end=2h"); w.Code != 409 {
		t.Errorf("a second start: %d", w.Code)
	}
	defer clockwork(b)()
	wait := func(n string) {
		for end := time.Now().Add(5 * time.Second); !slices.Contains(b.get().Copied, n); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no %s", n)
			}
		}
	}
	wait("draft")
	put(t, work+"/main.go", "v2")
	wait("entry")
	put(t, work+"/main.go", "too late")
	time.Sleep(600 * time.Millisecond)
	draft, entry := names(t, varDir+"/draft.tar.gz"), names(t, varDir+"/entry.tar.gz")
	if draft["project/main.go"] != "v1" || entry["project/main.go"] != "v2" || entry["project/targets.txt"] != "kept" {
		t.Errorf("draft %v\nentry %v", draft, entry)
	}
	for n := range entry {
		if strings.Contains(n, "node_modules") || strings.Contains(n, "/target/") {
			t.Errorf("%s was copied", n)
		}
	}
	if s := b.get(); !s.Stopped || s.Ended == nil || s.Ended.Sub(*s.End) > time.Second || len(s.Errors) > 0 || len(s.Copied) != 2 {
		t.Errorf("%+v", s)
	}
	if w := post(b, "finish"); w.Code != 200 || !b.get().Stopped || len(b.get().Copied) != 2 {
		t.Errorf("finish: %d %+v", w.Code, b.get())
	}
	// A restarted box must not start the clock again.
	raw, _ := os.ReadFile(varDir + "/state.json")
	var again State
	if err := json.Unmarshal(raw, &again); err != nil || again.Started == nil || !again.Stopped {
		t.Errorf("saved state %s %v", raw, err)
	}
}

func TestSample(t *testing.T) {
	place(t)
	put(t, cgroup+"/cpu.stat", "usage_usec 1500\nuser_usec 1\n")
	put(t, cgroup+"/memory.current", "10\n")
	put(t, cgroup+"/memory.peak", "20\n")
	put(t, cgroup+"/memory.events", "low 0\noom 5\noom_kill 3\n")
	s, err := sample()
	if err != nil || s.CPUUsec != 1500 || s.MemoryBytes != 10 || s.PeakBytes != 20 || s.OOMKills != 3 {
		t.Errorf("%+v %v", s, err)
	}
	os.Remove(cgroup + "/memory.peak")
	if _, err := sample(); err == nil {
		t.Error("a missing reading was not reported")
	}
}

// The agent's environment must lead web tools to the proxy and nothing else.
func TestEnvironment(t *testing.T) {
	t.Setenv("AHBS_WEB", "pipe")
	t.Setenv("SOME_SECRET", "x")
	e := strings.Join(environment(), "\n")
	if !strings.Contains(e, "HTTPS_PROXY=http://127.0.0.1:8318") || strings.Contains(e, "SOME_SECRET") {
		t.Error(e)
	}
	t.Setenv("AHBS_WEB", "")
	if strings.Contains(strings.Join(environment(), "\n"), "HTTPS_PROXY") {
		t.Error("a proxy without a pipe")
	}
}

// A copy that fails is not reported as done, and is tried again.
func TestAFailedCopyIsNotDone(t *testing.T) {
	b := place(t)
	put(t, work+"/a.txt", "x")
	put(t, varDir+"/draft.tar.gz.part/in-the-way", "") // the file cannot be created
	b.draft()
	if s := b.get(); len(s.Copied) != 0 || len(s.Errors) != 1 {
		t.Fatalf("%+v", s)
	}
	os.RemoveAll(varDir + "/draft.tar.gz.part")
	b.draft()
	b.draft()
	if s := b.get(); !slices.Equal(s.Copied, []string{"draft"}) || s.DraftOf == nil || time.Since(*s.DraftOf) > 5*time.Second || names(t, varDir+"/draft.tar.gz")["project/a.txt"] != "x" {
		t.Errorf("%+v", s)
	}
}

// A draft that hangs may hold up neither the entry nor the end.
func TestNothingMovesTheEnd(t *testing.T) {
	b := place(t)
	put(t, work+"/a.txt", "x")
	b.drafts.Lock() // as if it were still being copied
	if w := post(b, "start?draft=100ms&end=500ms"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	defer clockwork(b)()
	time.Sleep(1800 * time.Millisecond)
	if s := b.get(); !slices.Equal(s.Copied, []string{"entry"}) || !s.Stopped {
		t.Errorf("%+v", s)
	}
	b.drafts.Unlock()
}

// A copy has a time limit and a size limit. Too large an entry is copied again
// without its largest files.
func TestCopiesAreLimited(t *testing.T) {
	b := place(t)
	defer func(n int64) { largest = n }(largest)
	largest = 1 << 20
	raw := make([]byte, 21<<20)
	rand.Read(raw)
	put(t, work+"/big.bin", string(raw))
	put(t, work+"/main.go", "kept")
	b.finish()
	got := names(t, varDir+"/entry.tar.gz")
	if s := b.get(); !slices.Equal(s.Copied, []string{"entry"}) || got["project/main.go"] != "kept" || got["project/big.bin"] != "" || !strings.Contains(strings.Join(s.Errors, " "), "over 20 MB") {
		t.Errorf("%+v, %d files", s, len(got))
	}
	began := time.Now()
	ctx, stop := context.WithTimeout(context.Background(), time.Millisecond)
	defer stop()
	if _, err := pack(ctx, varDir+"/late.tar.gz", false); err == nil || !strings.Contains(err.Error(), "too long") || time.Since(began) > 5*time.Second {
		t.Errorf("%v after %v", err, time.Since(began))
	}
	if _, err := os.Stat(varDir + "/late.tar.gz"); err == nil {
		t.Error("half an archive has the final name")
	}
}

// Names with spaces, line breaks and leading dashes, links and empty folders.
func TestOddNamesAreCopied(t *testing.T) {
	b := place(t)
	for _, n := range []string{"a b", "-rf", "line\nbreak", "ü"} {
		put(t, filepath.Join(work, n), n)
	}
	os.Mkdir(work+"/empty", 0o755)
	os.Symlink("/etc/passwd", work+"/link")
	b.finish()
	got := names(t, varDir+"/entry.tar.gz")
	for _, n := range []string{"a b", "-rf", "line\nbreak", "ü"} {
		if got["project/"+n] != n {
			t.Errorf("%q is missing from %d files", n, len(got))
		}
	}
	if _, ok := got["project/empty/"]; !ok || got["project/link"] != "" {
		t.Errorf("the folder is there: %t, the link has %d bytes", ok, len(got["project/link"]))
	}
}

// A second launcher replaces the first, whose connection must not stay open.
func TestOnlyOneLink(t *testing.T) {
	b := place(t)
	models, _ := start(t, b)
	launcher(t, "first")
	get(t, models.URL+"/x")
	b.mu.Lock()
	old := b.conn
	b.mu.Unlock()
	launcher(t, "second")
	select {
	case <-old.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the first link is still open")
	}
	if s := get(t, models.URL+"/x"); s != "second models/x" || !b.get().Linked {
		t.Errorf("got %q", s)
	}
}

func TestTraceKeepsWhatItCannotWrite(t *testing.T) {
	d := t.TempDir()
	left, err := appendTo(d+"/no/file", []byte("one\n"))
	if err == nil || string(left) != "one\n" {
		t.Fatalf("%q %v", left, err)
	}
	left, err = appendTo(d+"/file", append(left, "two\n"...))
	if b, _ := os.ReadFile(d + "/file"); err != nil || len(left) != 0 || string(b) != "one\ntwo\n" {
		t.Errorf("%q %q %v", b, left, err)
	}
}
