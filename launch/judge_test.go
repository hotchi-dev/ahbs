package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
)

func court(t *testing.T) *scene {
	s := stage(t)
	s.Task, s.record.Language = "infra", "go"
	s.temp = false
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "infra", "lib"), 0o755)
	os.WriteFile(filepath.Join(d, "infra", "run"), []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(d, "infra", "lib", "x"), []byte("x"), 0o644)
	s.l.Launch.Judges.Checks = d
	s.l.Launch.Judges.Models = []string{"model-a", "model-b"}
	s.put("checks", "noise\n"+`{"check": "it starts", "ok": true, "saw": "after 3 s"}`+"\n"+`{"check": "a machine dies", "ok": false, "saw": "3 of 40\nsessions stopped"}`+"\n"+`{"check": "a split", "saw": "not reached"}`+"\n")
	s.put("opinion", `{"works": ["It lists sessions."], "broken": ["Moving loses the log."], "missing": [], "unclear": ["The view."]}`)
	return s
}

func TestExamine(t *testing.T) {
	s := court(t)
	found, said, err := s.examine(context.Background(), drafts)
	if err != nil || len(found) != 3 || len(said) != 2 {
		t.Fatalf("%v %v %v", found, said, err)
	}
	if a := s.asked(); a != "judge?from=draft judge?from=draft judge?from=draft judge?from=" {
		t.Errorf("each part needs a fresh copy, and all must leave: %q", a)
	}
	want := `## What the automatic checks saw

- it starts: **works**. after 3 s
- a machine dies: **does not work**. 3 of 40 sessions stopped
- a split: **not tried**. not reached

## Judge 1

Does not work:

- Moving loses the log.

Could not be tried:

- The view.

Works:

- It lists sessions.
`
	got := letter(found, said)
	if !strings.HasPrefix(got, want) || strings.Count(got, "## Judge") != 2 || strings.Contains(got, "model-") {
		t.Errorf("%s", got)
	}
	for _, n := range []string{"draft-checks.jsonl", "draft-model-a.json", "draft-model-b.json"} {
		if !s.have("judged/" + n) {
			t.Errorf("%s was not kept", n)
		}
	}
	// One judge that says nothing does not take the rest along.
	s.put("opinion", "{}")
	if found, said, err := s.examine(context.Background(), drafts); err != nil || len(found) != 3 || len(said) != 0 {
		t.Errorf("%v %v %v", found, said, err)
	}
}

// The draft arrives, the judges are called once, and the lead gets what they say.
func TestTheJudgesAreAsked(t *testing.T) {
	s := court(t)
	s.after(4*time.Hour, 3, false)
	s.draft()
	if s.step(settled, 2); s.sent() != 0 {
		t.Fatal("did not wait for them")
	}
	for end := time.Now().Add(10 * time.Second); !s.have("feedback.md") || s.judging.Load(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no feedback")
		}
	}
	if s.step(settled, 2); s.sent() == 0 && !strings.Contains(s.read("sent"), "Moving loses the log.") || s.Turn != 4 || s.calls != 1 {
		t.Errorf("turn %d, asked %d times, sent %q", s.Turn, s.calls, s.read("sent"))
	}
}

// When their time is up, they leave before the lead goes on.
func TestTheJudgesLeave(t *testing.T) {
	s := court(t)
	s.after(9*time.Hour, 3, false)
	s.draft()
	old := time.Now().Add(-time.Hour)
	os.Chtimes(s.path("draft.tar.gz"), old, old)
	s.st.Judging = true
	if s.step(settled, 2); s.asked() != "judge?from=" || s.sent() != 0 {
		t.Fatalf("sent %q", s.read("sent"))
	}
	s.st.Judging = false
	if s.step(settled, 2); s.Turn != 4 || s.Feedback != "none" {
		t.Errorf("turn %d, feedback %q", s.Turn, s.Feedback)
	}
}

func TestOpinions(t *testing.T) {
	n, bad := 50, 101
	for name, c := range map[string]struct {
		o  opinion
		ok bool
	}{
		"empty":     {opinion{}, false},
		"scored":    {opinion{Works: []string{"x"}, Score: &n, Scores: map[string]int{"core": 0}}, true},
		"too high":  {opinion{Works: []string{"x"}, Score: &bad}, false},
		"one below": {opinion{Works: []string{"x"}, Scores: map[string]int{"core": -1}}, false},
	} {
		if err := c.o.check(); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The real tar, which is strict, has to read it.
func TestChecksArchive(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(d+"/infra/more", 0o755)
	os.WriteFile(d+"/infra/run", []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(d+"/infra/more/last", []byte("odd length"), 0o644)
	pack, err := packed(d, "infra", "run", "checks/")
	if err != nil {
		t.Fatal(err)
	}
	if none, err := packed(d, "infra/given", "", "home/given/"); none != nil || err != nil {
		t.Errorf("a folder that is not there: %d bytes, %v", len(none), err)
	}
	to := t.TempDir()
	c := exec.Command("tar", "-x", "-C", to, "-f", "-")
	c.Stdin = bytes.NewReader(pack)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if b, _ := os.ReadFile(to + "/checks/more/last"); string(b) != "odd length" {
		t.Errorf("%q", b)
	}
	if i, err := os.Stat(to + "/checks/run"); err != nil || i.Mode().Perm()&0o100 == 0 {
		t.Error("run cannot be started")
	}
}

// Whatever a judge's harness is, it gets the model, the prompt and the browser.
func TestEveryJudgeHasAHarness(t *testing.T) {
	for model, want := range map[string]struct{ program, config string }{
		"claude-opus-5-6": {"claude", "mcp.json"},
		"gpt-6.3-astra":   {"codex", ".codex/config.toml"},
		"gemini-4-neon":   {"antigravity", ".gemini/config/mcp_config.json"},
	} {
		home, bin := t.TempDir(), t.TempDir()
		for _, p := range []string{"claude", "codex", "antigravity"} {
			os.WriteFile(filepath.Join(bin, p), []byte("#!/bin/sh\necho \"$0 $*\"; cat; env | grep 8319; cat ~/.codex/config.toml 2>/dev/null; true\n"), 0o755)
		}
		os.WriteFile(filepath.Join(home, "prompt.md"), []byte("Judge \"this\" $HOME\nentry"), 0o600)
		c := exec.Command("bash", "-c", harness, "judge", model, "5")
		c.Env = []string{"HOME=" + home, "PATH=" + bin + ":" + os.Getenv("PATH")}
		out, err := c.Output()
		if err != nil {
			t.Fatalf("%s: %v", model, err)
		}
		for _, x := range []string{"/" + want.program + " ", model, "Judge \"this\" $HOME\nentry", "127.0.0.1:8319"} {
			if !strings.Contains(string(out), x) {
				t.Errorf("%s: no %q in %s", model, x, out)
			}
		}
		b, err := os.ReadFile(filepath.Join(home, want.config))
		if err != nil || !strings.Contains(string(b), "playwright-mcp") {
			t.Errorf("%s: no browser: %v %s", model, err, b)
		}
		if strings.HasSuffix(want.config, ".json") && !json.Valid(b) {
			t.Errorf("%s: %s", model, b)
		}
	}
}

// Everything the judges of a draft may use up fits into the time the lead waits.
func TestTheJudgesFit(t *testing.T) {
	for pace := range 25 {
		p, all := drafts.at(pace), round.At(pace).Judging
		if used := p.checks + round.MostJudges*p.judge + 2*time.Minute; used > all {
			t.Errorf("pace %d: %s of %s", pace, used, all)
		}
	}
}

// Nothing runs beside a check on the same computer, and the judges fill the node.
func TestPasses(t *testing.T) {
	big := round.Node{Name: "big", AtOnce: 3}
	gpu := round.Node{Name: "big-gpu", AtOnce: 2}
	far := round.Node{Name: "far", SSH: "far", AtOnce: 1}
	var slots []round.Slot
	for i, n := range []round.Node{big, gpu, far, big, gpu, big, big, gpu, far, big} {
		slots = append(slots, round.Slot{ID: strconv.Itoa(i), On: n})
	}
	var mu sync.Mutex
	checks, judges, most := map[string]int{}, map[string]int{}, map[string]int{}
	heard := map[string]bool{}
	work := func(m map[string]int, key string) {
		mu.Lock()
		m[key]++
		most[key] = max(most[key], judges[key])
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		m[key]--
		mu.Unlock()
	}
	busy := func(s round.Slot) int {
		mu.Lock()
		defer mu.Unlock()
		n := checks[s.On.SSH]
		for _, x := range []round.Node{big, gpu, far} {
			if x.SSH == s.On.SSH {
				n += judges[x.Name]
			}
		}
		return n
	}
	err := passes(context.Background(), slots, func(s round.Slot) error {
		if n := busy(s); n > 0 {
			t.Errorf("%s is checked beside %d others", s.ID, n)
		}
		work(checks, s.On.SSH)
		if s.ID == "3" {
			return errors.New("does not start")
		}
		return nil
	}, func(s round.Slot) error {
		mu.Lock()
		heard[s.ID] = true
		mu.Unlock()
		work(judges, s.On.Name)
		return nil
	})
	if err == nil || heard["3"] || len(heard) != len(slots)-1 {
		t.Errorf("%v, judged %v", err, heard)
	}
	if most["big"] != 3 || most["big-gpu"] != 2 || most["far"] != 1 {
		t.Errorf("at once: %v", most)
	}
}

func TestMerge(t *testing.T) {
	checks, judges, to := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "to")
	os.WriteFile(checks+"/models.jsonl", []byte("by the entry\n"), 0o600)
	os.WriteFile(checks+"/entry-checks.jsonl", []byte("{}\n"), 0o600)
	os.WriteFile(judges+"/models.jsonl", []byte("by a judge\n"), 0o600)
	if err := errors.Join(merge(to, checks), merge(to, judges)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(to + "/models.jsonl"); string(b) != "by the entry\nby a judge\n" {
		t.Errorf("%q", b)
	}
	if _, err := os.Stat(to + "/entry-checks.jsonl"); err != nil {
		t.Error(err)
	}
}
