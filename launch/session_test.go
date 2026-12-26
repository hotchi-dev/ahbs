package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
	"github.com/hotchi-dev/ahbs/usage"
)

// engine puts a stand-in for docker first in PATH. It keeps what is sent to
// the thread and to files, and answers whether the lead was told.
const engine = `#!/bin/sh
case "$*" in
*"ps -a"*) cat "$FAKE/ps" 2>/dev/null; exit 0 ;;
*"ctl status"*) cat "$FAKE/status" ;;
*"thread list"*) cat "$FAKE/threads" ;;
*"image inspect"*) exit 0 ;;
*"container inspect"*) echo "id-of-it $(cat "$FAKE/label" 2>/dev/null)" ;;
"run -d"*) echo "no room" >&2; exit 1 ;;
"rm -f"*) echo "$*" >> "$FAKE/removed"; : > "$FAKE/ps" ;;
*"thread send"*) [ -e "$FAKE/deaf" ] && exit 1; cat >> "$FAKE/sent"; echo >> "$FAKE/sent" ;;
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
	s := &session{sandbox: sandbox{host{n, &launcher{results: t.TempDir(), root: "..", owner: "me123456"}}, "s", "tag"}, dir: t.TempDir()}
	s.temp = true
	s.Slot.Model = round.Model{ID: "m", Provider: "codex", Short: "x"}
	s.Thread = "thread-1"
	at := func(d time.Duration) *time.Time { v := time.Now().Add(d); return &v }
	s.gate = &gate{log: func(string, any) error { return nil }}
	t.Cleanup(func() {
		if s.unlink != nil {
			s.unlink()
		}
	})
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
	sent := v.Add(-2 * time.Hour)
	s.st.Draft, s.st.Copied = &v, []string{"draft"}
	s.Sent, s.st.Started = &sent, &sent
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

func TestFeedbackIsSentAgainWhenItFails(t *testing.T) {
	s := stage(t)
	s.draftDone(time.Minute)
	s.judges("Notes.")
	deaf := filepath.Join(s.fake, "deaf")
	os.WriteFile(deaf, nil, 0o600)
	s.quiet = 5
	if done, err := s.session.step(context.Background(), s.st, settled); err == nil || done != "" || s.Feedback == "sent" {
		t.Fatalf("done %q, feedback %q, %v", done, s.Feedback, err)
	}
	os.Remove(deaf)
	if d := s.step(settled, 6); d != "" || s.Feedback != "sent" || !strings.Contains(s.read("sent"), "Notes.") {
		t.Errorf("done %q, feedback %q, sent %q", d, s.Feedback, s.read("sent"))
	}
}

func (s *scene) put(name, text string) {
	if err := os.WriteFile(filepath.Join(s.fake, name), []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// there puts a container on the node, made by this launcher.
func (s *scene) there() {
	s.put("ps", "ahbs-s-me123\n")
	s.put("label", s.l.owner)
}

// The launcher died after the prompt was sent and before it wrote that down.
func TestAStartedSessionIsNeverThrownAway(t *testing.T) {
	s := stage(t)
	s.Thread, s.Status = "", "starting"
	sent := time.Now()
	s.Sent = &sent
	if err := s.bring(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "is gone") || s.read("removed") != "" {
		t.Fatalf("a sandbox that is gone: %v, removed %q", err, s.read("removed"))
	}
	s.there()
	if err := s.bring(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "unknown whether") || s.read("removed") != "" {
		t.Fatalf("a sandbox that does not answer: %v, removed %q", err, s.read("removed"))
	}
	s.put("status", `{"Started":"2026-12-26T01:00:00Z","Linked":true}`)
	if err := s.bring(context.Background(), "x"); err == nil || s.read("removed") != "" {
		t.Fatalf("T3 Code does not answer: %v, removed %q", err, s.read("removed"))
	}
	for _, odd := range []string{`{"threads":[]}`, `null`, `[{"id":"t-1"}]`, `starting…`} {
		s.put("threads", odd)
		if err := s.bring(context.Background(), "x"); err == nil || s.read("removed") != "" {
			t.Fatalf("an answer of %s: %v, removed %q", odd, err, s.read("removed"))
		}
	}
	s.put("threads", `[{"threadId":"helper"},{"threadId":"t-1"}]`)
	if err := s.bring(context.Background(), "x"); err != nil || s.Status != "running" || s.Thread != "t-1" || s.Started == nil || s.read("removed") != "" {
		t.Fatalf("%v, status %s, thread %s, removed %q", err, s.Status, s.Thread, s.read("removed"))
	}
}

func TestAnAttemptWithoutAPromptIsReplaced(t *testing.T) {
	s := stage(t)
	s.Thread, s.Status = "", "starting"
	s.there()
	for _, sent := range []*time.Time{nil, new(time.Time)} { // the second: it went out, but never arrived
		s.there()
		s.Sent = sent
		s.put("removed", "")
		s.put("status", `{"Started":"2026-12-26T01:00:00Z"}`)
		s.put("threads", `[]`)
		if err := s.bring(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "no room") || !strings.Contains(s.read("removed"), "id-of-it") {
			t.Errorf("sent %v: %v, removed %q", sent, err, s.read("removed"))
		}
	}
	// The sandbox is not there, for example because creating it failed.
	s.put("ps", "")
	s.Sent = nil
	if err := s.bring(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "no room") {
		t.Errorf("%v", err)
	}
}

// Something of the same name that another launcher, or a person, made.
func TestOthersThingsStay(t *testing.T) {
	s := stage(t)
	ctx := context.Background()
	for _, label := range []string{"", "<no value>", "somebody-else"} {
		s.put("ps", "ahbs-s-other\nahbs-s-me123\n")
		s.put("label", label)
		if err := s.remove(ctx); err == nil || !strings.Contains(err.Error(), "did not make") {
			t.Errorf("remove with mark %q: %v", label, err)
		}
		if err := s.create(ctx); err == nil || !strings.Contains(err.Error(), "already has") {
			t.Errorf("create with mark %q: %v", label, err)
		}
	}
	s.put("ps", "ahbs-s-other\n")
	if err := s.remove(ctx); err != nil {
		t.Errorf("nothing to remove: %v", err)
	}
	s.there()
	s.put("label", "me12399999") // another launcher whose id starts the same
	if err := s.remove(ctx); err == nil {
		t.Error("removed another copy's sandbox")
	}
	if s.read("removed") != "" {
		t.Errorf("removed %q", s.read("removed"))
	}
}

// With one part of somebody else's, none is dropped.
func TestDropIsAllOrNothing(t *testing.T) {
	s := stage(t)
	me := s.l.owner
	var dropped []string
	p := func(name, handle, owner string) part {
		return part{name, func(context.Context) (string, string, error) { return handle, owner, nil }, func(_ context.Context, h string) error { dropped = append(dropped, h); return nil }}
	}
	if err := s.drop(context.Background(), []part{p("a", "1", me), p("b", "2", "other")}); err == nil || len(dropped) != 0 {
		t.Errorf("%v, dropped %v", err, dropped)
	}
	if err := s.drop(context.Background(), []part{p("a", "", ""), p("b", "2", me)}); err != nil || !slices.Equal(dropped, []string{"2"}) {
		t.Errorf("%v, dropped %v", err, dropped)
	}
}

// Folders on a node carry the mark inside. This runs the real shell script.
func TestFolderMark(t *testing.T) {
	s := stage(t)
	s.Disk = t.TempDir()
	s.sandbox.Node.Disk = s.Disk
	ctx := context.Background()
	if err := s.makePlace(ctx, s.name(), "work", "home"); err != nil {
		t.Fatal(err)
	}
	if err := s.makePlace(ctx, s.name()); err == nil {
		t.Error("made the same folder twice")
	}
	me := s.l.owner
	parts := s.parts()
	handle, owner, err := parts[len(parts)-1].look(ctx)
	if err != nil || handle != s.Disk+"/ahbs/ahbs-s-me123" || owner != me {
		t.Errorf("%q %q %v", handle, owner, err)
	}
	os.Remove(handle + "/owner")
	if err := s.remove(ctx); err == nil || !strings.Contains(err.Error(), "did not make") {
		t.Errorf("an unmarked folder: %v", err)
	}
}

func TestLateFeedbackIsNotPassedOn(t *testing.T) {
	s := stage(t)
	s.draftDone(feedbackFor + time.Minute)
	s.judges("Too late.")
	if d := s.step(working, 0); d != "" || s.Feedback != "too late" || s.read("feedback") != "" {
		t.Errorf("done %q, feedback %q", d, s.Feedback)
	}
	if d := s.step(settled, 2); d != "finished without feedback" || s.read("sent") != "" {
		t.Errorf("done %q, sent %q", d, s.read("sent"))
	}
	// Handed in on time, but the launcher was away.
	s = stage(t)
	s.draftDone(feedbackFor + time.Hour)
	s.judges("In time.")
	// The clock in the sandbox is an hour slow. That must not matter.
	for _, p := range []**time.Time{&s.st.Started, &s.st.Draft} {
		v := (*p).Add(-time.Hour)
		*p = &v
	}
	early := time.Now().Add(-feedbackFor - 50*time.Minute)
	os.Chtimes(s.path("feedback.md"), early, early)
	if s.step(settled, 2); s.Feedback != "sent" || !strings.Contains(s.read("sent"), "In time.") {
		t.Errorf("feedback %q, sent %q", s.Feedback, s.read("sent"))
	}
}

func TestCount(t *testing.T) {
	s := stage(t)
	at := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	log := func(cs ...call) {
		var b []byte
		for _, c := range cs {
			l, _ := json.Marshal(c)
			b = append(append(b, l...), '\n')
		}
		os.WriteFile(s.path("models.jsonl"), b, 0o600)
	}
	ok := func(n int64) call {
		return call{At: at, Path: "/v1/messages", Model: "claude-opus-5-6", Status: 200, Tokens: &usage.Tokens{Fresh: n, Output: 10}}
	}
	total := func() (v struct {
		Helpers int
		Total   usage.Total
	}) {
		b, _ := os.ReadFile(s.path("metered.json"))
		json.Unmarshal(b, &v)
		return
	}
	log(ok(100), ok(200))
	os.WriteFile(s.path("usage.json"), []byte(`{"Helpers":1,"Total":{"Fresh":300,"Output":20,"Helper":{"Fresh":50,"Output":5}}}`), 0o600)
	if err := s.count(); err != nil || len(s.Notes) != 0 {
		t.Fatal(err, s.Notes)
	}
	if v := total(); v.Helpers != 1 || v.Total.Fresh != 300 || v.Total.Helper.Fresh != 50 || v.Total.USD == 0 {
		t.Errorf("%+v", v)
	}
	none, cut := ok(0), ok(5)
	none.Tokens, cut.Cut = nil, true
	log(ok(100), ok(200), ok(4000), none, cut, call{At: at, Path: "/v1/models", Status: 200})
	if b, err := os.ReadFile(s.path("metered.json")); err != nil || !strings.Contains(string(b), `"Helpers": 1`) {
		t.Error(string(b), err)
	}
	if err := s.count(); err != nil || len(s.Notes) != 3 {
		t.Errorf("%v %q", err, s.Notes)
	}
	if b, _ := os.ReadFile(s.path("metered.json")); !strings.Contains(string(b), "came without a token count") {
		t.Error("the PDF tool would take a total that is too low")
	}
	if v := total(); v.Helpers != 0 || v.Total.Fresh != 4305 {
		t.Errorf("an edited harness log changed the total: %+v", v)
	}
}

func TestWorked(t *testing.T) {
	s := stage(t)
	s.l.Hours = 4
	sent, idle := time.Unix(1000, 0), time.Unix(9999, 0)
	s.Sent, s.gate.last = &sent, sent.Add(90*time.Second)
	if w := s.worked(); w != "1m30s" {
		t.Errorf("still going: %s", w)
	}
	s.length = time.Hour // cut off with a command still running
	if w := s.worked(); w != "1h0m0s" {
		t.Errorf("cut off: %s", w)
	}
	s.Idle = &idle // the lead had stopped long before the session ended
	if w := s.worked(); w != "1m30s" {
		t.Errorf("stopped by itself: %s", w)
	}
}

func TestGaps(t *testing.T) {
	p := filepath.Join(t.TempDir(), "r")
	write := func(seconds ...int) {
		var b strings.Builder
		for _, n := range seconds {
			fmt.Fprintf(&b, "{\"At\":%q}\n", time.Unix(int64(n), 0).UTC().Format(time.RFC3339))
		}
		os.WriteFile(p, []byte(b.String()), 0o600)
	}
	full := make([]int, 300)
	for i := range full {
		full[i] = i
	}
	from, to := time.Unix(0, 0), time.Unix(299, 0)
	for name, c := range map[string]struct {
		seconds []int
		gap     bool
	}{"all of it": {full, false}, "a hole": {append(full[:100:100], full[200:]...), true}, "no beginning": {full[100:], true}, "no end": {full[:200], true}, "nothing": {nil, true}} {
		if write(c.seconds...); (gaps(p, &from, &to) != "") != c.gap {
			t.Errorf("%s: %q", name, gaps(p, &from, &to))
		}
	}
}

// A folder is one launcher's at a time, and a test empties its own only then.
func TestOneLauncherPerSession(t *testing.T) {
	s := stage(t)
	l, ctx := s.l, context.Background()
	key := filepath.Join(s.fake, "docker") // any readable file
	l.Launch.Models = round.Endpoint{URL: "http://x", KeyFile: key}
	locks.Store("tag of n", tagged{"amd64", "tag"})
	defer locks.Delete("tag of n")
	slot := round.Slot{ID: "one", On: s.sandbox.Node}
	first, err := l.session(ctx, slot, "k", false)
	if err != nil {
		t.Fatal(err)
	}
	first.Thread = "kept"
	if err := first.save(); err != nil {
		t.Fatal(err)
	}
	if _, err := l.session(ctx, slot, "k", true); err == nil {
		t.Fatal("two launchers have the same session")
	}
	first.lock.Close()
	again, err := l.session(ctx, slot, "k", false)
	if err != nil || again.Thread != "kept" {
		t.Fatalf("%v, thread %q", err, again.Thread)
	}
	again.lock.Close()
	if err := os.WriteFile(again.path("run.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := l.session(ctx, slot, "k", false); err == nil {
		t.Fatal("a damaged record was taken for a new session")
	}
	empty, err := l.session(ctx, slot, "k", true)
	if err != nil || empty.Thread != "" || empty.have("run.json") {
		t.Errorf("%v, thread %q", err, empty.Thread)
	}
}

func TestAnswersAreCapped(t *testing.T) {
	c := capped{left: 10}
	if n, err := c.Write([]byte("0123456789")); n != 10 || err != nil {
		t.Error(n, err)
	}
	if _, err := c.Write([]byte("x")); err == nil {
		t.Error("wrote past the limit")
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
	s := sandbox{host{round.Node{Name: "server", KubeNode: "server-1", Sandbox: "pod"}, &launcher{Round: r, owner: "abcdefgh"}}, "route-rust-opus-1", "abc"}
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
	if err := json.Unmarshal(s.pod("me"), &p); err != nil {
		t.Fatal(err)
	}
	c := p.Spec.Containers[0]
	if p.Metadata.Name != "ahbs-route-rust-opus-1-abcde" || p.Spec.NodeSelector["kubernetes.io/hostname"] != "server-1" || p.Spec.AutomountServiceAccountToken == nil || *p.Spec.AutomountServiceAccountToken ||
		c.Resources.Limits["cpu"] != "8" || c.Resources.Limits["memory"] != "8Gi" || c.Resources.Limits["ephemeral-storage"] != "64Gi" || c.Image != "localhost/ahbs-sandbox:abc" {
		t.Errorf("%+v", p)
	}
}
