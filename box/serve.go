package main

import (
	"bytes"
	"cmp"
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
	"github.com/hotchi-dev/ahbs/internal/round"
	"github.com/hotchi-dev/ahbs/internal/whole"
)

// State is what `box ctl status` prints. It survives a restart of box.
type State struct {
	T3      bool          // T3 Code should be running
	Started *time.Time    `json:",omitempty"` // the prompt was sent
	Budget  time.Duration // how long the lead may work
	Used    time.Duration // of it, without the stretch since Work. The answer to status has it all
	Work    *time.Time    `json:",omitempty"` // the lead is at work since then, or it waits
	round.Now
	Grace   time.Duration // after the turn's limit
	Halted  bool          // this turn was ended by its limit
	Held    bool          // nobody has said yet that its prompt arrived
	Broken  bool          // the sandbox went down while the lead was at work
	Paused  *time.Time    `json:",omitempty"` // since when it waits
	Copied  []string      // snapshots that exist
	Stopped bool          // the session is over, and so are the agent's processes
	Ended   *time.Time    `json:",omitempty"` // when that was
	Errors  []string      `json:",omitempty"`
	Judging bool          // the judges are in the sandbox
	NoDraft bool          // it could not be copied
	Calls   time.Duration // spent in calls to MCP servers, which is free
	T3Exits int           // times T3 Code had to be started again
	Linked  bool          // the launcher is connected
}

type box struct {
	mu     sync.Mutex
	st     State
	link   http.RoundTripper
	conn   *pipe.Conn     // the one link uses
	up     chan struct{}  // closed while a launcher is connected
	drafts sync.Mutex     // held while the draft is copied
	asked  atomic.Bool    // the draft is being copied
	ending sync.Mutex     // held while the session ends
	tasks  sync.WaitGroup // copies and the end, which run on the side
	start  sync.Once      // T3 Code
	server atomic.Int64   // its process
	calls  calls          // to MCP servers
	clock  sync.Mutex     // held while the lead's work begins or ends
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
		b.recover()
	}
	if os.Getuid() == 0 {
		if _, err := os.Stat("/dev/nvidiactl"); err == nil { // its libraries come from the node
			if out, err := exec.Command("ldconfig").CombinedOutput(); err != nil {
				b.trouble("ldconfig", fmt.Errorf("%w: %s", err, out))
			}
		}
		if err := browser("/dev/dri/renderD*", "/opt/ahbs/browser.json"); err != nil {
			b.trouble("browser", err)
		}
	}
	if err := prepareHome(); err != nil {
		return err
	}
	fail := make(chan error, 5)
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
	j, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", judgePort))
	web(j, err, b.advisers())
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

// browser sets Chromium to draw without a graphics card where there is none.
func browser(cards, config string) error {
	if all, _ := filepath.Glob(cards); len(all) > 0 {
		return nil
	}
	b, err := os.ReadFile(config)
	if err != nil {
		return err
	}
	soft := strings.Replace(string(b), `"--use-angle=vulkan", "--enable-features=Vulkan", "--disable-vulkan-surface"`, `"--use-angle=swiftshader", "--enable-unsafe-swiftshader"`, 1)
	if soft == string(b) {
		return nil // a second start
	}
	return whole.Write(config, []byte(soft), 0o644)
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
	// The graphics card is there for the agent. The nodes are this container's.
	cards, _ := filepath.Glob("/dev/dri/render*")
	for _, c := range cards {
		if err := os.Chmod(c, 0o666); err != nil {
			fmt.Fprintln(os.Stderr, "box:", err) // the engine may have taken care of it
		}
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

// While the lead waits, or after its turn was ended, no model answers. T3 Code
// starts a harness again that was ended, and it would go on where it was.
func (b *box) models() http.Handler {
	pass := b.launcher("models")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == round.CallPath {
			b.call(w, r)
			return
		}
		if s := b.get(); s.Started != nil && s.Work == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"error":{"type":"permission_error","message":"This turn is over. The next one comes with its own message."}}`)
			return
		}
		b.calls.think(1)
		defer b.calls.think(-1)
		pass.ServeHTTP(w, r)
	})
}

// launcher passes requests on under a name that says what they are for.
func (b *box) launcher(name string) http.Handler {
	return &httputil.ReverseProxy{Transport: b, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme, p.Out.URL.Host, p.Out.Host = "http", name, name
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "the model service is unavailable, try again", http.StatusServiceUnavailable)
		}}
}

// advisers are the models of the judges, only while there are any.
func (b *box) advisers() http.Handler {
	pass := b.launcher("judge")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !b.get().Judging {
			http.Error(w, "there are no judges here", http.StatusForbidden)
			return
		}
		pass.ServeHTTP(w, r)
	})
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
		if q.Get("again") != "" { // it does not answer any more
			killAgent(agents)
		}
		b.start.Do(func() { go b.t3(context.Background()) })
		// T3 Code's own commands take over its data when no server runs yet,
		// and the server then refuses to start. So nobody may be early.
		if err := listening(time.Minute); err != nil {
			http.Error(w, "T3 Code does not start: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
	case "start":
		budget, err := time.ParseDuration(q.Get("budget"))
		if err != nil || budget <= 0 {
			http.Error(w, "start wants to know the budget", http.StatusBadRequest)
			return
		}
		if b.get().Started != nil {
			http.Error(w, "this session has already started", http.StatusConflict)
			return
		}
		pace, _ := strconv.Atoi(q.Get("pace"))
		now := time.Now().UTC()
		first := round.Now{Turn: 1, Since: now, Pace: pace}
		raw, _ := json.Marshal(first)
		if err := whole.Write(turns, raw, 0o644); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		b.set(func(s *State) {
			s.Started, s.Budget, s.Work, s.Now, s.Held = &now, budget, &now, first, true
		})
	case "pause":
		b.pause(false)
	case "go":
		b.clock.Lock()
		if n, err := strconv.Atoi(q.Get("n")); err == nil && n == b.get().Turn {
			b.set(func(s *State) { s.Held = false })
		}
		b.clock.Unlock()
	case "turn":
		n, e1 := strconv.Atoi(q.Get("n"))
		limit, e2 := time.ParseDuration(cmp.Or(q.Get("max"), "0"))
		grace, e3 := time.ParseDuration(cmp.Or(q.Get("grace"), "0"))
		err := errors.Join(e1, e2, e3)
		if err == nil {
			err = b.turn(n, limit, grace)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
	case "draft":
		if s := b.get(); s.Started == nil || s.Stopped || s.Work != nil {
			http.Error(w, "a draft is what a waiting lead has made", http.StatusConflict)
			return
		}
		if b.asked.CompareAndSwap(false, true) { // it can take minutes
			b.tasks.Go(func() { b.draft(); b.asked.Store(false) })
		}
	case "judge":
		if err := b.judge(q.Get("from")); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
	case "finish":
		b.finish()
	default:
		http.Error(w, "unknown request", http.StatusNotFound)
		return
	}
	s := b.get()
	s.Used = s.used(time.Now())
	json.NewEncoder(w).Encode(s)
}

// judge lets the judges in, with their own copy of the draft or the entry, or
// out again when from is empty. They are a user of their own. Nothing of the lead
// runs meanwhile, and it never sees what they had here.
func (b *box) judge(from string) error {
	b.clock.Lock()
	defer b.clock.Unlock()
	s := b.get()
	if s.Work != nil && !s.Stopped {
		return errors.New("the lead is at work")
	}
	leave := func() error {
		if left := killAgent(func() []int { return of(judge) }); left > 0 {
			return fmt.Errorf("%d processes of the judges are still there", left)
		}
		err := errors.Join(os.RemoveAll(court), sweep(judge, shared...))
		if err == nil {
			b.set(func(s *State) { s.Judging = false })
		}
		return err
	}
	if err := leave(); err != nil || from == "" {
		return err
	}
	if from != "draft" && from != "entry" {
		return fmt.Errorf("judges get the draft or the entry, not %q", from)
	}
	if left := killAgent(b.leads); left > 0 {
		return fmt.Errorf("%d processes of the lead are still there", left)
	}
	// What runs as a judge, the entry itself included, has no business in the
	// lead's folders, and could leave something there.
	for _, d := range []string{filepath.Dir(work), home} {
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	f, err := os.Open(filepath.Join(varDir, from+".tar.gz"))
	if err != nil {
		return err
	}
	defer f.Close()
	b.set(func(s *State) { s.Judging = true }) // unpacking is not the lead's work either
	for _, d := range []string{court, court + "/home"} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return err
		}
		if os.Getuid() == 0 {
			if err := os.Chown(d, judge, judge); err != nil {
				return err
			}
		}
	}
	// Unpacked with the judges' own rights, so a link in it leads nowhere else.
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Minute)
	defer stop()
	c := exec.CommandContext(ctx, "tar", "-C", court, "-xz", "--no-same-owner")
	c.Stdin, c.Env = f, []string{"PATH=" + systemPath, "LC_ALL=C.UTF-8"}
	if os.Getuid() == 0 {
		c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: judge, Gid: judge}}
	}
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("unpack the %s: %w: %s", from, err, out)
	}
	// Harnesses sign commits with the name of their model, and judges must not know
	// it. They get the same files with a history of one commit.
	a := exec.CommandContext(ctx, "sh", "-c", anonymous)
	a.Dir, a.Env, a.SysProcAttr = court+"/project", []string{"PATH=" + systemPath, "HOME=" + court + "/home", "LC_ALL=C.UTF-8"}, c.SysProcAttr
	if out, err := a.CombinedOutput(); err != nil {
		return fmt.Errorf("hide who made the %s: %w: %s", from, err, out)
	}
	return nil
}

const anonymous = `[ -e .git ] || exit 0
rm -rf .git && git init -q -b main . && git add -A && git -c user.name=Contestant -c user.email=contestant@example.invalid commit -q --allow-empty -m "The entry"`

// shared are the folders everybody can write to.
var shared = []string{"/tmp", "/var/tmp", "/dev/shm", "/run/lock"}

// sweep removes what a user left in folders, or the lead could read it later.
func sweep(user int, folders ...string) error {
	var bad []error
	for _, d := range folders {
		bad = append(bad, filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return nil // it is gone, or was never there
			}
			i, err := e.Info()
			if err != nil {
				return nil
			}
			if s, ok := i.Sys().(*syscall.Stat_t); !ok || int(s.Uid) != user {
				return nil
			}
			if err := os.RemoveAll(p); err != nil {
				return err
			}
			if e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}))
	}
	return errors.Join(bad...)
}

// used is how much of its budget the lead has worked.
func (s State) used(now time.Time) time.Duration {
	if s.Work != nil && !s.Stopped {
		return s.Used + now.Sub(*s.Work)
	}
	return s.Used
}

// recover sorts out a sandbox that went down while the lead was at work. It had
// worked until the last line of the trace, and the time since then is free.
func (b *box) recover() {
	s := b.get()
	if s.Work == nil || s.Stopped {
		return
	}
	last := *s.Work
	if i, err := os.Stat(filepath.Join(varDir, "resources.jsonl")); err == nil && i.ModTime().After(last) {
		last = i.ModTime().UTC()
	}
	b.set(func(s *State) { // on the disk too, or a second crash would count the first
		if !s.Held {
			s.Used += last.Sub(*s.Work)
		}
		s.Work, s.Paused, s.Broken = nil, &last, true
	})
}

// pause ends a stretch of work. What the lead left running is frozen, or ended
// if its turn ran over its limit. T3 Code goes on either way.
func (b *box) pause(over bool) {
	b.clock.Lock()
	defer b.clock.Unlock()
	if s := b.get(); s.Started == nil || s.Stopped || s.Work == nil {
		return
	}
	if over {
		if left := killAgent(b.leads); left > 0 {
			b.trouble("end the turn", fmt.Errorf("%d processes are still there", left))
		}
	} else {
		reach(b.leads, syscall.SIGSTOP)
	}
	now := time.Now().UTC()
	b.spare(b.calls.take(now))
	b.calls.forget()
	b.set(func(s *State) {
		if !s.Held { // without its prompt the lead had nothing to do
			s.Used = s.used(now)
		}
		s.Work, s.Paused, s.Halted = nil, &now, over
	})
}

// turn lets the lead work: in the next turn, or again in the one it has. Asking
// twice changes nothing. The time of a new turn runs on trial until "go" says
// that its prompt arrived, so a launcher that ends in between costs nothing.
func (b *box) turn(n int, limit, grace time.Duration) error {
	b.clock.Lock()
	defer b.clock.Unlock()
	s := b.get()
	switch {
	case s.Started == nil || s.Stopped:
		return errors.New("the session is not running")
	case n == s.Turn && s.Work != nil:
		reach(b.leads, syscall.SIGCONT)
		return nil
	case s.Judging:
		return errors.New("the judges are still here")
	case n != s.Turn && n != s.Turn+1 || n == s.Turn+1 && s.Work != nil:
		return fmt.Errorf("turn %d cannot follow turn %d now", n, s.Turn)
	}
	now := time.Now().UTC()
	next := s.Now
	next.Free = now.Sub(*s.Started) - s.Used
	if n > s.Turn {
		next.Turn, next.Since, next.Max = n, now, limit
	} else if s.Held {
		next.Since = now
	} else {
		next.Since = next.Since.Add(now.Sub(*s.Paused))
	}
	raw, _ := json.Marshal(next)
	if err := whole.Write(turns, raw, 0o644); err != nil {
		return err
	}
	b.set(func(s *State) {
		if n > s.Turn {
			s.Grace, s.Halted, s.Held = grace, false, true
		}
		s.Broken = false
		s.Now, s.Work, s.Paused = next, &now, nil
	})
	reach(b.leads, syscall.SIGCONT)
	return nil
}

// The time a copy may take.
var (
	draftTime = 10 * time.Minute
	entryTime = 10 * time.Minute
	slimTime  = 5 * time.Minute
)

// largest is the most a copy may have. The launcher takes a little more.
var largest int64 = 4 << 30

// onTrial is how long a turn may run before its prompt is known to have arrived.
var onTrial = time.Minute

// times ends a turn at its limit and the session when its budget is used up. It
// needs no launcher for either, and does not wait for a copy itself, so none can
// hold up the end.
func (b *box) times(ctx context.Context) {
	for tick := time.NewTicker(200 * time.Millisecond); ; {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		s, now := b.get(), time.Now()
		if s.Work == nil || s.Stopped {
			continue
		}
		if s.Held { // nothing counts yet, so nothing can end
			if now.Sub(*s.Work) > onTrial {
				b.pause(false)
			}
			continue
		}
		if b.settle(now); b.get().Work == nil {
			continue
		}
		s = b.get()
		if s.used(now) >= s.Budget {
			b.tasks.Go(b.finish)
			return
		}
		if s.Max > 0 && now.Sub(s.Since) >= s.Max+s.Grace {
			b.pause(true)
		}
	}
}

// draft copies the project once, without its largest files if it has to.
func (b *box) draft() {
	b.drafts.Lock()
	defer b.drafts.Unlock()
	if s := b.get(); s.NoDraft || slices.Contains(s.Copied, "draft") {
		return
	}
	if b.copy("draft", false, draftTime) {
		return
	}
	if b.copy("draft", true, slimTime) {
		b.trouble("copy the draft", errors.New("files over 20 MB were left out"))
		return
	}
	b.set(func(s *State) { s.NoDraft = true })
}

// finish ends the session. The agent's processes go first and at once, so
// nothing changes the project, uses a model or runs any longer than the rest of
// the round. Then there is all the time that copying the entry needs.
func (b *box) finish() {
	b.ending.Lock()
	defer b.ending.Unlock()
	b.clock.Lock()
	if s := b.get(); !s.Stopped {
		now := time.Now().UTC()
		b.spare(b.calls.take(now))
		b.set(func(s *State) { s.Used, s.Work, s.Stopped, s.Ended = min(s.used(now), s.Budget), nil, true, &now }) // T3 Code is not started again
	}
	b.clock.Unlock()
	if left := killAgent(func() []int { return append(agents(), of(judge)...) }); left > 0 {
		b.trouble("end the session", fmt.Errorf("%d processes are still there", left))
	}
	if !slices.Contains(b.get().Copied, "entry") && !b.copy("entry", false, entryTime) && b.copy("entry", true, slimTime) {
		b.trouble("copy the entry", errors.New("files over 20 MB were left out"))
	}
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

// packing leaves out what a build restores and, when $2 is set, large files. What
// that is, Git knows: libraries that an entry has committed may have a folder with
// such a name too.
const packing = `set -o pipefail
cd "$1" || exit 9
git -C "$3" rev-parse --git-dir >/dev/null 2>&1 && git=1 || git=
skip=(-false)
while IFS= read -r -d '' d; do
  p=./${d#"$3"/}
  if [ -n "$git" ]; then
    [ -z "$(git -C "$3" ls-files -- "$p" | head -c 1)" ] && git -C "$3" check-ignore -q -- "$p" || continue
  fi
  skip+=(-o -path "$(printf %s "$d" | sed 's/[][*?\\]/\\&/g')")
done < <(find "$3" -type d \( -name node_modules -o -name target -o -name .venv -o -name venv -o -name __pycache__ -o -name .pytest_cache -o -name .mypy_cache \) -prune -print0)
find "$3" \( "${skip[@]}" \) -prune \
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
		if err = c.Start(); err == nil {
			b.server.Store(int64(c.Process.Pid))
			err = c.Wait()
			b.server.Store(0)
		}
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

// belongs says whether a process runs with a user's rights in any way: as the
// real, effective, saved or file system user.
func belongs(status string, user int) bool {
	for l := range strings.SplitSeq(status, "\n") {
		if ids, ok := strings.CutPrefix(l, "Uid:"); ok {
			return slices.Contains(strings.Fields(ids), strconv.Itoa(user))
		}
	}
	return false
}

// agents lists the agent's processes, without the copies box makes.
func agents() []int { return of(agent) }

func of(user int) (pids []int) {
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, d := range dirs {
		// The folder can belong to root although the process does not.
		status, _ := os.ReadFile(d + "/status")
		if !belongs(string(status), user) {
			continue
		}
		b, err := os.ReadFile(d + "/stat")
		end := bytes.LastIndexByte(b, ')')
		if err != nil || end < 0 {
			continue
		}
		f := strings.Fields(string(b[end+1:])) // state, parent, group, session
		if len(f) < 4 || f[0] == "Z" || f[0] == "X" {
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

// killAgent ends every process of the agent and returns how many would not go.
// One that starts while it looks is caught by the next look.
func killAgent(list func() []int) (left int) {
	if os.Getuid() != 0 {
		return 0
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		now := list()
		if len(now) == 0 || time.Now().After(end) {
			return len(now)
		}
		for _, p := range now {
			syscall.Kill(p, syscall.SIGKILL)
		}
	}
}

// process is what box needs to know about one of the agent's.
type process struct {
	parent int
	name   string // the first word of its command line
}

// leads lists the processes that are the lead's work and not T3 Code's server.
func (b *box) leads() (pids []int) {
	all := map[int]process{}
	for _, p := range agents() {
		stat, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", p))
		line, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", p))
		// The name in brackets may hold anything, so count from the last one.
		if f := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:])); len(f) > 1 {
			up, _ := strconv.Atoi(f[1])
			name, _, _ := strings.Cut(string(line), "\x00")
			all[p] = process{up, name}
		}
	}
	server := int(b.server.Load())
	for p := range all {
		if !served(all, server, p) {
			pids = append(pids, p)
		}
	}
	return pids
}

// served says whether a process is part of T3 Code's server: what box started,
// the program below that, and its helpers, which are direct children. Whatever a
// lead starts has its harness in between or has lost its parent, so calling
// itself the same does not help.
func served(all map[int]process, server, pid int) bool {
	for pid != server {
		p, ok := all[pid]
		if !ok || p.parent != server && !strings.Contains(p.name, "/versions/") {
			return false
		}
		pid = p.parent
	}
	return server != 0
}

// reach sends a signal to every process on a list, also to those that start
// meanwhile.
func reach(list func() []int, sig syscall.Signal) {
	if os.Getuid() != 0 {
		return
	}
	done := map[int]bool{}
	for range 50 {
		fresh := false
		for _, p := range list() {
			if !done[p] {
				syscall.Kill(p, sig)
				done[p], fresh = true, true
			}
		}
		if !fresh {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Sample is one line of resources.jsonl, the trace the results PDF reads.
type Sample struct {
	At                              time.Time
	CPUUsec, MemoryBytes, PeakBytes uint64
	OOMKills                        uint64
	GPUBytes                        uint64 `json:",omitempty"` // graphics memory, where the kernel counts it
	DiskBytes                       uint64 `json:",omitempty"` // every five minutes
	Waiting, Judging                bool   `json:",omitempty"` // the lead does not work, others may
}

// tally keeps what others do in the sandbox out of the lead's numbers. The
// kernel only knows sums.
type tally struct {
	last, others, peak uint64
	kills, theirs      uint64 // for want of memory
	judged             bool
}

func (t *tally) lead(s *Sample) {
	raw := s.CPUUsec
	if t.last > 0 && raw >= t.last && s.Waiting {
		t.others += raw - t.last
	}
	t.last = raw
	s.CPUUsec = raw - min(t.others, raw)
	kills := s.OOMKills
	if s.Waiting && kills > t.kills {
		t.theirs += kills - t.kills
	}
	t.kills = kills
	s.OOMKills = kills - min(t.theirs, kills)
	if t.judged = t.judged || s.Judging; !t.judged {
		t.peak = max(t.peak, s.PeakBytes)
	} else if !s.Waiting { // the kernel's peak may be the judges', so from samples
		t.peak = max(t.peak, s.MemoryBytes)
	}
	s.PeakBytes = t.peak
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
	var t tally
	for n := 0; ; n++ {
		if s, err := sample(); err != nil {
			report(err)
		} else {
			st := b.get()
			s.Waiting, s.Judging = st.Started != nil && st.Work == nil, st.Judging
			t.lead(&s)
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
	if raw, err := os.ReadFile(filepath.Join(cgroup, "dmem.current")); err == nil {
		for l := range strings.SplitSeq(string(raw), "\n") {
			if _, n, ok := strings.Cut(l, "/vram "); ok {
				v, _ := strconv.ParseUint(strings.TrimSpace(n), 10, 64)
				s.GPUBytes += v
			}
		}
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
