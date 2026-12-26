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
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hotchi-dev/ahbs/internal/pipe"
	"github.com/hotchi-dev/ahbs/internal/round"
)

// place points box at folders of the test.
func place(t *testing.T) *box {
	t.Helper()
	d := t.TempDir()
	runDir, varDir, home, work, cgroup = d+"/run", d+"/var", d+"/home", d+"/work/project", d+"/cgroup"
	turns = varDir + "/turn.json"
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
	for _, bad := range []string{"start", "start?budget=-1s", "start?budget=x"} {
		if w := post(b, bad); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	if w := post(b, "draft"); w.Code != 409 {
		t.Errorf("a draft of nothing: %d", w.Code)
	}
	if w := post(b, "start?budget=2s"); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if w := post(b, "start?budget=2h"); w.Code != 409 {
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
	if w := post(b, "draft"); w.Code != 409 {
		t.Errorf("a draft while the lead works: %d", w.Code)
	}
	post(b, "pause")
	post(b, "draft")
	post(b, "draft")
	wait("draft")
	post(b, "turn?n=2")
	post(b, "go?n=2")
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
	if s := b.get(); !s.Stopped || s.Ended == nil || s.Used != 2*time.Second || len(s.Errors) > 0 || len(s.Copied) != 2 {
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

// The sandbox alone knows how long a lead has worked. Whatever the launcher asks,
// and however often, only work uses up the budget.
func TestWorkAndPauses(t *testing.T) {
	b := place(t)
	if w := post(b, "turn?n=2"); w.Code != 409 {
		t.Errorf("before the start: %d", w.Code)
	}
	post(b, "start?budget=1h")
	// ago makes everything that has happened so far older.
	ago := func(d time.Duration) {
		b.set(func(s *State) {
			for _, p := range []**time.Time{&s.Started, &s.Work, &s.Paused} {
				if *p != nil {
					v := (*p).Add(-d)
					*p = &v
				}
			}
			s.Since = s.Since.Add(-d)
		})
	}
	near := func(got, want time.Duration) bool { return got >= want && got < want+2*time.Second }
	check := func(what string, turn int, working bool, used, free, inTurn time.Duration) {
		t.Helper()
		var s State
		json.Unmarshal(post(b, "status").Body.Bytes(), &s)
		if s.Turn != turn || (s.Work != nil) != working || !near(s.Used, used) || !near(s.Free, free) || working && !near(time.Since(s.Since), inTurn) {
			t.Errorf("%s: turn %d for %s, working %t, used %s, free %s", what, s.Turn, time.Since(s.Since), s.Work != nil, s.Used, s.Free)
		}
	}
	const m = time.Minute
	ago(10 * m)
	check("at work", 1, true, 10*m, 0, 10*m)
	post(b, "go?n=1")
	post(b, "turn?n=1")
	check("asked to go on, though it works", 1, true, 10*m, 0, 10*m)
	if w := post(b, "turn?n=2"); w.Code != 409 {
		t.Errorf("the next turn while the lead works: %d", w.Code)
	}
	post(b, "pause")
	ago(5 * m)
	post(b, "pause")
	check("waiting", 1, false, 10*m, 0, 0)
	post(b, "turn?n=1")
	check("the same turn goes on", 1, true, 10*m, 5*m, 10*m)
	ago(2 * m)
	post(b, "pause")
	ago(8 * m)
	post(b, "turn?n=2&max=30m&grace=2m")
	post(b, "turn?n=2&max=99m")
	check("the next turn", 2, true, 12*m, 13*m, 0)
	// Its prompt did not arrive. That time is free, and the turn starts anew.
	ago(3 * m)
	post(b, "pause")
	check("nobody said go", 2, false, 12*m, 13*m, 0)
	ago(4 * m)
	post(b, "turn?n=2")
	check("the turn again", 2, true, 12*m, 20*m, 0)
	post(b, "go?n=2")
	for _, bad := range []string{"turn?n=1", "turn?n=4", "turn?n=x", "turn?n=3&max=x"} {
		if w := post(b, bad); w.Code != 409 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	var now round.Now
	raw, _ := os.ReadFile(turns)
	if json.Unmarshal(raw, &now); now.Turn != 2 || now.Max != 30*m || !near(now.Free, 20*m) {
		t.Errorf("the clock reads %s", raw)
	}
}

// The pace stays with the session from its start through its turns.
func TestPaceStays(t *testing.T) {
	b := place(t)
	for _, do := range []string{"start?budget=30m&pace=8", "go?n=1", "pause", "turn?n=2"} {
		post(b, do)
		var now round.Now
		raw, _ := os.ReadFile(turns)
		if json.Unmarshal(raw, &now); now.Pace != 8 {
			t.Errorf("after %s the clock reads %s", do, raw)
		}
	}
}

// A harness that starts again while the lead waits gets no answers.
func TestNoModelWhileTheLeadWaits(t *testing.T) {
	b := place(t)
	ask := func() int {
		w := httptest.NewRecorder()
		ctx, stop := context.WithTimeout(context.Background(), 50*time.Millisecond) // there is no launcher
		defer stop()
		b.models().ServeHTTP(w, httptest.NewRequest("POST", "http://x/v1/messages", nil).WithContext(ctx))
		return w.Code
	}
	for _, x := range []struct {
		do   string
		want int
	}{{"status", 503}, {"start?budget=1h", 503}, {"pause", 403}, {"turn?n=2", 503}} {
		if post(b, x.do); ask() != x.want {
			t.Errorf("after %s: %d", x.do, ask())
		}
	}
}

// A sandbox that goes down does not lose or gain any time.
func TestAfterACrash(t *testing.T) {
	b := place(t)
	post(b, "start?budget=1h")
	post(b, "go?n=1")
	began := time.Now().Add(-40 * time.Minute)
	b.st.Started, b.st.Work = &began, &began
	put(t, varDir+"/resources.jsonl", "{}")
	last := began.Add(10 * time.Minute) // then it was off for half an hour
	os.Chtimes(varDir+"/resources.jsonl", last, last)
	b.recover()
	if s := b.get(); s.Work != nil || !s.Broken || s.Used.Round(time.Second) != 10*time.Minute {
		t.Fatalf("%+v", s)
	}
	// It goes down again before anything else happens.
	raw, _ := os.ReadFile(varDir + "/state.json")
	again := &box{up: make(chan struct{})}
	json.Unmarshal(raw, &again.st)
	os.Chtimes(varDir+"/resources.jsonl", time.Now(), time.Now())
	again.recover()
	if s := again.get(); s.Used.Round(time.Second) != 10*time.Minute || !s.Broken {
		t.Fatalf("after a second crash: %+v", s)
	}
	post(b, "turn?n=1")
	if s := b.get(); s.Work == nil || s.Broken || s.Free.Round(time.Second) != 30*time.Minute {
		t.Errorf("%+v", s)
	}
}

// A turn whose prompt never came stops by itself.
func TestATurnOnTrial(t *testing.T) {
	b := place(t)
	defer func(d time.Duration) { onTrial = d }(onTrial)
	onTrial = 300 * time.Millisecond
	post(b, "start?budget=1h")
	post(b, "go?n=1")
	post(b, "pause")
	was := b.get().Used
	defer clockwork(b)()
	post(b, "turn?n=2")
	time.Sleep(900 * time.Millisecond)
	if s := b.get(); s.Work != nil || s.Used != was || !s.Held {
		t.Errorf("%+v", s)
	}
	post(b, "turn?n=2")
	post(b, "go?n=2")
	time.Sleep(900 * time.Millisecond)
	if s := b.get(); s.Work == nil || s.Held {
		t.Errorf("%+v", s)
	}
	// With less budget left than the trial takes, the session must not end.
	post(b, "pause")
	onTrial = time.Second
	b.set(func(s *State) { s.Used = s.Budget - 200*time.Millisecond })
	post(b, "turn?n=3")
	time.Sleep(1500 * time.Millisecond)
	if s := b.get(); s.Stopped || s.Work != nil || s.Used != s.Budget-200*time.Millisecond {
		t.Errorf("a prompt that never came ended the session: %+v", s)
	}
}

func TestBelongs(t *testing.T) {
	for status, want := range map[string]bool{"Name:\tx\nUid:\t10001\t10001\t10001\t10001\n": true, "Uid:\t10001\t0\t0\t0\n": true, "Uid:\t0\t0\t0\t0\nGid:\t10001\n": false, "": false} {
		if belongs(status, 10001) != want {
			t.Errorf("%q: want %t", status, want)
		}
	}
}

// Nobody has to be there for a turn or a session to end in time.
func TestLimitsWithoutALauncher(t *testing.T) {
	b := place(t)
	put(t, work+"/a.txt", "x")
	post(b, "start?budget=2500ms")
	defer clockwork(b)()
	post(b, "pause")
	post(b, "turn?n=2&max=300ms&grace=300ms")
	post(b, "go?n=2")
	time.Sleep(400 * time.Millisecond)
	if s := b.get(); s.Halted || s.Work == nil {
		t.Errorf("no grace: %+v", s)
	}
	time.Sleep(700 * time.Millisecond)
	s := b.get()
	if !s.Halted || s.Work != nil || s.Used < 600*time.Millisecond || s.Used > 1100*time.Millisecond {
		t.Errorf("not halted: %+v", s)
	}
	time.Sleep(2500 * time.Millisecond) // far longer than the budget, but free
	if s := b.get(); s.Stopped {
		t.Fatal("a waiting session was ended")
	}
	post(b, "turn?n=3")
	post(b, "go?n=3")
	if s := b.get(); s.Halted || s.Max != 0 {
		t.Errorf("the limit of the last turn is still there: %+v", s)
	}
	time.Sleep(3 * time.Second)
	if s := b.get(); !s.Stopped || s.Used != 2500*time.Millisecond {
		t.Errorf("not ended: %+v", s)
	}
}

// These are the processes of a real session, with a few that pretend.
func TestWhatIsT3Code(t *testing.T) {
	const runtime = "/opt/ahbs/t3-runtime/versions/0.1.17/"
	all := map[int]process{
		30: {7, "node"}, 37: {30, "/home/agent/.t3/runtime/versions/0.1.17/t3"}, 50: {37, runtime + "t3"}, 66: {50, runtime + "resource-monitor/linux-x64/t3-resource-monitor"},
		70: {50, "/usr/local/bin/claude"}, 71: {70, "node"}, 72: {70, "bash"}, 73: {72, runtime + "t3"}, 74: {1, runtime + "t3"}, 75: {50, "npm outdated"},
	}
	for pid, want := range map[int]bool{30: true, 37: true, 50: true, 66: true, 70: false, 71: false, 72: false, 73: false, 74: false, 75: false} {
		if served(all, 30, pid) != want {
			t.Errorf("%d %+v: want %t", pid, all[pid], want)
		}
	}
	if served(all, 0, 37) {
		t.Error("without a server nothing is spared")
	}
}

// Without a graphics card pages with WebGL must still draw.
func TestBrowserWithoutACard(t *testing.T) {
	place(t)
	raw, err := os.ReadFile("../image/browser.json")
	if err != nil {
		t.Fatal(err)
	}
	config, card := varDir+"/browser.json", varDir+"/renderD128"
	put(t, config, string(raw))
	put(t, card, "")
	for _, c := range []struct{ cards, want string }{{card, "--use-angle=vulkan"}, {varDir + "/none*", "--use-angle=swiftshader"}, {varDir + "/none*", "--use-angle=swiftshader"}} {
		if err := browser(c.cards, config); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(config); !json.Valid(b) || !strings.Contains(string(b), c.want) {
			t.Errorf("%s: %s", c.cards, b)
		}
	}
}

// What judges do in a sandbox is not the lead's.
func TestTally(t *testing.T) {
	var m tally
	for i, x := range []struct {
		in        Sample
		cpu, peak uint64
	}{
		{Sample{CPUUsec: 100, MemoryBytes: 5, PeakBytes: 7}, 100, 7},
		{Sample{CPUUsec: 150, MemoryBytes: 8, PeakBytes: 9}, 150, 9},
		{Sample{CPUUsec: 160, MemoryBytes: 8, PeakBytes: 9, Waiting: true}, 150, 9},
		{Sample{CPUUsec: 900, MemoryBytes: 80, PeakBytes: 90, Waiting: true, Judging: true}, 150, 9},
		{Sample{CPUUsec: 950, MemoryBytes: 10, PeakBytes: 90, Waiting: true}, 150, 9},
		{Sample{CPUUsec: 970, MemoryBytes: 12, PeakBytes: 90}, 170, 12},
		{Sample{CPUUsec: 990, MemoryBytes: 3, PeakBytes: 90}, 190, 12},
	} {
		s := x.in
		if m.lead(&s); s.CPUUsec != x.cpu || s.PeakBytes != x.peak {
			t.Errorf("sample %d: CPU %d, peak %d, want %d and %d", i, s.CPUUsec, s.PeakBytes, x.cpu, x.peak)
		}
	}
}

// Only what Git ignores is left out. Committed libraries stay, whatever their
// folders are called.
func TestPackAsksGit(t *testing.T) {
	place(t)
	for _, f := range []string{"vendor/cc/src/target/llvm.rs", "web/node_modules/kept/a.js", "target/debug/app", "web/py [1]*/__pycache__/x.pyc", "new/venv/y", "main.rs"} {
		put(t, work+"/"+f, "x")
	}
	put(t, work+"/.gitignore", "/target\n__pycache__\n")
	for _, a := range [][]string{{"init", "-q"}, {"add", "vendor", "web", "main.rs", ".gitignore"}, {"-c", "user.name=x", "-c", "user.email=x@example.invalid", "commit", "-qm", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", work}, a...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", a, out)
		}
	}
	dst := varDir + "/x.tar.gz"
	if said, err := pack(context.Background(), dst, false); err != nil {
		t.Fatal(err, said)
	}
	out, err := exec.Command("tar", "-tzf", dst).Output()
	if err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]bool{"vendor/cc/src/target/llvm.rs": true, "web/node_modules/kept/a.js": true, "new/venv/y": true, "main.rs": true, "target/debug/app": false, "__pycache__": false} {
		if got := strings.Contains(string(out), "/"+f); got != want {
			t.Errorf("%s is in the copy: %t", f, got)
		}
	}
}

// What was killed for want of memory while others were here is not the lead's.
func TestTallyOfKills(t *testing.T) {
	var m tally
	for i, x := range []struct {
		waiting   bool
		kills, is uint64
	}{{false, 1, 1}, {true, 1, 1}, {true, 4, 1}, {false, 4, 1}, {false, 6, 3}} {
		s := Sample{OOMKills: x.kills, Waiting: x.waiting}
		if m.lead(&s); s.OOMKills != x.is {
			t.Errorf("sample %d: %d, want %d", i, s.OOMKills, x.is)
		}
	}
}

func TestSweep(t *testing.T) {
	d := t.TempDir()
	put(t, d+"/a/b/secret", "x")
	os.Symlink("/etc/hostname", d+"/a/link")
	if err := sweep(os.Getuid()+1, d, "/no/such/folder"); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(d + "/a/b/secret"); err != nil {
		t.Error("it took what belongs to somebody else")
	}
	if err := sweep(os.Getuid(), d+"/a"); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(d + "/a"); err == nil {
		t.Error("something is left")
	}
}

// The judges get a copy of the draft, only while the lead waits, and leave
// nothing behind.
func TestJudges(t *testing.T) {
	b := place(t)
	court = varDir + "/court"
	put(t, work+"/main.go", "v1")
	models := func() int {
		w := httptest.NewRecorder()
		ctx, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer stop()
		b.advisers().ServeHTTP(w, httptest.NewRequest("POST", "http://x/v1/messages", nil).WithContext(ctx))
		return w.Code
	}
	post(b, "start?budget=1h")
	post(b, "go?n=1")
	if w := post(b, "judge?from=draft"); w.Code != 409 {
		t.Errorf("while the lead works: %d", w.Code)
	}
	post(b, "pause")
	if w := post(b, "judge?from=draft"); w.Code != 409 || models() != 403 {
		t.Errorf("without a draft: %d", w.Code)
	}
	b.draft()
	shared = []string{t.TempDir()}
	for range 2 { // a launcher that starts again asks again
		if w := post(b, "judge?from=draft"); w.Code != 200 || models() != 503 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if raw, _ := os.ReadFile(court + "/project/main.go"); string(raw) != "v1" {
			t.Errorf("the judges see %q", raw)
		}
		put(t, court+"/project/main.go", "judges may change it")
	}
	if w := post(b, "turn?n=2"); w.Code != 409 {
		t.Errorf("the lead goes on while they are here: %d", w.Code)
	}
	post(b, "judge?from=")
	if _, err := os.Stat(court); err == nil || models() != 403 {
		t.Error("they left something behind")
	}
	if w := post(b, "turn?n=2"); w.Code != 200 {
		t.Errorf("%d %s", w.Code, w.Body)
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

// A draft that cannot be copied is not reported as done, but it is over.
func TestAFailedCopyIsNotDone(t *testing.T) {
	b := place(t)
	put(t, work+"/a.txt", "x")
	put(t, varDir+"/draft.tar.gz.part/in-the-way", "") // the file cannot be created
	b.draft()
	if s := b.get(); len(s.Copied) != 0 || len(s.Errors) != 2 || !s.NoDraft {
		t.Fatalf("%+v", s)
	}
	b = place(t)
	put(t, work+"/a.txt", "x")
	b.draft()
	b.draft()
	if s := b.get(); s.NoDraft || !slices.Equal(s.Copied, []string{"draft"}) || names(t, varDir+"/draft.tar.gz")["project/a.txt"] != "x" {
		t.Errorf("%+v", s)
	}
}

// A draft that hangs may hold up neither the entry nor the end.
func TestNothingMovesTheEnd(t *testing.T) {
	b := place(t)
	put(t, work+"/a.txt", "x")
	b.drafts.Lock() // as if it were still being copied
	post(b, "start?budget=500ms")
	post(b, "pause")
	if w := post(b, "draft"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	post(b, "turn?n=2")
	post(b, "go?n=2")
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

// A call to an MCP server costs the lead nothing, unless a model works meanwhile.
func TestCallsAreFree(t *testing.T) {
	b := place(t)
	report := func(q string) int {
		w := httptest.NewRecorder()
		b.models().ServeHTTP(w, httptest.NewRequest("POST", "http://x"+round.CallPath+"?"+q, nil))
		return w.Code
	}
	for _, bad := range []string{"id=1&server=other", "id=1&server=code", "server=docs", "id=" + strings.Repeat("x", 201) + "&server=docs"} {
		if code := report(bad); code != 400 {
			t.Errorf("%.40s: %d", bad, code)
		}
	}
	post(b, "start?budget=1h")
	post(b, "go?n=1")
	stop := clockwork(b)
	defer func() { stop() }()
	const ms = time.Millisecond
	step := func(what string, run, want time.Duration, do, undo func()) {
		t.Helper()
		before := b.get()
		do()
		time.Sleep(run)
		undo()
		time.Sleep(300 * ms)
		after := b.get()
		got := after.Calls - before.Calls
		if got < want || got > want+want/5+40*ms || want == 0 && got != 0 {
			t.Errorf("%s: %s are free, want %s", what, got, want)
		}
		if after.Used != 0 || after.Work.Sub(*before.Work) != got || after.Free-before.Free != got || after.Since.Sub(before.Since) != got {
			t.Errorf("%s: the times do not agree: %+v", what, after)
		}
	}
	say := func(q string) func() { return func() { report(q) } }
	step("a call", 1200*ms, 1200*ms, say("id=1&server=browser"), say("id=1&server=browser&ended=1"))
	step("a short call", 90*ms, 90*ms, say("id=1&server=browser"), say("id=1&server=browser&ended=1"))
	step("a helper thinks meanwhile", 500*ms, 0, func() { b.calls.think(1); report("id=2&server=docs") }, func() { report("id=2&server=docs&ended=1"); b.calls.think(-1) })
	step("a helper thinks for a part of it", 300*ms, 300*ms, func() { b.calls.think(1); report("id=2&server=docs"); time.Sleep(200 * ms); b.calls.think(-1) }, say("id=2&server=docs&ended=1"))
	step("two calls at once", 400*ms, 400*ms, func() { report("id=3&server=docs"); report("id=4&server=browser") }, func() { report("id=3&server=docs&ended=1"); report("id=4&server=browser&ended=1") })
	// It failed and nobody said so. The agent goes on with something else.
	step("a call whose end is missing", 500*ms, 200*ms, func() { report("id=5&agent=a&server=docs"); time.Sleep(200 * ms); report("agent=a&ended=all") }, func() {})
	step("another agent goes on", 300*ms, 300*ms, func() { report("id=6&agent=a&server=docs"); report("agent=b&ended=all") }, say("agent=a&ended=all"))

	var now round.Now
	raw, _ := os.ReadFile(turns)
	if json.Unmarshal(raw, &now); now.Free != b.get().Calls || now.Free == 0 {
		t.Errorf("the clock reads %s", raw)
	}
	if all, _ := os.ReadFile(varDir + "/calls.jsonl"); strings.Count(string(all), "\n") != 14 {
		t.Errorf("the reports: %s", all)
	}
	// A turn that ends in the middle of a call loses nothing of it, and nothing of
	// the call is left for the next turn.
	before := b.get()
	stop() // nobody settles meanwhile
	report("id=7&server=docs")
	time.Sleep(400 * ms)
	post(b, "pause")
	if s := b.get(); s.Calls-before.Calls < 400*ms || s.Used+s.Calls+50*ms < time.Since(*s.Started)-time.Since(*s.Paused) {
		t.Errorf("the end of a turn took the free time back: %s of %s", s.Calls-before.Calls, s.Used)
	}
	if len(b.calls.open) != 0 || report("id=8&server=docs") != 200 || len(b.calls.open) != 0 {
		t.Error("a call of a lead that waits")
	}
	stop = clockwork(b)
}

// The budget does not run out while the lead only waits for a call.
func TestTheBudgetWaitsForACall(t *testing.T) {
	b := place(t)
	put(t, work+"/a.txt", "x")
	post(b, "start?budget=600ms")
	post(b, "go?n=1")
	defer clockwork(b)()
	b.calls.begin("1", "", time.Now(), time.Minute)
	time.Sleep(1500 * time.Millisecond)
	if s := b.get(); s.Stopped {
		t.Fatalf("it ended after %s of work", s.Used)
	}
	b.calls.end("1", "", time.Now())
	time.Sleep(1200 * time.Millisecond)
	if s := b.get(); !s.Stopped || s.Used != s.Budget {
		t.Errorf("not ended: %+v", s)
	}
}

// A call that never ends, or takes longer than a call may, is free for that long.
func TestLongCalls(t *testing.T) {
	c, at := &calls{}, time.Now()
	c.begin("1", "", at, 2*time.Minute)
	if d := c.take(at.Add(30 * time.Second)); d != 30*time.Second {
		t.Errorf("%s at first", d)
	}
	c.begin("2", "", at.Add(time.Minute), 2*time.Minute)
	if d := c.take(at.Add(time.Hour)); d != 150*time.Second {
		t.Errorf("%s in all", d)
	}
	if d := c.take(at.Add(2 * time.Hour)); d != 0 || len(c.open) != 0 {
		t.Errorf("%s afterwards", d)
	}
}

// Judges get every file, but not who made it.
func TestJudgesSeeNoAuthor(t *testing.T) {
	b := place(t)
	court = varDir + "/court"
	os.MkdirAll(court, 0o755)
	put(t, work+"/main.go", "v1")
	put(t, work+"/.gitignore", "out\n")
	put(t, work+"/out", "built")
	run := exec.Command("sh", "-c", `git init -q . && git add -A && git -c user.name="Claude Opus 5.6" -c user.email=o@example.invalid commit -qm "Work

Co-Authored-By: Claude Opus 5.6"`)
	run.Dir = work
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	post(b, "start?budget=1h")
	post(b, "pause")
	b.draft()
	if w := post(b, "judge?from=draft"); w.Code != 200 {
		t.Fatal(w.Body)
	}
	log := exec.Command("git", "-C", court+"/project", "log", "--all", "--format=%an %ae %cn %B")
	out, err := log.CombinedOutput()
	if err != nil || strings.Contains(string(out), "Opus") || strings.Count(string(out), "The entry") != 1 {
		t.Errorf("%v: %s", err, out)
	}
	if raw, _ := os.ReadFile(court + "/project/out"); string(raw) != "built" {
		t.Error("a file that Git ignores is gone")
	}
	if out, _ := exec.Command("git", "-C", court+"/project", "status", "--porcelain").Output(); len(out) != 0 {
		t.Errorf("%s", out)
	}
	post(b, "judge?from=")
}
