package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
)

// engine puts a stand-in for docker first in PATH. It keeps what is sent to
// the thread and to files, and answers whether the lead was told.
const engine = `#!/bin/sh
case "$*" in
*"thread send"*) cat >> "$FAKE/sent"; echo >> "$FAKE/sent" ;;
*"clock told"*) cat "$FAKE/told" ;;
*feedback.md*) cat > "$FAKE/feedback" ;;
*) echo "$*" >> "$FAKE/other" ;;
esac
`

type scene struct {
	*session
	t    *testing.T
	fake string
	st   boxState
}

func stage(t *testing.T) *scene {
	t.Helper()
	fake := t.TempDir()
	for n, b := range map[string]string{"docker": engine, "told": "no"} {
		if err := os.WriteFile(filepath.Join(fake, n), []byte(b), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FAKE", fake)
	t.Setenv("PATH", fake+":"+os.Getenv("PATH"))
	n := round.Node{Name: "n", Sandbox: "container"}
	s := &session{sandbox: sandbox{host{n, &launcher{}}, "s", "tag"}, dir: t.TempDir()}
	s.Thread = "thread-1"
	at := func(d time.Duration) *time.Time { v := time.Now().Add(d); return &v }
	return &scene{s, t, fake, boxState{Started: at(-time.Hour), Draft: at(time.Hour), End: at(3 * time.Hour)}}
}

func (s *scene) step(th thread, quiet int) string {
	s.t.Helper()
	s.quiet = quiet
	done, err := s.session.step(context.Background(), s.st, th)
	if err != nil {
		s.t.Fatal(err)
	}
	return done
}

func (s *scene) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(s.fake, name))
	return string(b)
}

func (s *scene) draftDone(ago time.Duration) {
	v := time.Now().Add(-ago)
	s.st.Draft, s.st.Copied = &v, []string{"draft"}
}

func (s *scene) judges(text string) {
	if err := os.WriteFile(filepath.Join(s.dir, "feedback.md"), []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

var (
	working = thread{Status: "running", ActiveRunID: new(string)}
	settled = thread{Status: "completed"}
)

func TestIdle(t *testing.T) {
	busy := []thread{working, {Status: "completed", BlockedOnThreadWait: true}, {Status: "completed", PendingBackgroundTasks: make([]struct{ Kind string }, 1)},
		{Status: "completed", PendingRequestCount: 1}, {Status: "queued"}, {Status: "waiting"}}
	for _, th := range busy {
		if th.idle() {
			t.Errorf("%+v counts as idle", th)
		}
	}
	if !settled.idle() || !(thread{Status: "failed"}).idle() {
		t.Error("a settled thread counts as busy")
	}
}

// A lead that stops before the draft waits for its feedback.
func TestWaitsForTheDraft(t *testing.T) {
	s := stage(t)
	s.judges("early")
	if d := s.step(settled, 50); d != "" || s.Feedback != "" || s.read("sent") != "" {
		t.Errorf("done %q, feedback %q, sent %q", d, s.Feedback, s.read("sent"))
	}
}

func TestFeedbackReachesAnIdleLead(t *testing.T) {
	s := stage(t)
	s.draftDone(time.Minute)
	if d := s.step(settled, 9); d != "" {
		t.Fatalf("ended (%s) while the judges were still reading", d)
	}
	s.judges("The import loses chunks.")
	if d := s.step(settled, 10); d != "" || s.Feedback != "sent" || !strings.Contains(s.read("sent"), "The import loses chunks.") {
		t.Fatalf("done %q, feedback %q, sent %q", d, s.Feedback, s.read("sent"))
	}
	if d := s.step(working, 0); d != "" {
		t.Errorf("ended while it works on the feedback: %s", d)
	}
	if d := s.step(settled, 2); d != "finished" {
		t.Errorf("done %q", d)
	}
	if n := strings.Count(s.read("sent"), "loses chunks"); n != 1 {
		t.Errorf("sent %d times", n)
	}
}

func TestFeedbackReachesABusyLead(t *testing.T) {
	s := stage(t)
	s.draftDone(time.Minute)
	s.judges("Notes.")
	if d := s.step(working, 0); d != "" || s.Feedback != "left" || s.read("feedback") != "Notes." || s.read("sent") != "" {
		t.Fatalf("done %q, feedback %q, file %q, sent %q", d, s.Feedback, s.read("feedback"), s.read("sent"))
	}
	os.WriteFile(filepath.Join(s.fake, "told"), []byte("yes"), 0o600) // the clock passed it on
	if d := s.step(settled, 2); d != "finished" || s.read("sent") != "" {
		t.Errorf("done %q, sent %q", d, s.read("sent"))
	}
}

func TestEndsWithoutFeedback(t *testing.T) {
	s := stage(t)
	s.draftDone(feedbackFor + time.Minute)
	if d := s.step(settled, 1); d != "" {
		t.Error("ended on the first quiet look")
	}
	if d := s.step(settled, 2); d != "finished without feedback" {
		t.Errorf("done %q", d)
	}
}

func TestErrorsAndQuestionsDoNotEndARun(t *testing.T) {
	s := stage(t)
	s.draftDone(feedbackFor + time.Hour)
	idle := func(d time.Duration) { v := time.Now().Add(-d); s.Idle = &v }
	for i, c := range []struct {
		idle time.Duration
		sent int
	}{{0, 1}, {30 * time.Second, 1}, {61 * time.Second, 2}, {61 * time.Second, 2}, {121 * time.Second, 3}} {
		idle(c.idle)
		if d := s.step(thread{Status: "failed"}, 9); d != "" {
			t.Fatalf("a provider error ended the run: %s", d)
		}
		if n := strings.Count(s.read("sent"), "ended with an error"); n != c.sent || s.Resumed != n {
			t.Errorf("look %d: resumed %d times, told %d, want %d", i, s.Resumed, n, c.sent)
		}
	}
	s.step(thread{Status: "running", ActiveRunID: new(string), PendingRequestCount: 1}, 0)
	if !strings.Contains(s.read("sent"), "Decide yourself") {
		t.Error("a question was left open")
	}
}

// Acting on feedback can take less time than one look. It still counts.
func TestAMessageRestartsTheIdleTime(t *testing.T) {
	s := stage(t)
	s.draftDone(time.Minute)
	s.judges("Notes.")
	long := time.Now().Add(-time.Hour)
	s.Idle = &long
	if s.step(settled, 9); s.Feedback != "sent" || s.Idle != nil || s.quiet != 0 {
		t.Errorf("feedback %q, idle since %v, quiet %d", s.Feedback, s.Idle, s.quiet)
	}
}

func TestQuote(t *testing.T) {
	in := []string{"sh", "-c", `echo "$1" 'two  words'`, "x", "it's $HOME; `id`"}
	out, err := output(host{}.command(context.Background(), "sh", "-c", quote(in)))
	if err != nil || out != "it's $HOME; `id` two  words" {
		t.Errorf("%q %v", out, err)
	}
}

func unpack(t *testing.T, b []byte) map[string]*tar.Header {
	t.Helper()
	m := map[string]*tar.Header{}
	for r := tar.NewReader(bytes.NewReader(b)); ; {
		h, err := r.Next()
		if err == io.EOF {
			return m
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			body, _ := io.ReadAll(r)
			h.PAXRecords = map[string]string{"body": string(body)}
		}
		m[h.Name] = h
	}
}

// Contestants get the rules, their task, the guides and nothing else.
func TestWhatContestantsGet(t *testing.T) {
	r, err := round.Files("../round.json", "../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	r.Launch.Templates = nil
	l := &launcher{Round: r, root: ".."}
	first := map[string]string{}
	for _, slot := range r.Slots {
		if slot.Repeat != 1 {
			continue
		}
		s := newSeed()
		profile(s, slot.Model, r.Helpers[slot.Model.Short], []byte("{}"))
		l.projectSeed(context.Background(), s, slot)
		b, err := s.bytes()
		if err != nil {
			t.Fatal(slot.ID, err)
		}
		m := unpack(t, b)
		body := func(n string) string {
			if h := m[n]; h != nil {
				return h.PAXRecords["body"]
			}
			return ""
		}
		task := "tasks/" + slot.Program.ID
		about := body("work/project/AGENTS.md")
		if !strings.Contains(about, "**"+languages[slot.Language]+"**") || !strings.Contains(about, task+"/README.md") || body("work/project/"+task+"/README.md") == "" || body("work/project/RULES.md") == "" {
			t.Errorf("%s: the assignment is incomplete:\n%s", slot.ID, about)
		}
		var project []string
		for n, h := range m {
			if strings.HasPrefix(n, "work/project/") {
				project = append(project, n)
				if h.Uid != agentID {
					t.Errorf("%s: %s belongs to %d", slot.ID, n, h.Uid)
				}
			}
			for _, bad := range []string{"skills/ahbs", "round.json", "config", "results", "launch/", ".env"} {
				if strings.Contains(strings.TrimPrefix(n, "work/project/"), bad) && strings.HasPrefix(n, "work/") {
					t.Errorf("%s: %s was handed out", slot.ID, n)
				}
			}
			for _, p := range r.Programs {
				if p.ID != slot.Program.ID && strings.Contains(n, "tasks/"+p.ID) {
					t.Errorf("%s: %s is another task's", slot.ID, n)
				}
			}
			if body := h.PAXRecords["body"]; strings.HasPrefix(n, "work/") && strings.Contains(body, slot.Model.ID) && !strings.HasSuffix(n, "RULES.md") {
				t.Errorf("%s: %s names the model", slot.ID, n)
			}
		}
		// The four models of a set start from exactly the same project.
		slices.Sort(project)
		same := strings.Join(project, "\n") + about
		key := slot.Program.ID + slot.Language
		if first[key] == "" {
			first[key] = same
		} else if first[key] != same {
			t.Errorf("%s starts from a different project than the rest of its set", slot.ID)
		}
		var set struct {
			ProviderInstances map[string]struct{ Enabled bool }
		}
		if err := json.Unmarshal([]byte(body("home/agent/.t3/userdata/settings.json")), &set); err != nil {
			t.Fatal(err)
		}
		for n, p := range set.ProviderInstances {
			if p.Enabled != (n == slot.Model.Provider) {
				t.Errorf("%s: provider %s enabled: %t", slot.ID, n, p.Enabled)
			}
		}
	}
	if len(first) != 6 {
		t.Errorf("checked %d of 6 task and language pairs", len(first))
	}
}

func TestPod(t *testing.T) {
	r, err := round.Files("../round.json", "../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	s := sandbox{host{round.Node{Name: "server", KubeNode: "server-1", Sandbox: "pod"}, &launcher{Round: r}}, "route-rust-opus-1", "abc"}
	var p struct {
		Metadata struct{ Name string }
		Spec     struct {
			NodeSelector                 map[string]string
			AutomountServiceAccountToken *bool
			Containers                   []struct {
				Image     string
				Resources struct{ Limits map[string]string }
			}
		}
	}
	if err := json.Unmarshal(s.pod(), &p); err != nil {
		t.Fatal(err)
	}
	c := p.Spec.Containers[0]
	if p.Metadata.Name != "ahbs-route-rust-opus-1" || p.Spec.NodeSelector["kubernetes.io/hostname"] != "server-1" || p.Spec.AutomountServiceAccountToken == nil || *p.Spec.AutomountServiceAccountToken ||
		c.Resources.Limits["cpu"] != "8" || c.Resources.Limits["memory"] != "8Gi" || c.Resources.Limits["ephemeral-storage"] != "64Gi" || c.Image != "localhost/ahbs-sandbox:abc" {
		t.Errorf("%+v", p)
	}
}
