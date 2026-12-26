package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
)

var begin = time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC) // noon PST

// fixture is a started run with a fake cgroup and a small project.
func fixture(t *testing.T) (*clock, func(time.Duration)) {
	t.Helper()
	dir := t.TempDir()
	now := begin
	c := &clock{dir: filepath.Join(dir, "state"), cgroup: filepath.Join(dir, "cg"), home: filepath.Join(dir, "home"), turns: filepath.Join(dir, "turn.json"), now: func() time.Time { return now }}
	write := func(name, body string) {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("cg/cpu.max", "300000 100000\n")
	write("cg/cpu.stat", "usage_usec 1000000\nuser_usec 1\n")
	write("cg/memory.current", "1073741824\n")
	write("cg/memory.stat", "anon 5\ninactive_file 268435456\n")
	write("cg/memory.peak", "2147483648\n")
	write("cg/memory.max", "4294967296\n")
	write("p/main.go", "package main\n\n// note\nfunc main() {}\n")
	write("p/tests/a_test.py", "x = 1\n   \n")
	write("p/node_modules/x/index.js", "a\nb\nc\n")
	write("p/.gitignore", "node_modules\n")
	write("p/README.md", "words\n")
	if out, err := exec.Command("git", "init", "-q", filepath.Join(dir, "p")).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	if err := c.start(filepath.Join(dir, "p")); err != nil {
		t.Fatal(err)
	}
	return c, func(d time.Duration) { now = begin.Add(d) }
}

func (c *clock) ask(t *testing.T, harness, in string) string {
	t.Helper()
	var out bytes.Buffer
	if err := c.hook(harness, strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// RULES.md, round.json and the turns must agree.
func TestSchedule(t *testing.T) {
	var file struct{ Hours int }
	if b, err := os.ReadFile("../round.json"); err != nil || json.Unmarshal(b, &file) != nil || time.Duration(file.Hours)*time.Hour != round.Budget {
		t.Errorf("round.json allows %d h, the budget is %s", file.Hours, round.Budget)
	}
	rules, err := os.ReadFile("../RULES.md")
	if err != nil {
		t.Fatal(err)
	}
	for i, x := range round.Turns {
		row := fmt.Sprintf("| %d | %s | %d:%02d |", i+1, x.Name, int(x.At.Hours()), int(x.At.Minutes())%60)
		if x.Judged {
			row = fmt.Sprintf("| %d | %s | when the judges are done |", i+1, x.Name)
		} else if x.At == 0 && i > 0 {
			row = fmt.Sprintf("| %d | %s | right after |", i+1, x.Name)
		}
		if !strings.Contains(string(rules), row) {
			t.Errorf("RULES.md has no row %q", row)
		}
	}
}

// sent is what the sandbox writes when the launcher sends a turn.
func (c *clock) sent(t *testing.T, turn int, since, free time.Duration) {
	t.Helper()
	b, _ := json.Marshal(round.Now{Turn: turn, Since: begin.Add(since), Free: free, Max: round.Turns[turn-1].Max})
	put(t, c.turns, string(b))
}

// At a higher pace the clock goes by the shorter times.
func TestPace(t *testing.T) {
	c, at := fixture(t)
	b, _ := json.Marshal(round.Now{Turn: 1, Since: begin, Pace: 8})
	put(t, c.turns, string(b))
	at(time.Minute)
	if s := c.ask(t, "claude", turn); !strings.Contains(s, "Plan, next turn in 2m. Budget: 1m used, 29m left.") {
		t.Error(s)
	}
	at(31 * time.Minute)
	if s := c.ask(t, "claude", `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"ls"}}`); !strings.Contains(s, "The budget of 30m was used up") {
		t.Error(s)
	}
}

func TestTurnsAndBudget(t *testing.T) {
	c, at := fixture(t)
	const m = time.Minute
	for _, x := range []struct {
		turn        int
		since, free time.Duration
		after       time.Duration
		want        string
	}{
		{1, 0, 0, 5 * m, "Plan, next turn in 25m. Budget: 5m used, 3h55m left."},
		{1, 0, 0, 31 * m, "Plan, next turn is due when you stop. Budget: 31m used, 3h29m left."},
		{2, 40 * m, 10 * m, 45 * m, "Build, next turn in 1h45m. Budget: 35m used, 3h25m left."},
		{2, 40 * m, 10 * m, 155 * m, "Build, next turn is due when you stop. Budget: 2h25m used, 1h35m left."},
		{3, 160 * m, 15 * m, 180 * m, "Debug and fix, 1h10m left of this turn. Budget: 2h45m used, 1h15m left."},
		{3, 160 * m, 45 * m, 250 * m, "Debug and fix, this turn is over. Budget: 3h25m used, 35m left."},
		{4, 280 * m, 75 * m, 290 * m, "Build, one more turn follows. Budget: 3h35m used, 25m left."},
		{5, 295 * m, 75 * m, 300 * m, "Debug and fix, 1h25m left of this turn. Budget: 3h45m used, 15m left."},
		{5, 295 * m, 75 * m, 315 * m, "The budget of 4h00m is used up."},
	} {
		at(x.after)
		if x.turn > 1 {
			c.sent(t, x.turn, x.since, x.free)
		}
		if s := text(t, c.ask(t, "claude", turn)); !strings.Contains(s, x.want) {
			t.Errorf("turn %d after %s: %s", x.turn, x.after, s)
		}
	}
}

// After 90 minutes of debugging only a commit works, until the next turn.
func TestATurnEnds(t *testing.T) {
	c, at := fixture(t)
	run := func(cmd string) string {
		return c.ask(t, "claude", fmt.Sprintf(`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":%q}}`, cmd))
	}
	c.sent(t, 3, 150*time.Minute, 60*time.Minute)
	at(239 * time.Minute)
	if s := run("make test"); s != "" {
		t.Error("blocked early:", s)
	}
	at(240 * time.Minute)
	for cmd, ok := range map[string]bool{"make test": false, "git add -A": true, `git commit -qm "Last fixes"`: true, "git commit -am x; make test": false, "git commit -m $(make)": false, "": false} {
		if s := run(cmd); (s == "") != ok {
			t.Errorf("%q: %s", cmd, s)
		}
	}
	c.sent(t, 4, 260*time.Minute, 80*time.Minute)
	at(261 * time.Minute)
	if s := run("make test"); s != "" {
		t.Error("blocked in the next turn:", s)
	}
}

func text(t *testing.T, answer string) string {
	t.Helper()
	var v struct {
		H struct {
			Event string `json:"hookEventName"`
			Text  string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(answer), &v); err != nil || v.H.Event == "" {
		t.Fatalf("not a hook answer: %v %s", err, answer)
	}
	return v.H.Text
}

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(body), 0o644)); err != nil {
		t.Fatal(err)
	}
}

const turn = `{"hook_event_name":"PostToolBatch"}`

func TestFullLine(t *testing.T) {
	c, at := fixture(t)
	at(10 * time.Second)
	c.ask(t, "claude", turn)

	s, _ := c.state()
	put(t, filepath.Join(c.cgroup, "cpu.stat"), "usage_usec 451000000\n") // 1.5 cores for 300 s
	put(t, filepath.Join(s.Project, "util.go"), "package main\n\nvar x = 1\n")
	put(t, filepath.Join(c.home, ".claude/projects/p/a.jsonl"), `{"type":"assistant","requestId":"r","message":{"id":"m","model":"claude-opus-5-6","usage":{"input_tokens":1000,"cache_read_input_tokens":99000,"output_tokens":2000}}}`+"\n")
	put(t, filepath.Join(c.home, ".claude/projects/p/a/subagents/b.jsonl"), `{"type":"assistant","requestId":"r","message":{"id":"m","model":"claude-haiku-5-5","usage":{"input_tokens":30000,"output_tokens":4000}}}`+"\n")
	c.saveApp(app{Memory: 50 << 20, CPU: 3, Seconds: 2, Exit: 1})
	at(s.CPUAt.Sub(begin) + 5*time.Minute)
	want := "Time: 12:05 pm PST. Plan, next turn in 24m. Budget: 5m used, 3h54m left. " +
		"Tokens: 130k in (76% cached), 6k out, 25% by helpers. Cost at API rates: $0.07. " +
		"Container: 1.5 of 3 cores since the last reading, 768 MiB of 4 GiB, peak 2 GiB. " +
		"App, last run: peak 50 MiB, 1.5 cores on average, 2.0s, exit 1. " +
		"Codebase: 6 code lines (go 83%, python 17%), 0 KB. Since the start: +2 lines, +0 KB."
	if got := text(t, c.ask(t, "claude", turn)); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	b, _ := os.ReadFile(c.path("clock.jsonl"))
	if n := strings.Count(string(b), "\n"); n != 2 || !strings.Contains(string(b), `"USD":0.06`) && !strings.Contains(string(b), `"USD":0.07`) {
		t.Errorf("%d log lines: %s", n, b)
	}
}

// Hook text stays in the context, so most turns must get the short line.
func TestMostTurnsAreShort(t *testing.T) {
	c, at := fixture(t)
	full := 0
	for m := range 20 {
		at(time.Duration(m) * time.Minute)
		s := text(t, c.ask(t, "claude", turn))
		if strings.Contains(s, "Container") {
			full++
		} else if len(s) > 90 {
			t.Errorf("minute %d: %d characters: %s", m, len(s), s)
		}
	}
	if full != 4 {
		t.Errorf("%d full lines in 20 minutes, want 4", full)
	}
	at(20 * time.Minute)
	if s := text(t, c.ask(t, "claude", `{"hook_event_name":"PostToolBatch","agent_id":"h"}`)); strings.Contains(s, "Container") {
		t.Error("a helper got the full line:", s)
	}
}

// Libraries that an entry carries along are not its own work.
func TestBundledCodeDoesNotCount(t *testing.T) {
	c, _ := fixture(t)
	s, _ := c.state()
	before, err := measure(s.Project)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(s.Project, "vendor/cc/src/lib.rs"), "fn a() {}\nfn b() {}\n")
	put(t, filepath.Join(s.Project, "src/vendors.rs"), "fn own() {}\n")
	after, err := measure(s.Project)
	if err != nil || after.Lines != before.Lines+1 || after.Languages["rust"] != 1 {
		t.Errorf("%v: %+v, before %+v", err, after, before)
	}
}

func TestTestFilesAreToldByName(t *testing.T) {
	for name, want := range map[string]bool{"a_test.go": true, "tests/x.rs": true, "src/x.test.ts": true, "test_a.py": true, "pkg/tests.rs": true, "src/latest.go": false, "contest/a.go": false, "attest.py": false, "src/world.rs": false} {
		if tests.MatchString(name) != want {
			t.Errorf("%s holds tests: %t", name, !want)
		}
	}
}

func TestApp(t *testing.T) {
	c, _ := fixture(t)
	exit, err := c.app([]string{"python3", "-c", "import time\nb=bytearray(60<<20)\nt=time.process_time()\nwhile time.process_time()-t<0.3: pass\nraise SystemExit(3)"})
	a, ok := c.lastApp(time.Now())
	if err != nil || exit != 3 || !ok || a.Exit != 3 || a.Running {
		t.Fatal(exit, err, ok, a)
	}
	if mib := a.Memory >> 20; mib < 60 || mib > 200 {
		t.Errorf("a 60 MiB program measured %d MiB", mib)
	}
	if a.CPU < 0.3 || a.CPU > 3 || a.Seconds < 0.3 {
		t.Errorf("0.3 s of work measured %.2f s CPU in %.2f s", a.CPU, a.Seconds)
	}
	files, _ := filepath.Glob(c.path("app/*.csv"))
	if len(files) != 1 {
		t.Fatal("no record of the memory over time:", files)
	}
	b, _ := os.ReadFile(files[0])
	most, rows := uint64(0), strings.Split(strings.TrimSpace(string(b)), "\n")[1:]
	for _, l := range rows { // the last can be from the moment it gave its memory back
		most = max(most, number(strings.Split(l, ",")[1]))
	}
	if len(rows) < 2 || most < 60<<20 {
		t.Errorf("the 60 MiB are not in the record: %s", b)
	}
	if exit, _ := c.app([]string{"/no/such/program"}); exit != 127 {
		t.Error("a missing program exited", exit)
	}
}

func TestRunningAppIncludesItsChildren(t *testing.T) {
	c, _ := fixture(t)
	cmd := exec.Command("sh", "-c", `python3 -c "b=bytearray(60<<20); print(1, flush=True); input()"; true`)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	c.saveApp(app{PID: cmd.Process.Pid, Started: time.Now().Add(-time.Second), Running: true})
	a, ok := c.lastApp(time.Now())
	in.Close()
	_ = cmd.Wait()
	if !ok || a.Memory>>20 < 60 {
		t.Errorf("the child's 60 MiB are missing: %v %d MiB", ok, a.Memory>>20)
	}
	if _, ok := c.lastApp(time.Now()); ok {
		t.Error("a dead program is still reported as running")
	}
}

// The full line comes at once when a turn is due, and then not again.
func TestADueTurnIsAnnounced(t *testing.T) {
	c, at := fixture(t)
	at(29 * time.Minute)
	c.ask(t, "claude", turn)
	for i, want := range []bool{true, false} {
		at(31*time.Minute + time.Duration(i)*time.Minute)
		if s := c.ask(t, "claude", turn); !strings.Contains(s, "is due") || strings.Contains(s, "Codebase:") != want {
			t.Errorf("minute %d: %s", 31+i, s)
		}
	}
}

func TestDeadlineStopsTools(t *testing.T) {
	c, at := fixture(t)
	in := `{"hook_event_name":"PreToolUse","tool_name":"Bash"}`
	at(4*time.Hour - time.Second)
	if s := c.ask(t, "claude", in); s != "" {
		t.Error("blocked early:", s)
	}
	if s := c.ask(t, "antigravity", `{"hookEventName":"PreToolUse"}`); s != "{}\n" {
		t.Error("antigravity needs an empty answer, got", s)
	}
	at(4 * time.Hour)
	for _, h := range []string{"claude", "codex"} {
		if s := c.ask(t, h, in); !strings.Contains(s, `"permissionDecision":"deny"`) || !strings.Contains(s, "4:00 pm PST") {
			t.Error(h, "was not stopped:", s)
		}
	}
	if s := c.ask(t, "antigravity", `{"hookEventName":"PreToolUse"}`); !strings.Contains(s, `"decision":"deny"`) {
		t.Error("antigravity was not stopped:", s)
	}
}

func TestClaudeHelperModels(t *testing.T) {
	c, _ := fixture(t)
	for model, ok := range map[string]bool{"": true, "opus": true, "haiku": true, "claude-sonnet-5-5": true, "fable": false, "claude-fable-5-2": false, "opus-lookalike": false} {
		s := c.ask(t, "claude", `{"hook_event_name":"PreToolUse","tool_name":"Agent","tool_input":{"model":"`+model+`","effort":"max"}}`)
		if (s == "") != ok {
			t.Errorf("model %q: allowed=%v, want %v", model, s == "", ok)
		}
	}
}

func TestCodexParallelCallsSpeakOnce(t *testing.T) {
	c, at := fixture(t)
	in := `{"hook_event_name":"PostToolUse","tool_name":"Bash"}`
	at(time.Minute)
	if c.ask(t, "codex", in) == "" {
		t.Error("first call said nothing")
	}
	at(time.Minute + time.Second)
	if s := c.ask(t, "codex", in); s != "" {
		t.Error("second call in the burst spoke:", s)
	}
	at(time.Minute + 3*time.Second)
	if c.ask(t, "codex", in) == "" {
		t.Error("next turn said nothing")
	}
}

func TestAntigravityStep(t *testing.T) {
	c, _ := fixture(t)
	s := c.ask(t, "antigravity", `{"hookEventName":"PreInvocation","conversationId":"child","rootConversationId":"lead"}`)
	var v struct {
		InjectSteps []struct {
			SystemMessage struct{ SystemMessage string }
		}
	}
	if err := json.Unmarshal([]byte(s), &v); err != nil || len(v.InjectSteps) != 1 || !strings.HasPrefix(v.InjectSteps[0].SystemMessage.SystemMessage, "Time: ") || strings.Contains(s, "Container") {
		t.Fatal(err, s)
	}
	if !strings.Contains(c.ask(t, "antigravity", `{"hookEventName":"PreInvocation","conversationId":"lead","rootConversationId":"lead"}`), "Container") {
		t.Error("the lead's first line is not the full one")
	}
}

func TestMissingReadingsAreLeftOut(t *testing.T) {
	c, _ := fixture(t)
	c.cgroup = t.TempDir()
	if s := c.ask(t, "claude", `{"hook_event_name":"PostToolBatch"}`); strings.Contains(s, "Container") || strings.Contains(s, "Tokens") || strings.Contains(s, "App") || !strings.Contains(s, "Time:") {
		t.Error("made up a reading:", s)
	}
}

func TestStartOnce(t *testing.T) {
	c, _ := fixture(t)
	if c.start(".") == nil {
		t.Error("a second start reset the clock")
	}
}

func TestConfig(t *testing.T) {
	for h, event := range map[string]string{"claude": "PostToolBatch", "codex": "PostToolUse", "antigravity": "PreInvocation"} {
		b, err := config(h, "/opt/ahbs/clock")
		if err != nil || json.Valid(b) != (h != "codex") || !strings.Contains(string(b), event) || !strings.Contains(string(b), "/opt/ahbs/clock hook "+h) {
			t.Error(h, err, string(b))
		}
	}
	for h, form := range map[string]string{"claude": `"serverName": "%s"`, "codex": "[mcp_servers.%s]\nidentity"} {
		b, _ := config(h, "x")
		for _, s := range round.MCP {
			if !strings.Contains(string(b), fmt.Sprintf(form, s.Name)) {
				t.Errorf("%s may not use %s:\n%s", h, s.Name, b)
			}
		}
	}
	if _, err := config("cursor", "x"); err == nil {
		t.Error("accepted an unknown harness")
	}
}

// Calls to the browser and the docs are reported when they begin and end, under
// one name, by every harness. Other servers and tools are not.
func TestCallsAreReported(t *testing.T) {
	c, at := fixture(t)
	var got []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.String())
	}))
	defer s.Close()
	c.box = s.URL
	ag := func(event, server string) string {
		return `{"hookEventName":"` + event + `","toolCall":{"id":"7","name":"mcp_tool","args":{"ServerName":"` + server + `"}}}`
	}
	own := func(event, tool string) string {
		return `{"hook_event_name":"` + event + `","tool_name":"` + tool + `","tool_use_id":"7"}`
	}
	for h, in := range map[string][2]string{
		"claude":      {own("PreToolUse", "mcp__browser__browser_click"), own("PostToolUseFailure", "mcp__browser__browser_click")},
		"codex":       {own("PreToolUse", "mcp__browser__browser_click"), own("PostToolUse", "mcp__browser__browser_click")},
		"antigravity": {ag("PreToolUse", "browser"), ag("PostToolUse", "browser")},
	} {
		got = nil
		first, second := c.ask(t, h, in[0]), c.ask(t, h, in[1])
		if len(got) != 2 || got[0] != "POST "+round.CallPath+"?agent=&id=7&server=browser" || got[1] != "POST "+round.CallPath+"?agent=&ended=1&id=7&server=browser" {
			t.Errorf("%s: %q", h, got)
		}
		if strings.Contains(first, "deny") || h == "antigravity" && second != "{}\n" || h == "claude" && second != "" {
			t.Errorf("%s: %q %q", h, first, second)
		}
	}
	eager := func(tool string) string {
		return `{"hookEventName":"PreToolUse","toolCall":{"id":"7","name":"` + tool + `","args":{}}}`
	}
	for _, x := range [][2]string{{"claude", own("PreToolUse", "mcp__memory__store")}, {"codex", own("PreToolUse", "mcp__memory__store")}, {"antigravity", ag("PreToolUse", "memory")}, {"antigravity", eager("mcp_memory_store")}} {
		if s := c.ask(t, x[0], x[1]); !strings.Contains(s, `"deny"`) {
			t.Errorf("%s may use a server of its own: %q", x[0], s)
		}
	}
	if s := c.ask(t, "antigravity", eager("mcp_docs_query-docs")); s != "{}\n" {
		t.Errorf("antigravity may not use docs: %q", s)
	}
	// Language servers are work, and whoever does something else does not wait.
	got = nil
	c.ask(t, "claude", own("PreToolUse", "mcp__code__symbols"))
	c.ask(t, "claude", own("PreToolUse", "Bash"))
	c.ask(t, "claude", `{"hook_event_name":"PostToolBatch","agent_id":"x"}`)
	c.ask(t, "antigravity", `{"hookEventName":"PreInvocation"}`)
	if want := []string{"POST " + round.CallPath + "?agent=&ended=all", "POST " + round.CallPath + "?agent=&ended=all", "POST " + round.CallPath + "?agent=x&ended=all", "POST " + round.CallPath + "?agent=&ended=all"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	got = nil
	at(4 * time.Hour)
	c.ask(t, "claude", own("PreToolUse", "mcp__docs__query-docs"))
	if strings.Contains(strings.Join(got, " "), "id=") {
		t.Errorf("a refused call was reported: %q", got)
	}
	at(time.Minute)
	c.box = "http://127.0.0.1:1"
	if s := c.ask(t, "claude", own("PreToolUse", "mcp__docs__query-docs")); s != "" {
		t.Errorf("without a sandbox: %q", s)
	}
}

// In the last minutes of a turn every harness can still commit, and nothing else.
func TestOnlyCommitsAtTheEnd(t *testing.T) {
	c, at := fixture(t)
	os.WriteFile(c.turns, []byte(fmt.Sprintf(`{"Turn":3,"Since":%q,"Max":%d}`, begin.Format(time.RFC3339), 90*time.Minute)), 0o644)
	at(91 * time.Minute)
	for cmd, ok := range map[string]bool{"git add -A": true, `git commit -m "done"`: true, "git add -A && make test": false, "git add -A\nmake test": false, "git add . & make": false, "make test": false, "git push": false} {
		b, _ := json.Marshal(cmd)
		for h, in := range map[string]string{
			"claude":      `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":` + string(b) + `}}`,
			"codex":       `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":` + string(b) + `}}`,
			"antigravity": `{"hookEventName":"PreToolUse","toolCall":{"name":"run_command","args":{"CommandLine":` + string(b) + `}}}`,
		} {
			if s := c.ask(t, h, in); strings.Contains(s, "deny") == ok {
				t.Errorf("%s, %q: %s", h, cmd, s)
			}
		}
	}
}
