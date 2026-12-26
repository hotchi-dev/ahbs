// Command clock is the AHBS turn hook. On every model turn it tells the agent
// the time and what is left of its phase and run. Every few minutes, and when
// a phase changes, it adds tokens, cost, container, app and code size. After
// the deadline it refuses further tool calls.
//
//	clock start -project DIR   begin the run (refuses to restart one)
//	clock hook HARNESS         read a hook event on stdin, answer on stdout
//	clock config HARNESS       print the hook file for claude, codex or antigravity
//	clock status               print the full line an agent would see
//	clock app -- CMD ARGS      run the built app and measure it (used by ./run)
//	clock usage                print the run's tokens and cost as JSON
package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // the sandbox image has no zone files

	"github.com/hotchi-dev/ahbs/internal/round"
	"github.com/hotchi-dev/ahbs/usage"
)

func main() {
	if len(os.Args) < 2 {
		fail(errors.New("usage: clock start|hook|config|status|app|usage|code"))
	}
	home, _ := os.UserHomeDir()
	c := clock{dir: env("AHBS_STATE", "/tmp/ahbs-clock"), cgroup: env("AHBS_CGROUP", "/sys/fs/cgroup"), home: env("AHBS_HOME", home), turns: env("AHBS_TURN", "/opt/ahbs/turn.json"), box: env("AHBS_BOX", "http://127.0.0.1:8317"), now: time.Now}
	arg := ""
	if len(os.Args) > 2 {
		arg = os.Args[2]
	}
	switch os.Args[1] {
	case "start":
		fs := flag.NewFlagSet("start", flag.ExitOnError)
		project := fs.String("project", "", "folder whose code is counted (default: current folder)")
		fs.Parse(os.Args[2:])
		fail(c.start(*project))
	case "hook":
		if os.Getuid() == judge { // they use the same harnesses, but have no turns
			fmt.Println("{}")
			return
		}
		// A broken clock must never stop an agent, so problems go to a log
		// and the hook answers with nothing.
		if err := c.hook(arg, os.Stdin, os.Stdout); err != nil {
			c.log("errors.log", err.Error())
		}
	case "config":
		b, err := config(arg, env("AHBS_CLOCK", "/opt/ahbs/clock"))
		fail(err)
		os.Stdout.Write(b)
	case "status":
		s, err := c.state()
		fail(err)
		fmt.Println(c.line(&s, c.now(), true))
	case "code": // what was written since the start
		s, err := c.state()
		fail(err)
		m, err := measure(s.Project)
		fail(err)
		fail(json.NewEncoder(os.Stdout).Encode(struct {
			Start, Now size
			Added      int64
		}{s.Code, m, m.Lines - s.Code.Lines}))
	case "app":
		args := os.Args[2:]
		if arg == "--" {
			args = args[1:]
		}
		code, err := c.app(args)
		if err != nil {
			fmt.Fprintln(os.Stderr, "clock:", err)
		}
		os.Exit(code)
	case "usage":
		r, err := usage.Read(c.home)
		fail(err)
		b, _ := json.MarshalIndent(struct {
			usage.Report
			Total usage.Total
			Rates string
		}{r, r.Total(), usage.Pinned.Source + ", " + usage.Pinned.Fetched}, "", "  ")
		fmt.Println(string(b))
	default:
		fail(fmt.Errorf("unknown command %q", os.Args[1]))
	}
}

const judge = 10002 // the user, see box/main.go

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "clock:", err)
		os.Exit(1)
	}
}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// at returns the turn the lead has and what it has used of its budget. Until the
// launcher says otherwise it is the first.
func (c clock) at(s *state, now time.Time) (n round.Now, used time.Duration) {
	n.Turn = 1
	if b, err := os.ReadFile(c.turns); err == nil {
		_ = json.Unmarshal(b, &n)
	}
	n.Turn = min(max(n.Turn, 1), len(round.Turns)) // it indexes the schedule
	return n, now.Sub(s.Start) - n.Free
}

// turn says which turn it is and what comes next. over means that the lead has
// to stop now, pressing that something waits for it.
func (c clock) turn(s *state, now time.Time) (text string, over, pressing bool) {
	n, _ := c.at(s, now)
	turns := round.At(n.Pace).Turns
	t := turns[n.Turn-1]
	if n.Max > 0 {
		if left := n.Max - now.Sub(n.Since); left > 0 {
			return fmt.Sprintf("%s, %s left of this turn", t.Name, span(left)), false, false
		}
		return t.Name + ", this turn is over", true, true
	}
	if n.Turn == len(turns) {
		return t.Name + ", the last turn", false, false
	}
	next := turns[n.Turn]
	switch wait := s.Start.Add(next.At).Sub(now); {
	case next.At == 0:
		return t.Name + ", one more turn follows", false, false
	case wait > 0:
		return fmt.Sprintf("%s, next turn in %s", t.Name, span(wait)), false, false
	}
	return t.Name + ", next turn is due when you stop", false, true
}

// fullEvery spaces out the long line. Everything a hook says stays in the
// agent's context and is read again on every later turn.
const fullEvery = 5 * time.Minute

type clock struct {
	dir, cgroup, home string
	turns             string // where the sandbox keeps the lead's turn
	box               string // where it hears about calls to MCP servers
	now               func() time.Time
}

// state is shared by the lead and its subagents.
type state struct {
	Start   time.Time
	Project string
	Code    size      // codebase when the run started
	Shown   time.Time // last line sent
	Full    time.Time // last full line sent
	Turn    int       // the turn then
	Pressed bool      // and whether the next was due
	CPUAt   time.Time
	CPUUsec uint64
}

func (c clock) path(n string) string { return filepath.Join(c.dir, n) }

func (c clock) start(project string) error {
	if project == "" {
		project, _ = os.Getwd()
	}
	project, err := filepath.Abs(project)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return err
	}
	base, err := measure(project)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(c.path("start.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o444)
	if errors.Is(err, os.ErrExist) {
		return errors.New("this run has already started")
	}
	if err != nil {
		return err
	}
	return errors.Join(json.NewEncoder(f).Encode(state{Start: c.now(), Project: project, Code: base}), f.Close())
}

func (c clock) state() (state, error) {
	var first, s state
	b, err := os.ReadFile(c.path("start.json"))
	if err != nil {
		return s, fmt.Errorf("the run has not started: %w", err)
	}
	if err := json.Unmarshal(b, &first); err != nil {
		return s, err
	}
	if b, err = os.ReadFile(c.path("last.json")); err == nil {
		_ = json.Unmarshal(b, &s) // a lost reading only costs one CPU sample
	}
	s.Start, s.Project, s.Code = first.Start, first.Project, first.Code
	return s, nil
}

func (c clock) save(s state) error {
	b, _ := json.Marshal(s)
	f, err := os.CreateTemp(c.dir, "last-*")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return errors.Join(err, f.Close(), os.Rename(f.Name(), c.path("last.json")))
}

func (c clock) log(name, line string) {
	f, err := os.OpenFile(c.path(name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		fmt.Fprintln(f, line)
		f.Close()
	}
}

// event holds the fields the three harnesses send. Antigravity's are camel case.
type event struct {
	Name   string                          `json:"hook_event_name"`
	NameAG string                          `json:"hookEventName"`
	Agent  string                          `json:"agent_id"`
	Tool   string                          `json:"tool_name"`
	Use    string                          `json:"tool_use_id"`
	Input  struct{ Model, Command string } `json:"tool_input"`
	ToolAG struct {
		ID   string
		Name string
		Args struct {
			Server  string `json:"ServerName"`
			Command string `json:"CommandLine"`
		}
	} `json:"toolCall"`
	Conv     string `json:"conversationId"`
	RootConv string `json:"rootConversationId"`
}

// server is the MCP server that a tool belongs to, or nothing.
func (e event) server() string {
	if rest, ok := strings.CutPrefix(e.Tool, "mcp__"); ok {
		name, _, _ := strings.Cut(rest, "__")
		return name
	}
	if e.ToolAG.Args.Server != "" {
		return e.ToolAG.Args.Server
	}
	if rest, ok := strings.CutPrefix(e.ToolAG.Name, "mcp_"); ok && rest != "tool" { // Antigravity's other form
		name, _, _ := strings.Cut(strings.TrimPrefix(rest, "_"), "_")
		return name
	}
	return ""
}

// report tells the sandbox that a call to an MCP server begins or has ended. Its
// time is not work. Without an answer the time counts, and nothing else happens.
func (c clock) report(e event, ended bool) {
	if !round.Free(e.server()) {
		return
	}
	q := url.Values{"id": {cmp.Or(e.Use, e.ToolAG.ID, e.Agent+" "+e.server())}, "agent": {e.Agent}, "server": {e.server()}}
	if ended {
		q.Set("ended", "1")
	}
	c.post(q)
}

// over ends whatever calls an agent still has open.
func (c clock) over(e event) { c.post(url.Values{"agent": {e.Agent}, "ended": {"all"}}) }

func (c clock) post(q url.Values) {
	if c.box == "" {
		return
	}
	web := http.Client{Timeout: time.Second, Transport: &http.Transport{}} // which asks no proxy
	r, err := web.Post(c.box+round.CallPath+"?"+q.Encode(), "", nil)
	if err != nil {
		c.log("errors.log", err.Error())
		return
	}
	r.Body.Close()
}

// commits says whether a tool call only saves the work.
func commits(e event) bool {
	return committing.MatchString(e.Input.Command + e.ToolAG.Args.Command)
}

var committing = regexp.MustCompile(`^[ \t]*git (add|commit)[^;|&<>$\n\r` + "`" + `]*$`)

// claudeHelpers are the models a Claude lead may pass to its Agent tool.
var claudeHelpers = []string{"", "opus", "sonnet", "haiku"}

func (c clock) hook(harness string, in io.Reader, out io.Writer) error {
	b, err := io.ReadAll(io.LimitReader(in, 64<<20))
	if err != nil {
		return err
	}
	var e event
	if err := json.Unmarshal(b, &e); err != nil {
		return fmt.Errorf("hook input: %w", err)
	}
	name := e.Name + e.NameAG
	if e.Conv != "" && e.RootConv != "" && e.Conv != e.RootConv {
		e.Agent = e.Conv
	}
	s, err := c.state()
	if err != nil {
		return err
	}
	now := c.now()
	send := func(v any) error { return json.NewEncoder(out).Encode(v) }

	if name == "PreToolUse" {
		why := ""
		n, used := c.at(&s, now)
		if budget := round.At(n.Pace).Budget; used >= budget {
			why = fmt.Sprintf("The budget of %s was used up at %s. No more tools are available. Give the final report from what is already done.", span(budget), stamp(now.Add(budget-used)))
		} else if _, over, _ := c.turn(&s, now); over {
			why = "The time for this turn is over. Commit is the only thing that still works. End the turn now with a short report. What you have not used of your budget is there for the next turn."
			if commits(e) {
				why = ""
			}
		} else if strings.Contains(e.Tool+e.ToolAG.Name, "t3-code") || e.ToolAG.Args.Server == "t3-code" {
			why = "The tools of T3 Code itself are not part of this event. Use your own subagents and the browser and docs servers."
		} else if e.server() != "" && !round.Listed(e.server()) {
			why = "Every contestant has the same MCP servers: browser, docs and code. Others are not part of this event."
		} else if harness == "claude" && (e.Tool == "Agent" || e.Tool == "Task") && !slices.ContainsFunc(claudeHelpers, func(m string) bool {
			return m == e.Input.Model || m != "" && strings.HasPrefix(e.Input.Model, "claude-"+m)
		}) {
			why = "Helpers in this event are limited to Opus, Sonnet and Haiku."
		}
		if round.Free(e.server()) && why == "" {
			c.report(e, false)
		} else { // whoever does something else does not wait
			c.over(e)
		}
		switch {
		case harness == "antigravity" && why == "":
			return send(map[string]any{}) // its hooks expect an answer
		case harness == "antigravity":
			return send(map[string]string{"decision": "deny", "reason": why})
		case why != "":
			return send(map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": name, "permissionDecision": "deny", "permissionDecisionReason": why}})
		}
		return nil
	}

	if name == "PostToolUse" || name == "PostToolUseFailure" {
		c.report(e, true)
		switch harness {
		case "claude": // PostToolBatch speaks for all calls of a turn
			return nil
		case "antigravity":
			return send(map[string]any{})
		}
	}

	if name == "PostToolBatch" || name == "PreInvocation" { // all calls of this agent are over
		c.over(e)
	}

	// Codex fires once per tool call. Parallel calls belong to one turn, so
	// only the first of a burst speaks.
	if harness == "codex" && name == "PostToolUse" && now.Sub(s.Shown) < 2*time.Second {
		return nil
	}
	// Helpers get the short line; the full one is about the lead's budget.
	n, _ := c.at(&s, now)
	_, _, pressing := c.turn(&s, now)
	full := e.Agent == "" && (now.Sub(s.Full) >= fullEvery || n.Turn != s.Turn || pressing != s.Pressed)
	text := c.line(&s, now, full)
	s.Shown = now
	if full {
		s.Full = now
	}
	if err := c.save(s); err != nil {
		return err
	}
	if harness == "antigravity" {
		return send(map[string]any{"injectSteps": []any{map[string]any{"systemMessage": map[string]any{"systemMessage": text}}}})
	}
	return send(map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": name, "additionalContext": text}})
}

var pacific = func() *time.Location {
	l, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		return time.UTC
	}
	return l
}()

func stamp(t time.Time) string { return t.In(pacific).Format("3:04 pm MST") }

// span prints 1h05m or 12m. Under a minute it says so.
func span(d time.Duration) string {
	m := int(d / time.Minute)
	switch {
	case d < time.Minute:
		return "under 1m"
	case m < 60:
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh%02dm", m/60, m%60)
}

// line builds the text and logs the readings it was based on.
func (c clock) line(s *state, now time.Time, full bool) string {
	n, used := c.at(s, now)
	var out []string
	say := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }
	text, _, pressing := c.turn(s, now)
	if budget := round.At(n.Pace).Budget; used >= budget {
		say("Time: %s. The budget of %s is used up.", stamp(now), span(budget))
	} else {
		say("Time: %s. %s. Budget: %s used, %s left.", stamp(now), text, span(used), span(budget-used))
	}
	s.Turn, s.Pressed = n.Turn, pressing
	if !full {
		return strings.Join(out, " ")
	}

	rec := record{At: now.UTC(), Turn: n.Turn}
	if r, err := usage.Read(c.home); err == nil {
		t := r.Total()
		rec.Usage = &t
		say("Tokens: %s in (%d%% cached), %s out, %d%% by helpers.", short(t.Input()), percent(t.CacheRead, t.Input()), short(t.Output), percent(t.Helper.Input()+t.Helper.Output, t.Input()+t.Output))
		note := ""
		if len(t.Unpriced) > 0 {
			note = ", without " + strings.Join(t.Unpriced, " and ")
		}
		if len(r.Unread) > 0 {
			note += ", some sessions unread"
			c.log("errors.log", strings.Join(r.Unread, "; "))
		}
		say("Cost at API rates: $%.2f%s.", t.USD, note)
	} else {
		c.log("errors.log", err.Error())
	}
	r := c.read(s, now)
	rec.Container = r
	var box []string
	if r.Cores >= 0 {
		t := fmt.Sprintf("%.1f cores", r.Cores)
		if r.CoreCap > 0 {
			t = fmt.Sprintf("%.1f of %g cores", r.Cores, r.CoreCap)
		}
		box = append(box, t+" since the last reading")
	}
	if r.Memory > 0 {
		t := binary(r.Memory)
		if r.MemoryCap > 0 {
			t += " of " + binary(r.MemoryCap)
		}
		box = append(box, t, "peak "+binary(r.MemoryPeak))
	}
	if len(box) > 0 {
		say("Container: %s.", strings.Join(box, ", "))
	}
	if a, ok := c.lastApp(now); ok {
		rec.App = &a
		if a.Running {
			say("App: running for %s, %s, %.1f cores on average.", brief(a.Seconds), binary(a.Memory), a.Cores())
		} else {
			say("App, last run: peak %s, %.1f cores on average, %s, exit %d.", binary(a.Memory), a.Cores(), brief(a.Seconds), a.Exit)
		}
	}
	if m, err := measure(s.Project); err == nil {
		rec.Code = &m
		mix := ""
		if t := m.shares(); t != "" {
			mix = " (" + t + ")"
		}
		say("Codebase: %s code lines%s, %s. Since the start: %s lines, %s.", comma(m.Lines), mix, kb(m.Bytes), signed(m.Lines-s.Code.Lines), signedKB(m.Bytes-s.Code.Bytes))
	} else {
		c.log("errors.log", err.Error())
	}
	b, _ := json.Marshal(rec)
	c.log("clock.jsonl", string(b))
	return strings.Join(out, " ")
}

// record is one line of clock.jsonl, the run's own history.
type record struct {
	At        time.Time
	Turn      int
	Usage     *usage.Total `json:",omitempty"`
	Container reading
	App       *app  `json:",omitempty"`
	Code      *size `json:",omitempty"`
}
