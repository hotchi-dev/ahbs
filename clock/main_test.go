package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var begin = time.Date(2026, 12, 26, 20, 0, 0, 0, time.UTC) // noon PST

// fixture is a started run with a fake cgroup and a small project.
func fixture(t *testing.T) (*clock, func(time.Duration)) {
	t.Helper()
	dir := t.TempDir()
	now := begin
	c := &clock{dir: filepath.Join(dir, "state"), cgroup: filepath.Join(dir, "cg"), home: filepath.Join(dir, "home"), now: func() time.Time { return now }}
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

func TestSchedule(t *testing.T) {
	var round struct{ Hours int }
	if b, err := os.ReadFile("../round.json"); err != nil || json.Unmarshal(b, &round) != nil || time.Duration(round.Hours)*time.Hour != total() {
		t.Errorf("round.json allows %d h, the phases add up to %s", round.Hours, total())
	}
	if total() != 4*time.Hour {
		t.Fatalf("phases add up to %s, the cap is 4h", total())
	}
	for _, x := range []struct {
		gone time.Duration
		i    int
		left time.Duration
	}{{0, 0, 30 * time.Minute}, {30*time.Minute - 1, 0, 1}, {30 * time.Minute, 1, 90 * time.Minute}, {2 * time.Hour, 2, 30 * time.Minute},
		{150 * time.Minute, 3, 90 * time.Minute}, {4*time.Hour - 1, 3, 1}, {4 * time.Hour, 4, 0}} {
		if i, left := phase(x.gone); i != x.i || left != x.left {
			t.Errorf("after %s: phase %d with %s left, want %d with %s", x.gone, i, left, x.i, x.left)
		}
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
	want := "Time: 12:05 pm PST. Planning: 24m left. Run: 5m used, 3h54m left. " +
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

func TestPhaseChangeIsAnnouncedOnce(t *testing.T) {
	c, at := fixture(t)
	at(29 * time.Minute)
	c.ask(t, "claude", turn)
	at(31 * time.Minute)
	if s := c.ask(t, "claude", turn); !strings.Contains(s, "Planning time has ended. Implementation starts now.") {
		t.Error("no announcement:", s)
	}
	at(32 * time.Minute)
	if s := c.ask(t, "claude", turn); strings.Contains(s, "has ended") {
		t.Error("announced twice:", s)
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
	if _, err := config("cursor", "x"); err == nil {
		t.Error("accepted an unknown harness")
	}
}
