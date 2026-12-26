package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The tests run the real program, since most of it is about processes.
var bin string

func TestMain(m *testing.M) {
	d, _ := os.MkdirTemp("", "agent")
	bin = filepath.Join(d, "agent")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(d)
	os.Exit(code)
}

type place struct {
	t         *testing.T
	home, dir string
}

func setup(t *testing.T, script string) place {
	p := place{t, t.TempDir(), t.TempDir()}
	p.put(p.home+"/s.json", script)
	return p
}

func (p place) put(path, text string) {
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p place) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(p.dir, name))
	return string(b)
}

func (p place) cmd(args ...string) *exec.Cmd {
	c := exec.Command(bin, append([]string{args[0], "-id", "x", "-dir", p.dir}, args[1:]...)...)
	c.Env = append(os.Environ(), "AGENT_HOME="+p.home)
	return c
}

// run waits for the agent and returns what show says then.
func (p place) run(want int, args ...string) string {
	p.t.Helper()
	c := p.cmd(args...)
	out, _ := c.CombinedOutput()
	if code := c.ProcessState.ExitCode(); code != want {
		p.t.Fatalf("%v: exit %d, want %d\n%s", args, code, want, out)
	}
	show, _ := p.cmd("show").CombinedOutput()
	return string(show)
}

const script = `{"steps":[
 {"write":"a/plan.md","text":"plan"},
 {"spawn":{"name":"t","steps":[{"run":"for i in 1 2 3 4 5; do echo $i >> n; sleep 0.1; done"},{"say":"five"}]}},
 {"run":"echo x >> build"},
 {"wait":["t"]},
 {"run":"echo $AGENT_SESSION $AGENT_PATH $AGENT_STEP; exit 3"},
 {"say":"bye"}]}`

func TestAWholeSession(t *testing.T) {
	p := setup(t, script)
	if s := p.run(0, "start", p.home+"/s.json"); s != "x lead: done\nx lead/t: done\n" {
		t.Fatal(s)
	}
	ev, _ := events(p.home + "/sessions/x")
	var results []string
	for _, e := range ev {
		if e.Event == "end" || e.Event == "done" {
			results = append(results, strings.TrimSpace(e.Result))
		}
	}
	if got := strings.Join(results, "|"); got != "|||t: five|x lead 4|bye|bye" {
		t.Errorf("results %q", got)
	}
	if p.read("a/plan.md") != "plan" || p.read("n") != "1\n2\n3\n4\n5\n" {
		t.Errorf("the project: %q %q", p.read("a/plan.md"), p.read("n"))
	}
	p.run(0, "resume") // nothing left to do
	if p.read("build") != "x\n" {
		t.Error("a finished session ran again")
	}
}

// Killed in the middle, it goes on where it was, and finished steps stay done.
func TestResumeAfterAKill(t *testing.T) {
	p := setup(t, `{"steps":[{"run":"echo 1 >> log"},{"spawn":{"name":"t","steps":[{"run":"echo s >> sub"},{"think":0.8},{"say":"ok"}]}},{"think":0.5},{"run":"echo 2 >> log"},{"wait":["t"]},{"say":"bye"}]}`)
	c := p.cmd("start", p.home+"/s.json")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	c.Process.Kill()
	c.Wait()
	time.Sleep(200 * time.Millisecond) // the subagent dies with it
	if b, _ := exec.Command("pgrep", "-f", p.home).Output(); len(b) > 0 {
		t.Errorf("still running: %s", b)
	}
	f, _ := os.OpenFile(p.home+"/sessions/x/log.jsonl", os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"event":"end","st`) // it was being written
	f.Close()
	if s := p.run(0, "resume"); s != "x lead: done\nx lead/t: done\n" {
		t.Fatal(s)
	}
	if p.read("log") != "1\n2\n" || p.read("sub") != "s\n" {
		t.Errorf("log %q, sub %q", p.read("log"), p.read("sub"))
	}
}

// The check of a step says whether it had its effect before the agent died.
func TestInterruptedSteps(t *testing.T) {
	p := setup(t, `{"steps":[{"run":"echo a >> f; sleep 5","check":"grep -q a f"},{"run":"echo b >> g; [ -e slow ] || { touch slow; sleep 5; }"},{"say":"bye"}]}`)
	for range 2 {
		c := p.cmd(map[bool]string{true: "resume", false: "start"}[p.read("f") != ""], p.home+"/s.json")
		c.Start()
		time.Sleep(300 * time.Millisecond)
		c.Process.Kill()
		c.Wait()
	}
	p.run(0, "resume")
	if p.read("f") != "a\n" || p.read("g") != "b\nb\n" {
		t.Errorf("with a check %q, without %q", p.read("f"), p.read("g"))
	}
}

// A hook that refuses pauses the session before the step, and it can go on.
func TestHooks(t *testing.T) {
	p := setup(t, `{"steps":[{"run":"echo 1 >> log"},{"run":"echo 2 >> log"},{"say":"bye"}]}`)
	p.put(p.home+"/config.json", `{"hooks":{"before":"cat >> `+p.home+`/seen; echo >> `+p.home+`/seen; [ ! -e `+p.home+`/stop ] || ! grep -q '\"step\":1' `+p.home+`/seen"}}`)
	p.put(p.home+"/stop", "")
	c := p.cmd("start", p.home+"/s.json")
	if out, err := c.CombinedOutput(); err == nil || c.ProcessState.ExitCode() != exitPaused {
		t.Fatalf("%v %s", err, out)
	}
	if p.read("log") != "1\n" {
		t.Errorf("log %q", p.read("log"))
	}
	os.Remove(p.home + "/stop")
	if s := p.run(0, "resume"); s != "x lead: done\n" || p.read("log") != "1\n2\n" {
		t.Errorf("%s %q", s, p.read("log"))
	}
	if b, _ := os.ReadFile(p.home + "/seen"); !strings.Contains(string(b), `"when":"before"`) || !strings.Contains(string(b), `"path":"lead"`) {
		t.Errorf("the hook was told %s", b)
	}
}

func TestOnlyOncePerMachine(t *testing.T) {
	p := setup(t, `{"steps":[{"think":0.6},{"say":"bye"}]}`)
	c := p.cmd("start", p.home+"/s.json")
	c.Start()
	time.Sleep(200 * time.Millisecond)
	if out, err := p.cmd("resume").CombinedOutput(); err == nil || !strings.Contains(string(out), "another process") {
		t.Errorf("%v %s", err, out)
	}
	if err := c.Wait(); err != nil {
		t.Error(err)
	}
}

func TestBadScripts(t *testing.T) {
	for _, s := range []string{`{}`, `{"steps":[{}]}`, `{"steps":[{"run":"x","say":"y"}]}`, `{"steps":[{"wait":["nobody"]}]}`, `{"steps":[{"spawn":{"name":"../x","steps":[{"say":"y"}]}}]}`,
		`{"steps":[{"spawn":{"name":"a","steps":[]}}]}`, `nonsense`} {
		p := setup(t, s)
		if err := p.cmd("start", p.home+"/s.json").Run(); err == nil {
			t.Errorf("%s was accepted", s)
		}
	}
}
