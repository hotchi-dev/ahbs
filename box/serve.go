package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hotchi-dev/ahbs/internal/pipe"
	"github.com/hotchi-dev/ahbs/internal/whole"
)

// grace is how long a session may still talk after its last tool call.
var grace = 5 * time.Minute

// State is what `box ctl status` prints. It survives a restart of box.
type State struct {
	T3      bool       // T3 Code should be running
	Started *time.Time `json:",omitempty"` // the prompt was sent
	Draft   *time.Time `json:",omitempty"` // when the draft is copied
	End     *time.Time `json:",omitempty"` // when the entry is copied
	Copied  []string   // snapshots that exist
	Stopped bool       // the agent's processes were ended
	Errors  []string   `json:",omitempty"`
	T3Exits int        // times T3 Code had to be started again
	Linked  bool       // the launcher is connected
}

type box struct {
	mu     sync.Mutex
	st     State
	link   http.RoundTripper
	conn   *pipe.Conn     // the one link uses
	up     chan struct{}  // closed while a launcher is connected
	drafts sync.Mutex     // held while the draft is copied
	ending sync.Mutex     // held while the entry is copied
	tasks  sync.WaitGroup // copies and the end, which run on the side
	start  sync.Once      // T3 Code
}

func serve(ctx context.Context) error {
	for _, d := range []string{runDir, varDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	if os.Getuid() == 0 {
		if err := os.WriteFile(settings, []byte("AHBS_WEB="+os.Getenv("AHBS_WEB")+"\nAHBS_CGROUP="+cgroup+"\n"), 0o644); err != nil {
			return err
		}
	}
	b := &box{up: make(chan struct{})}
	if raw, err := os.ReadFile(filepath.Join(varDir, "state.json")); err == nil {
		if err := json.Unmarshal(raw, &b.st); err != nil {
			return fmt.Errorf("state.json: %w", err)
		}
	}
	if err := prepareHome(); err != nil {
		return err
	}
	fail := make(chan error, 4)
	web := func(l net.Listener, err error, h http.Handler) {
		if err != nil {
			fail <- err
			return
		}
		s := &http.Server{Handler: h, ReadHeaderTimeout: time.Minute, ErrorLog: log.New(io.Discard, "", 0)}
		go func() { fail <- s.Serve(l) }()
	}
	sock := func(name string) (net.Listener, error) {
		p := filepath.Join(runDir, name)
		os.Remove(p)
		return net.Listen("unix", p) // runDir keeps the agent out
	}
	l, err := sock("pipe.sock")
	if err != nil {
		return err
	}
	go b.accept(l)
	c, err := sock("ctl.sock")
	web(c, err, http.HandlerFunc(b.control))
	m, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", modelPort))
	web(m, err, b.models())
	w, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", webPort))
	web(w, err, http.HandlerFunc(b.connect))
	go b.trace(ctx)
	go b.times(ctx)
	if b.st.T3 && !b.st.Stopped {
		b.start.Do(func() { go b.t3(ctx) })
	}
	fmt.Println("box ready")
	select {
	case err := <-fail:
		return err
	case <-ctx.Done():
		return nil
	}
}

// prepareHome fills an empty home, which may be a folder of the host.
func prepareHome() error {
	if os.Getuid() != 0 {
		return nil
	}
	for _, d := range []string{home, filepath.Dir(work), home + "/.t3"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
		if err := os.Lchown(d, agent, agent); err != nil {
			return err
		}
	}
	if err := os.Chmod("/tmp", 0o1777); err != nil {
		return err
	}
	rt := home + "/.t3/runtime"
	if _, err := os.Lstat(rt); errors.Is(err, fs.ErrNotExist) {
		return os.Symlink("/opt/ahbs/t3-runtime", rt)
	}
	return nil
}

func (b *box) set(f func(*State)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f(&b.st)
	raw, _ := json.MarshalIndent(b.st, "", "  ")
	if err := whole.Write(filepath.Join(varDir, "state.json"), raw, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "box:", err)
	}
}

func (b *box) get() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.st
	s.Linked = b.link != nil
	return s
}

func (b *box) trouble(what string, err error) {
	if err != nil {
		b.set(func(s *State) {
			if len(s.Errors) < 50 { // an agent can cause as many as it likes
				s.Errors = append(s.Errors, time.Now().UTC().Format(time.TimeOnly)+" "+what+": "+err.Error())
			}
		})
	}
}

// accept takes the newest launcher. A restarted one replaces the old.
func (b *box) accept(l net.Listener) {
	for {
		n, err := l.Accept()
		if err != nil {
			return
		}
		go b.serveLink(pipe.New(n, n, func() { n.Close() }))
	}
}

func (b *box) serveLink(c *pipe.Conn) {
	defer c.Close()
	t := pipe.Transport(c)
	// The first request opens the connection. Others may only use it after
	// that, and its loss is then noticed even when no agent asks for anything.
	r, err := t.RoundTrip(must("GET", "http://hello/"))
	if err != nil {
		return
	}
	r.Body.Close()
	b.mu.Lock()
	old := b.conn
	if b.link == nil {
		close(b.up)
	}
	b.link, b.conn = t, c
	b.mu.Unlock()
	if old != nil {
		old.Close()
	}
	<-c.Done()
	b.mu.Lock()
	if b.conn == c {
		b.link, b.conn, b.up = nil, nil, make(chan struct{})
	}
	b.mu.Unlock()
}

func must(method, url string) *http.Request {
	r, err := http.NewRequest(method, url, nil)
	if err != nil {
		panic(err)
	}
	return r
}

// RoundTrip waits for a launcher instead of failing while it restarts.
func (b *box) RoundTrip(r *http.Request) (*http.Response, error) {
	wait := time.NewTimer(3 * time.Minute)
	defer wait.Stop()
	for {
		b.mu.Lock()
		t, up := b.link, b.up
		b.mu.Unlock()
		if t != nil {
			return t.RoundTrip(r)
		}
		select {
		case <-up:
		case <-wait.C:
			return nil, errors.New("the launcher is not connected")
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
}

func (b *box) models() http.Handler {
	return &httputil.ReverseProxy{Transport: b, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme, p.Out.URL.Host, p.Out.Host = "http", "models", "models"
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "the model service is unavailable, try again", http.StatusServiceUnavailable)
		}}
}

// connect is a web proxy for HTTPS. The launcher decides what may be reached.
func (b *box) connect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "only https is available", http.StatusForbidden)
		return
	}
	in, out := io.Pipe()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	q, err := http.NewRequestWithContext(ctx, "POST", "http://web/"+r.Host, in)
	if err != nil {
		http.Error(w, "bad address", http.StatusBadRequest)
		return
	}
	res, err := b.RoundTrip(q)
	if err != nil {
		http.Error(w, "the web is unavailable, try again", http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		w.WriteHeader(res.StatusCode)
		io.Copy(w, io.LimitReader(res.Body, 1<<10))
		return
	}
	c, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer c.Close()
	io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
	go func() {
		_, err := io.Copy(out, buf)
		out.CloseWithError(err)
	}()
	io.Copy(c, res.Body)
}

func (b *box) control(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	switch strings.TrimPrefix(r.URL.Path, "/") {
	case "status":
	case "t3":
		b.set(func(s *State) { s.T3 = true })
		b.start.Do(func() { go b.t3(context.Background()) })
		// T3 Code's own commands take over its data when no server runs yet,
		// and the server then refuses to start. So nobody may be early.
		if err := listening(time.Minute); err != nil {
			http.Error(w, "T3 Code does not start: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
	case "start":
		draft, e1 := time.ParseDuration(q.Get("draft"))
		end, e2 := time.ParseDuration(q.Get("end"))
		if err := errors.Join(e1, e2); err != nil || draft <= 0 || end <= draft {
			http.Error(w, "start wants draft and end, in that order", http.StatusBadRequest)
			return
		}
		if b.get().Started != nil {
			http.Error(w, "this session has already started", http.StatusConflict)
			return
		}
		now := time.Now().UTC()
		d, e := now.Add(draft), now.Add(end)
		b.set(func(s *State) { s.Started, s.Draft, s.End = &now, &d, &e })
	case "finish":
		b.finish()
	default:
		http.Error(w, "unknown request", http.StatusNotFound)
		return
	}
	json.NewEncoder(w).Encode(b.get())
}

// The time a copy may take. The agent stands still for that of the entry.
var (
	draftTime = 10 * time.Minute
	entryTime = 10 * time.Minute
	slimTime  = 5 * time.Minute
)

// largest is the most a copy may have. The launcher takes a little more.
var largest int64 = 4 << 30

// times starts the copies when they are due and ends the session. It does not
// wait for a copy itself, so none can hold up what comes after it.
func (b *box) times(ctx context.Context) {
	var draft, entry, end atomic.Bool // under way
	next := time.Time{}
	for tick := time.NewTicker(200 * time.Millisecond); ; {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		s, now := b.get(), time.Now()
		if s.Started == nil || s.Stopped {
			continue
		}
		if now.After(*s.Draft) && now.Before(*s.End) && now.After(next) && !slices.Contains(s.Copied, "draft") && draft.CompareAndSwap(false, true) {
			next = now.Add(30 * time.Second) // when this one fails
			b.tasks.Go(func() { b.draft(); draft.Store(false) })
		}
		if now.After(*s.End) && entry.CompareAndSwap(false, true) {
			b.tasks.Go(b.entry)
		}
		if now.After(s.End.Add(grace)) && end.CompareAndSwap(false, true) {
			b.tasks.Go(b.finish)
		}
	}
}

func (b *box) draft() {
	b.drafts.Lock()
	defer b.drafts.Unlock()
	if !slices.Contains(b.get().Copied, "draft") {
		b.copy("draft", false, draftTime)
	}
}

// entry copies the project while every process of the agent stands still, so
// it is one state of the project, the one at that moment. They go on afterwards
// for a last report, which no longer changes the entry.
func (b *box) entry() {
	b.ending.Lock()
	defer b.ending.Unlock()
	if slices.Contains(b.get().Copied, "entry") {
		return
	}
	held, left := hold()
	defer func() {
		for _, p := range held {
			syscall.Kill(p, syscall.SIGCONT)
		}
	}()
	if left > 0 {
		b.trouble("copy the entry", fmt.Errorf("%d processes went on during the copy", left))
	}
	if !b.copy("entry", false, entryTime) && b.copy("entry", true, slimTime) {
		b.trouble("copy the entry", errors.New("files over 20 MB were left out"))
	}
}

// finish ends the session: first the entry, which has a time limit, then the
// agent, whatever else is going on.
func (b *box) finish() {
	b.entry()
	b.set(func(s *State) { s.Stopped = true })
	killAgent()
	b.drafts.Lock() // the caller may want the draft next
	b.drafts.Unlock()
}

// copy packs the project once and says whether the whole archive is there.
func (b *box) copy(name string, slim bool, limit time.Duration) bool {
	ctx, stop := context.WithTimeout(context.Background(), limit)
	defer stop()
	said, err := pack(ctx, filepath.Join(varDir, name+".tar.gz"), slim)
	if err != nil {
		b.trouble("copy the "+name, err)
		return false
	}
	if said != "" && name == "entry" { // files come and go while the draft is copied
		b.trouble("copy the entry", errors.New(said))
	}
	b.set(func(s *State) { s.Copied = append(s.Copied, name) })
	return true
}

// packing leaves out what a build restores and, when $2 is set, large files.
const packing = `set -o pipefail
cd "$1" || exit 9
find "$3" \( -name node_modules -o -name target -o -name .venv -o -name venv -o -name __pycache__ -o -name .pytest_cache -o -name .mypy_cache \) -prune \
  -o \( -type d -o -type l -o -type f $2 \) -print0 | tar --null --no-recursion --files-from=- --warning=no-file-changed --ignore-failed-read -cz`

type limit struct {
	w    io.Writer
	left int64
}

func (l *limit) Write(b []byte) (int, error) {
	if l.left -= int64(len(b)); l.left < 0 {
		return 0, errors.New("it is too large")
	}
	return l.w.Write(b)
}

// pack writes the project to dst and returns what tar had to say. It runs with
// the agent's rights, so links in the project lead nowhere the agent could not
// go.
func pack(ctx context.Context, dst string, slim bool) (string, error) {
	f, err := os.OpenFile(dst+".part", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	size := ""
	if slim {
		size = "-size -20000k"
	}
	c := command(ctx, "/bin/bash", "-c", strings.Replace(packing, "$2", size, 1), "pack", filepath.Dir(work), "", filepath.Base(work))
	c.Env, c.Dir = []string{"PATH=" + systemPath, "LC_ALL=C.UTF-8"}, "/"
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) } // tar and find as well
	c.WaitDelay = 2 * time.Second
	var errs bytes.Buffer
	c.Stdout, c.Stderr = &limit{f, largest}, &limit{&errs, 1 << 20}
	if err = c.Start(); err == nil {
		ours.Store(c.Process.Pid, true)
		err = c.Wait()
		ours.Delete(c.Process.Pid)
	}
	if x := new(exec.ExitError); errors.As(err, &x) && x.ExitCode() == 1 {
		err = nil // a file changed while it was read
	}
	said := string(bytes.TrimSpace(errs.Bytes()[:min(errs.Len(), 300)]))
	if ctx.Err() != nil {
		err = errors.New("it took too long")
	}
	if err = whole.Finish(f, dst, err); err != nil {
		return "", fmt.Errorf("%w: %s", err, said)
	}
	return said, nil
}

// ours has the sessions, in the sense of the kernel, of copies under way. They
// have the agent's user but are not the agent.
var ours sync.Map

// t3 keeps T3 Code running. Its log can hold a pairing link, so only root
// reads it.
func (b *box) t3(ctx context.Context) {
	for ctx.Err() == nil && !b.get().Stopped {
		f, err := os.OpenFile(filepath.Join(varDir, "t3.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			b.trouble("T3 Code log", err)
			return
		}
		c := command(ctx, "t3", "serve", "--host", "127.0.0.1", "--port", strconv.Itoa(t3Port), "--base-dir", home+"/.t3")
		c.Dir, c.Stdout, c.Stderr = filepath.Dir(work), f, f
		err = c.Run()
		f.Close()
		if b.get().Stopped {
			return
		}
		if err == nil {
			err = errors.New("it ended")
		}
		b.trouble("T3 Code", err)
		b.set(func(s *State) { s.T3Exits++ })
		time.Sleep(2 * time.Second)
	}
}

// listening waits until T3 Code's server answers and has said where it is.
func listening(limit time.Duration) error {
	for end := time.Now().Add(limit); ; time.Sleep(200 * time.Millisecond) {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", t3Port), time.Second)
		if err == nil {
			c.Close()
			if _, err = os.Stat(home + "/.t3/userdata/server-runtime.json"); err == nil {
				return nil
			}
		}
		if time.Now().After(end) {
			return err
		}
	}
}

// agents lists the agent's processes. With moving set it leaves out those that
// stand still.
func agents(moving bool) (pids []int) {
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, d := range dirs {
		i, err := os.Stat(d)
		if err != nil {
			continue
		}
		if s, ok := i.Sys().(*syscall.Stat_t); !ok || s.Uid != agent {
			continue
		}
		b, err := os.ReadFile(d + "/stat")
		end := bytes.LastIndexByte(b, ')')
		if err != nil || end < 0 {
			continue
		}
		f := strings.Fields(string(b[end+1:])) // state, parent, group, session
		if len(f) < 4 || f[0] == "Z" || f[0] == "X" || moving && f[0] == "T" {
			continue
		}
		if sid, _ := strconv.Atoi(f[3]); isOurs(sid) {
			continue
		}
		if pid, err := strconv.Atoi(filepath.Base(d)); err == nil {
			pids = append(pids, pid)
		}
	}
	return
}

func isOurs(sid int) bool { _, ok := ours.Load(sid); return ok }

func signalAgent(sig syscall.Signal) {
	if os.Getuid() == 0 {
		for _, p := range agents(false) {
			syscall.Kill(p, sig)
		}
	}
}

// hold stops the agent's processes and returns them. One that starts while it
// looks is caught by the next look. left counts those that did not stop.
func hold() (held []int, left int) {
	if os.Getuid() != 0 {
		return
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		moving := agents(true)
		if len(moving) == 0 || time.Now().After(end) {
			return held, len(moving)
		}
		for _, p := range moving {
			if !slices.Contains(held, p) {
				held = append(held, p)
			}
			syscall.Kill(p, syscall.SIGSTOP)
		}
	}
}

// killAgent ends every process of the agent's user.
func killAgent() {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL, syscall.SIGKILL} {
		if os.Getuid() != 0 || len(agents(false)) == 0 {
			return
		}
		signalAgent(sig)
		signalAgent(syscall.SIGCONT)
		time.Sleep(3 * time.Second)
	}
}

// Sample is one line of resources.jsonl, the trace the results PDF reads.
type Sample struct {
	At                              time.Time
	CPUUsec, MemoryBytes, PeakBytes uint64
	OOMKills                        uint64
	DiskBytes                       uint64 `json:",omitempty"` // every five minutes
}

// trace records a sample a second. What cannot be written, because the disk is
// full for example, is kept and written later.
func (b *box) trace(ctx context.Context) {
	var waiting []byte
	bad := 0
	report := func(err error) {
		if bad++; bad == 1 {
			b.trouble("trace", err)
		}
	}
	tick := time.NewTicker(time.Second)
	for n := 0; ; n++ {
		if s, err := sample(); err != nil {
			report(err)
		} else {
			if n%300 == 0 {
				s.DiskBytes = used(filepath.Dir(work), home)
			}
			raw, _ := json.Marshal(s)
			waiting = append(append(waiting, raw...), '\n')
		}
		left, err := appendTo(filepath.Join(varDir, "resources.jsonl"), waiting)
		if err != nil {
			report(err)
		}
		waiting = append(waiting[:0], left...)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// appendTo returns what it could not write.
func appendTo(path string, b []byte) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return b, err
	}
	n, err := f.Write(b)
	if e := f.Close(); err == nil {
		err = e
	}
	return b[n:], err
}

func sample() (Sample, error) {
	s := Sample{At: time.Now().UTC()}
	read := func(file, field string) (uint64, error) {
		raw, err := os.ReadFile(filepath.Join(cgroup, file))
		if err != nil {
			return 0, err
		}
		for l := range strings.SplitSeq(string(raw), "\n") {
			k, v, ok := strings.Cut(l, " ")
			if field == "" && !ok {
				return strconv.ParseUint(k, 10, 64)
			}
			if ok && k == field {
				return strconv.ParseUint(v, 10, 64)
			}
		}
		return 0, fmt.Errorf("%s has no %s", file, field)
	}
	var e [4]error
	s.CPUUsec, e[0] = read("cpu.stat", "usage_usec")
	s.MemoryBytes, e[1] = read("memory.current", "")
	s.PeakBytes, e[2] = read("memory.peak", "")
	s.OOMKills, e[3] = read("memory.events", "oom_kill")
	return s, errors.Join(e[:]...)
}

// used adds up the disk blocks under the folders a session writes to.
func used(roots ...string) (n uint64) {
	for _, r := range roots {
		filepath.WalkDir(r, func(_ string, d fs.DirEntry, err error) error {
			if err == nil {
				if i, err := d.Info(); err == nil {
					if s, ok := i.Sys().(*syscall.Stat_t); ok {
						n += uint64(s.Blocks) * 512
					}
				}
			}
			return nil
		})
	}
	return
}
