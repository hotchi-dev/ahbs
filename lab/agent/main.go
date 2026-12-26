// Command agent is a stand-in for a coding agent. It needs no model: it works
// through a script. Otherwise it behaves like Claude Code, Codex or Antigravity
// where it matters here. It keeps a log of its session, starts subagents, calls
// hooks around every step and can resume. tasks/infra/STANDIN.md describes it.
//
//	agent start -id ID [-dir PROJECT] SCRIPT
//	agent resume -id ID [-dir PROJECT]
//	agent show -id ID
//	agent model              answer real agent apps from a script, see model.go
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Exit codes. A paused session can be resumed.
const (
	exitDone   = 0
	exitFailed = 1
	exitPaused = 75
)

var errPaused = errors.New("paused")

// Step is one line of a script. It has exactly one of the first six.
type Step struct {
	Think float64  `json:"think,omitempty"` // seconds a model would take
	Run   string   `json:"run,omitempty"`   // a shell command in the project
	Write string   `json:"write,omitempty"` // a file in the project, with Text
	Spawn *Script  `json:"spawn,omitempty"` // a subagent, which works alongside
	Wait  []string `json:"wait,omitempty"`  // for these subagents
	Say   string   `json:"say,omitempty"`   // the final answer
	Text  string   `json:"text,omitempty"`
	Check string   `json:"check,omitempty"` // succeeds if an interrupted step had its effect
}

// Script is what an agent has to do.
type Script struct {
	Name  string `json:"name,omitempty"` // of a subagent
	Steps []Step `json:"steps"`
}

func (s Step) kind() string {
	switch {
	case s.Run != "":
		return "run"
	case s.Write != "":
		return "write"
	case s.Spawn != nil:
		return "spawn"
	case len(s.Wait) > 0:
		return "wait"
	case s.Say != "":
		return "say"
	}
	return "think"
}

// Event is one line of log.jsonl.
type Event struct {
	At     time.Time `json:"at"`
	Event  string    `json:"event"` // start, begin, end, done
	Step   int       `json:"step"`
	Kind   string    `json:"kind,omitempty"`
	Result string    `json:"result,omitempty"`
	Exit   int       `json:"exit,omitempty"`
}

// Config is config.json in the agent's home.
type Config struct {
	Hooks struct {
		Before string `json:"before"`
		After  string `json:"after"`
	} `json:"hooks"`
	Spawn string `json:"spawn"` // starts subagents instead of the agent itself
}

type session struct {
	id, dir string
	path    string // lead, or lead/name for a subagent
	folder  string
	script  Script
	events  []Event
	log     *os.File
	config  Config
	process string // tells this process from all others that ran the session
	subs    map[string]*exec.Cmd
}

func home() string {
	if h := os.Getenv("AGENT_HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".agent")
}

var plain = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if filepath.Base(os.Args[0]) == "cloud" {
		if err := cloud(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "cloud:", err)
			os.Exit(exitFailed)
		}
		return
	}
	err := command(ctx, os.Args[1:])
	switch {
	case err == nil:
		os.Exit(exitDone)
	case errors.Is(err, errPaused) || ctx.Err() != nil:
		fmt.Fprintln(os.Stderr, "agent: paused, resume it to go on:", err)
		os.Exit(exitPaused)
	}
	fmt.Fprintln(os.Stderr, "agent:", err)
	os.Exit(exitFailed)
}

func command(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: agent start|resume|show -id ID")
	}
	if args[0] == "model" {
		return model(args[1:])
	}
	f := flag.NewFlagSet("agent", flag.ExitOnError)
	id := f.String("id", "", "the session")
	dir := f.String("dir", ".", "the project")
	path := f.String("path", "lead", "the subagent, lead/NAME")
	f.Parse(args[1:])
	names := strings.Split(*path, "/")
	if !plain.MatchString(*id) || names[0] != "lead" || slices.ContainsFunc(names, func(n string) bool { return !plain.MatchString(n) }) {
		return errors.New("ids and names consist of letters, digits, dots, dashes and underscores")
	}
	project, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	s := &session{id: *id, dir: project, path: *path, process: rand.Text()[:10], subs: map[string]*exec.Cmd{}}
	s.folder = filepath.Join(home(), "sessions", *id, filepath.Join(slices.Concat([]string{}, subfolders(names[1:]))...))
	switch args[0] {
	case "start":
		b, err := os.ReadFile(f.Arg(0))
		if err != nil {
			return err
		}
		if err := s.create(b); err != nil {
			return err
		}
	case "resume":
	case "show":
		if err := s.load(); err != nil {
			return err
		}
		return s.show()
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
	if err := s.load(); err != nil {
		return err
	}
	if b, err := os.ReadFile(filepath.Join(home(), "config.json")); err == nil {
		if err := json.Unmarshal(b, &s.config); err != nil {
			return fmt.Errorf("config.json: %w", err)
		}
	}
	return s.work(ctx)
}

func subfolders(names []string) (out []string) {
	for _, n := range names {
		out = append(out, "sub", n)
	}
	return
}

func check(s Script) error {
	seen := map[string]bool{}
	for i, st := range s.Steps {
		n := 0
		for _, b := range []bool{st.Think > 0, st.Run != "", st.Write != "", st.Spawn != nil, len(st.Wait) > 0, st.Say != ""} {
			if b {
				n++
			}
		}
		if n != 1 {
			return fmt.Errorf("step %d must have one of think, run, write, spawn, wait and say", i)
		}
		if st.Spawn != nil {
			if !plain.MatchString(st.Spawn.Name) || seen[st.Spawn.Name] {
				return fmt.Errorf("step %d: a subagent needs a name of its own", i)
			}
			seen[st.Spawn.Name] = true
			if err := check(*st.Spawn); err != nil {
				return fmt.Errorf("%s: %w", st.Spawn.Name, err)
			}
		}
		for _, w := range st.Wait {
			if !seen[w] {
				return fmt.Errorf("step %d waits for %s, which was not started", i, w)
			}
		}
	}
	if len(s.Steps) == 0 {
		return errors.New("a script needs steps")
	}
	return nil
}

func (s *session) create(script []byte) error {
	var v Script
	if err := json.Unmarshal(script, &v); err != nil {
		return fmt.Errorf("the script: %w", err)
	}
	if err := check(v); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.folder), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(s.folder, 0o755); err != nil {
		return fmt.Errorf("the session exists: %w", err)
	}
	return put(filepath.Join(s.folder, "script.json"), script)
}

func put(path string, b []byte) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return errors.Join(err, f.Sync(), f.Close())
}

func (s *session) load() error {
	b, err := os.ReadFile(filepath.Join(s.folder, "script.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &s.script); err != nil {
		return err
	}
	s.events, err = events(s.folder)
	return err
}

// events reads a log. A last line without its end was being written when the
// machine died, and never happened.
func events(folder string) (out []Event, err error) {
	b, err := os.ReadFile(filepath.Join(folder, "log.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	for l := range bytes.SplitSeq(b, []byte("\n")) {
		var e Event
		if json.Unmarshal(l, &e) == nil && e.Event != "" {
			out = append(out, e)
		}
	}
	return out, err
}

// position returns the next step, and whether it had begun already.
func (s *session) position() (next int, begun, done bool) {
	for _, e := range s.events {
		switch e.Event {
		case "begin":
			next, begun = e.Step, true
		case "end":
			next, begun = e.Step+1, false
		case "done":
			done = true
		}
	}
	return
}

func (s *session) show() error {
	next, begun, done := s.position()
	state := fmt.Sprintf("step %d of %d", next, len(s.script.Steps))
	if begun {
		state += ", begun"
	}
	if done {
		state = "done"
	}
	fmt.Printf("%s %s: %s\n", s.id, s.path, state)
	subs, _ := os.ReadDir(filepath.Join(s.folder, "sub"))
	for _, d := range subs {
		c := &session{id: s.id, path: s.path + "/" + d.Name(), folder: filepath.Join(s.folder, "sub", d.Name())}
		if err := c.load(); err != nil {
			return err
		}
		if err := c.show(); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) work(ctx context.Context) error {
	p := filepath.Join(s.folder, "log.jsonl")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("another process on this machine runs this session")
	}
	// Cut off half a line, or the next one would be lost with it.
	if b, err := os.ReadFile(p); err != nil {
		return err
	} else if n := bytes.LastIndexByte(b, '\n') + 1; n < len(b) {
		if err := f.Truncate(int64(n)); err != nil {
			return err
		}
	}
	s.log = f
	next, begun, done := s.position()
	leave, err := s.present()
	if err != nil {
		return err
	}
	defer leave()
	// The machine may have died before the last result was saved, or before
	// anybody outside heard of it.
	if done {
		return s.finish(ctx)
	}
	if next > 0 && !begun {
		if err := s.hook(ctx, s.config.Hooks.After, "after", next-1, s.script.Steps[next-1]); err != nil {
			return err
		}
		if err := s.report(Event{Event: "end", Step: next - 1, Kind: s.script.Steps[next-1].kind()}); err != nil {
			return err
		}
	}
	if len(s.events) == 0 {
		if err := s.note(ctx, Event{Event: "start", Step: len(s.script.Steps)}); err != nil {
			return err
		}
	} else if s.config.Spawn == "" {
		for i, st := range s.script.Steps[:next] {
			if st.Spawn != nil && !s.finished(st.Spawn.Name) {
				if err := s.spawn(ctx, i, st.Spawn); err != nil {
					return err
				}
			}
		}
	}
	defer func() {
		for _, c := range s.subs { // a paused lead takes its subagents along
			c.Process.Signal(syscall.SIGTERM)
		}
		for _, c := range s.subs {
			c.Wait()
		}
	}()
	last, exit := "", 0
	for i := next; i < len(s.script.Steps); i++ {
		st := s.script.Steps[i]
		if err := s.hook(ctx, s.config.Hooks.Before, "before", i, st); err != nil {
			return err
		}
		if begun && st.Check != "" && s.shell(ctx, st.Check, i).Exit == 0 {
			if err := s.note(ctx, Event{Event: "end", Step: i, Kind: st.kind(), Result: "had been done"}); err != nil {
				return err
			}
		} else {
			if err := s.note(ctx, Event{Event: "begin", Step: i, Kind: st.kind()}); err != nil {
				return err
			}
			e, err := s.do(ctx, i, st)
			if err != nil {
				return err
			}
			e.Event, e.Step, e.Kind = "end", i, st.kind()
			if err := s.note(ctx, e); err != nil {
				return err
			}
			last, exit = e.Result, e.Exit
		}
		begun = false
		if err := s.hook(ctx, s.config.Hooks.After, "after", i, st); err != nil {
			return err
		}
		if err := s.report(Event{Event: "end", Step: i, Kind: st.kind(), Exit: exit}); err != nil {
			return err
		}
	}
	if err := s.note(ctx, Event{Event: "done", Step: len(s.script.Steps), Result: last}); err != nil {
		return err
	}
	return s.finish(ctx)
}

func (s *session) finish(ctx context.Context) error {
	if err := s.hook(ctx, s.config.Hooks.After, "done", len(s.script.Steps), Step{}); err != nil {
		return err
	}
	return s.report(Event{Event: "done", Step: len(s.script.Steps)})
}

// note writes an event to the log. In the lab, begin and start are told outside
// before that, and end and done only when the hook after them has succeeded: a
// result that nobody could save yet is not lost when the machine dies.
func (s *session) note(ctx context.Context, e Event) error {
	if ctx.Err() != nil {
		return errPaused
	}
	e.At = time.Now().UTC()
	b, _ := json.Marshal(e)
	if e.Event == "start" || e.Event == "begin" {
		if err := s.report(e); err != nil {
			return err
		}
	}
	if _, err := s.log.Write(append(b, '\n')); err != nil {
		return err
	}
	s.events = append(s.events, e)
	return s.log.Sync()
}

const ledger = "/run/lab/ledger.sock"

var outside = http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
	return new(net.Dialer).DialContext(ctx, "unix", ledger)
}}}

// present tells the lab that this process is there. The connection stays open for
// as long as it lives, so the lab knows when it is gone, however it ended.
func (s *session) present() (leave func(), err error) {
	if _, err := os.Stat(ledger); err != nil {
		return func() {}, nil
	}
	c := http.Client{Transport: &http.Transport{DialContext: outside.Transport.(*http.Transport).DialContext}}
	ctx, stop := context.WithCancel(context.Background())
	q := url.Values{"session": {s.id}, "path": {s.path}, "process": {s.process}}
	r, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://lab/present?"+q.Encode(), nil)
	res, err := c.Do(r)
	if err != nil {
		stop()
		return nil, fmt.Errorf("the lab does not take notes: %w", err)
	}
	return func() {
		s.report(Event{Event: "gone"})
		stop()
		res.Body.Close()
	}, nil
}

func (s *session) report(e Event) error {
	if _, err := os.Stat(ledger); err != nil {
		return nil // not in the lab
	}
	b, _ := json.Marshal(map[string]any{"id": rand.Text(), "session": s.id, "path": s.path, "process": s.process, "event": e.Event, "step": e.Step, "kind": e.Kind, "exit": e.Exit})
	var err error
	for range 10 {
		var r *http.Response
		if r, err = outside.Post("http://lab/ledger", "application/json", bytes.NewReader(b)); err == nil {
			r.Body.Close()
			if r.StatusCode == http.StatusOK {
				return nil
			}
			err = errors.New(r.Status)
		}
		time.Sleep(300 * time.Millisecond)
	}
	return fmt.Errorf("the lab does not take notes: %w", err)
}

// hook asks whoever looks after the session. A hook that fails pauses it.
func (s *session) hook(ctx context.Context, cmd, when string, i int, st Step) error {
	if cmd == "" {
		return nil
	}
	c := exec.CommandContext(ctx, "/bin/sh", "-c", cmd)
	in, _ := json.Marshal(map[string]any{"when": when, "session": s.id, "path": s.path, "step": i, "kind": st.kind(), "folder": s.folder, "project": s.dir})
	c.Dir, c.Stdin, c.Env = s.dir, bytes.NewReader(in), append(os.Environ(), "AGENT_SESSION="+s.id, "AGENT_PATH="+s.path)
	c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("%w by the %s hook: %v %s", errPaused, when, err, bytes.TrimSpace(out))
	}
	return nil
}

func (s *session) do(ctx context.Context, i int, st Step) (e Event, err error) {
	switch st.kind() {
	case "think":
		select {
		case <-time.After(time.Duration(st.Think * float64(time.Second))):
		case <-ctx.Done():
			return e, errPaused
		}
	case "run":
		if e = s.shell(ctx, st.Run, i); ctx.Err() != nil {
			return e, errPaused
		}
	case "write":
		p := filepath.Join(s.dir, st.Write)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return e, err
		}
		if err := os.WriteFile(p, []byte(st.Text), 0o644); err != nil {
			e.Exit, e.Result = 1, err.Error()
		}
	case "spawn":
		b, _ := json.Marshal(st.Spawn)
		c := &session{id: s.id, path: s.path + "/" + st.Spawn.Name, folder: filepath.Join(s.folder, "sub", st.Spawn.Name)}
		if _, err := os.Stat(filepath.Join(c.folder, "script.json")); err != nil {
			os.RemoveAll(c.folder) // begun, but not written completely
			if err := c.create(b); err != nil {
				return e, err
			}
		}
		if s.config.Spawn == "" {
			return e, s.spawn(ctx, i, st.Spawn)
		}
		c.dir = s.dir
		return e, c.hook(ctx, s.config.Spawn, "spawn", i, st)
	case "wait":
		for _, n := range st.Wait {
			for !s.finished(n) {
				if c := s.subs[n]; c != nil && c.ProcessState != nil {
					return e, fmt.Errorf("%w: subagent %s stopped", errPaused, n)
				}
				select {
				case <-time.After(200 * time.Millisecond):
				case <-ctx.Done():
					return e, errPaused
				}
			}
			ev, _ := events(filepath.Join(s.folder, "sub", n))
			e.Result += n + ": " + ev[len(ev)-1].Result + "\n"
		}
	case "say":
		e.Result = st.Say
	}
	return e, nil
}

func (s *session) finished(sub string) bool {
	ev, _ := events(filepath.Join(s.folder, "sub", sub))
	return slices.ContainsFunc(ev, func(e Event) bool { return e.Event == "done" })
}

// spawn runs a subagent as a process of its own, which dies with this one.
func (s *session) spawn(_ context.Context, _ int, sub *Script) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	c := exec.Command(self, "resume", "-id", s.id, "-dir", s.dir, "-path", s.path+"/"+sub.Name)
	c.Stderr = os.Stderr
	c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	if err := c.Start(); err != nil {
		return err
	}
	s.subs[sub.Name] = c
	go c.Wait()
	return nil
}

const longestOutput = 64 << 10

func (s *session) shell(ctx context.Context, cmd string, i int) (e Event) {
	c := exec.CommandContext(ctx, "/bin/sh", "-c", cmd)
	c.Dir, c.Env = s.dir, append(os.Environ(), "AGENT_SESSION="+s.id, "AGENT_PATH="+s.path, fmt.Sprintf("AGENT_STEP=%d", i), "AGENT_HOME="+home())
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	c.WaitDelay = time.Second
	out, err := c.StdoutPipe()
	c.Stderr = c.Stdout
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		return Event{Exit: 127, Result: err.Error()}
	}
	r := bufio.NewReader(out)
	b, _ := io.ReadAll(io.LimitReader(r, longestOutput))
	io.Copy(io.Discard, r)
	c.Wait()
	return Event{Exit: c.ProcessState.ExitCode(), Result: string(b)}
}
