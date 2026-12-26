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
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
	"github.com/hotchi-dev/ahbs/usage"
)

// engine puts a stand-in for docker first in PATH. It keeps what is sent to
// the thread and what the sandbox was asked.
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
*"box judge tar "*) cat > /dev/null ;;
*"/judge/checks/run"*) echo >> "$FAKE/ran"; cat "$FAKE/checks"; [ -e "$FAKE/exit" ] && exit "$(cat "$FAKE/exit")"; exit 0 ;;
*"cat ~/opinion.json"*) echo >> "$FAKE/asked"; cat "$FAKE/opinion" ;;
*"box judge "*) cat > /dev/null ;;
*"ctl go"*) echo "$*" | sed 's/.*ctl //' >> "$FAKE/ctl"; [ -e "$FAKE/mute" ] && exit 1; echo '{}' ;;
*" ctl "*) echo "$*" | sed 's/.*ctl //' >> "$FAKE/ctl"; echo '{}' ;;
*"thread show"*) if [ -e "$FAKE/show" ]; then cat "$FAKE/show"; else echo '{}'; fi ;;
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
	for n, b := range map[string]string{"docker": engine} {
		if err := os.WriteFile(filepath.Join(fake, n), []byte(b), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FAKE", fake)
	t.Setenv("PATH", fake+":"+os.Getenv("PATH"))
	n := round.Node{Name: "n", Sandbox: "container"}
	s := &session{sandbox: sandbox{host: host{n, &launcher{results: t.TempDir(), root: "..", owner: "me123456"}}, id: "s", tag: "tag"}, dir: t.TempDir()}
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
	for i, x := range round.Turns {
		text := fmt.Sprintf("Prompt %d.", i+1)
		if x.Judged {
			text += " {{feedback}}"
		}
		s.turns = append(s.turns, turn{x, text})
	}
	s.times = round.At(1)
	x := &scene{s, t, fake, boxState{Started: at(-time.Hour)}}
	x.after(0, 1, true)
	return x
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

// after puts the session this long after its start, with so many turns sent. The
// lead is at work, or has stopped and its time with it.
func (s *scene) after(d time.Duration, turns int, working bool) {
	sent, now := time.Now().Add(-d), time.Now()
	s.Sent, s.Turn, s.st.Started, s.st.Turn, s.st.Work = &sent, turns, &sent, turns, nil
	if working {
		s.st.Work = &now
	}
}

// asked returns what the sandbox was asked since the last time.
func (s *scene) asked() string {
	b := strings.TrimSpace(s.read("ctl"))
	s.put("ctl", "")
	return strings.ReplaceAll(b, "\n", " ")
}

// draft is copied and here.
func (s *scene) draft() {
	s.st.Copied = []string{"draft"}
	if err := os.WriteFile(s.path("draft.tar.gz"), nil, 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// sent is the number of the last prompt that arrived.
func (s *scene) sent() (n int) {
	all := strings.Split(strings.TrimSpace(s.read("sent")), "Prompt ")
	fmt.Sscan(strings.TrimSuffix(all[len(all)-1], "."), &n)
	return n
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

// Every turn comes, in order, none early, and only to a lead that has stopped.
func TestTurnsComeWhenDue(t *testing.T) {
	s := stage(t)
	s.after(29*time.Minute, 1, true)
	if s.step(working, 0); s.asked() != "" {
		t.Fatal("disturbed a working lead")
	}
	if s.step(settled, 1); s.asked() != "pause" || s.sent() != 0 {
		t.Fatal("its time did not stop at once")
	}
	s.after(29*time.Minute, 1, false)
	if d := s.step(settled, 50); d != "" || s.sent() != 0 || s.asked() != "" {
		t.Fatalf("early: done %q, sent %q", d, s.read("sent"))
	}
	s.after(149*time.Minute, 1, true) // planning ran far over: nothing is left out
	if s.step(working, 0); s.sent() != 0 {
		t.Fatal("interrupted a working lead")
	}
	s.after(149*time.Minute, 1, false)
	if s.step(settled, 1); s.sent() != 0 {
		t.Fatal("sent on the first quiet look")
	}
	if s.step(settled, 2); s.sent() != 2 || s.Turn != 2 || s.asked() != "turn?n=2&max=0s&grace=2m0s go?n=2" {
		t.Fatalf("turn %d, sent %q", s.Turn, s.read("sent"))
	}
	s.after(149*time.Minute, 2, false)
	if s.step(settled, 2); s.sent() != 2 {
		t.Fatal("the third turn came early")
	}
	s.after(151*time.Minute, 2, false)
	if s.step(settled, 2); s.sent() != 3 || s.Turn != 3 || s.asked() != "turn?n=3&max=1h30m0s&grace=2m0s go?n=3" {
		t.Fatalf("turn %d, sent %q", s.Turn, s.read("sent"))
	}
	// Then the draft is copied, and the judges have their time.
	s.after(4*time.Hour, 3, false)
	if s.step(settled, 2); s.sent() != 3 || s.asked() != "draft" {
		t.Fatalf("sent %q", s.read("sent"))
	}
	s.st.Copied = []string{"draft"}
	if s.step(settled, 2); s.sent() != 3 || s.asked() != "" {
		t.Fatal("did not wait for the draft")
	}
	s.draft()
	if d := s.step(settled, 2); d != "" || s.sent() != 3 {
		t.Fatalf("did not wait for the judges: %q, sent %q", d, s.read("sent"))
	}
	s.judges("The import loses chunks.\n")
	if s.step(settled, 2); s.sent() != 4 || !strings.HasSuffix(s.read("sent"), "Prompt 4. The judges' feedback on your draft:\n\nThe import loses chunks.\n") || s.Feedback != "sent" {
		t.Fatalf("feedback %q, sent %q", s.Feedback, s.read("sent"))
	}
	s.after(5*time.Hour, 4, false)
	if d := s.step(settled, 2); d != "" || s.sent() != 5 {
		t.Fatalf("done %q, sent %q", d, s.read("sent"))
	}
	s.after(5*time.Hour, 5, true)
	if d := s.step(working, 0); d != "" {
		t.Fatalf("ended at work: %q", d)
	}
	s.after(5*time.Hour, 5, false)
	if d := s.step(settled, 2); d != "finished" {
		t.Errorf("done %q", d)
	}
}

// The judges' time starts with the draft. What they hand in later is not passed
// on, even if the launcher only looks later. Without a draft nobody waits.
func TestTheJudgesHaveALimit(t *testing.T) {
	const late, none = "no feedback in time", "could not get your draft"
	for name, c := range map[string]struct {
		shown, handed time.Duration // ago, zero for never
		waited        time.Duration
		noDraft       bool
		want          string // "" to wait
	}{
		"still reading":           {round.Judging - time.Minute, 0, 0, false, ""},
		"never handed in":         {round.Judging + time.Second, 0, 0, false, late},
		"in time, seen later":     {3 * time.Hour, 150 * time.Minute, 0, false, "Notes."},
		"too late, seen at once":  {round.Judging + time.Minute, 30 * time.Second, 0, false, late},
		"the copy takes its time": {0, 0, copying - time.Minute, false, ""},
		"the copy never comes":    {0, 0, copying + time.Minute, false, none},
		"the copy failed":         {0, 0, 0, true, none},
	} {
		s := stage(t)
		s.after(9*time.Hour, 3, false)
		ago := func(d time.Duration) *time.Time { v := time.Now().Add(-d); return &v }
		s.st.NoDraft = c.noDraft
		if s.Judging = ago(c.waited); c.shown > 0 {
			s.draft()
			s.Judging = ago(c.shown)
			os.Chtimes(s.path("draft.tar.gz"), *ago(c.shown), *ago(c.shown))
		}
		if c.handed > 0 {
			s.judges("Notes.")
			os.Chtimes(s.path("feedback.md"), *ago(c.handed), *ago(c.handed))
		}
		if s.step(settled, 2); c.want == "" && s.sent() != 0 || !strings.Contains(s.read("sent"), c.want) || (s.Turn == 4) != (c.want != "") {
			t.Errorf("%s: turn %d, sent %q", name, s.Turn, s.read("sent"))
		}
	}
}

// The sandbox ends a turn at its limit. That is not taken for a provider error,
// and the next turn comes.
func TestAfterATurnIsEnded(t *testing.T) {
	s := stage(t)
	s.after(5*time.Hour, 3, false)
	s.st.Halted = true
	if s.step(working, 0); s.asked() != "" { // T3 Code started the harness again
		t.Fatal("the turn was allowed to go on")
	}
	s.draft()
	s.judges("Notes.")
	if s.step(thread{Status: "failed"}, 2); s.sent() != 4 && !strings.Contains(s.read("sent"), "Notes.") || s.Resumed != 0 || s.Halted != 1 {
		t.Errorf("resumed %d times, halted %d, sent %q", s.Resumed, s.Halted, s.read("sent"))
	}
}

// T3 Code can look settled between two parts of the same turn.
func TestALeadThatWasNotDone(t *testing.T) {
	s := stage(t)
	s.after(time.Hour, 2, false)
	if s.step(working, 0); s.asked() != "turn?n=2&max=0s&grace=2m0s go?n=2" || s.sent() != 0 {
		t.Error("its time still stands still")
	}
	s.st.Turn = 3 // the next prompt was refused, or so it seemed
	if s.step(working, 0); s.asked() != "turn?n=3&max=1h30m0s&grace=2m0s go?n=3" || s.sent() != 0 {
		t.Error("a lead at work stays frozen")
	}
}

// Whenever the launcher ends or T3 Code refuses, each prompt arrives once.
func TestAPromptArrivesOnce(t *testing.T) {
	s := stage(t)
	s.after(4*time.Hour, 3, false)
	s.draft()
	s.judges("Notes.")
	deaf := filepath.Join(s.fake, "deaf")
	os.WriteFile(deaf, nil, 0o600)
	s.quiet = 5
	if done, err := s.session.step(context.Background(), s.st, settled); err == nil || done != "" || s.Turn != 3 || s.Feedback != "" || s.asked() != "turn?n=4&max=0s&grace=2m0s pause" {
		t.Fatalf("done %q, turn %d, feedback %q, %v", done, s.Turn, s.Feedback, err)
	}
	os.Remove(deaf)
	s.st.Turn, s.st.Held = 4, true // the sandbox is ahead now
	if d := s.step(settled, 6); d != "" || s.Turn != 4 || s.Feedback != "sent" || strings.Count(s.read("sent"), "Notes.") != 1 || s.asked() != "turn?n=4&max=0s&grace=2m0s go?n=4" {
		t.Errorf("done %q, turn %d, feedback %q, sent %q", d, s.Turn, s.Feedback, s.read("sent"))
	}
	// The prompt arrived, but the launcher ended before it wrote that down.
	s.after(5*time.Hour, 4, true)
	s.st.Turn, s.st.Held = 5, true
	s.put("show", `{"thread": {"status": "completed"}, "messages": [{"role": "user", "text": "Prompt 4. x"}, {"role": "assistant", "text": "y"}, {"role": "user", "text": "Prompt 5."}]}`)
	if s.step(settled, 1); s.Turn != 5 || s.sent() == 5 {
		t.Errorf("turn %d, sent %q", s.Turn, s.read("sent"))
	}
	// The sandbox knows that it arrived, and the thread is too long to look.
	s = stage(t)
	s.after(5*time.Hour, 3, true)
	s.st.Turn = 4
	s.judges("Notes.")
	if s.step(settled, 1); s.Turn != 4 || s.Feedback != "sent" || s.sent() != 0 || s.asked() != "pause" {
		t.Errorf("turn %d, feedback %q, sent %q", s.Turn, s.Feedback, s.read("sent"))
	}
}

// A lead at work whose prompt nobody has confirmed must not lose its time.
func TestAnUnconfirmedTurn(t *testing.T) {
	s := stage(t)
	s.after(time.Hour, 2, true)
	s.st.Held = true
	if s.step(working, 0); s.asked() != "" {
		t.Error("confirmed, although something else may keep it busy")
	}
	s.put("show", `{"thread": {"status": "running"}, "messages": [{"role": "user", "text": "Prompt 2."}]}`)
	if s.step(working, 0); s.asked() != "turn?n=2&max=0s&grace=2m0s go?n=2" {
		t.Error("not confirmed")
	}
	if s.step(settled, 1); s.asked() != "go?n=2" {
		t.Error("its work would not have counted")
	}
}

// The prompt arrived, but the sandbox did not hear of it.
func TestAConfirmationThatFails(t *testing.T) {
	s := stage(t)
	s.after(time.Hour, 1, false)
	s.put("mute", "")
	s.quiet = 2
	if _, err := s.session.step(context.Background(), s.st, settled); err == nil || s.Turn != 1 || s.sent() != 2 {
		t.Fatalf("turn %d, sent %q, %v", s.Turn, s.read("sent"), err)
	}
	os.Remove(filepath.Join(s.fake, "mute"))
	s.asked()
	s.after(time.Hour, 1, true)
	s.st.Turn, s.st.Held = 2, true
	s.put("show", `{"thread": {"status": "completed"}, "messages": [{"role": "user", "text": "Prompt 2."}]}`)
	if s.step(settled, 1); s.Turn != 2 || strings.Count(s.read("sent"), "Prompt 2") != 1 || s.asked() != "turn?n=2&max=0s&grace=2m0s go?n=2" {
		t.Errorf("turn %d, sent %q", s.Turn, s.read("sent"))
	}
}

func TestAfterTheSandboxWasDown(t *testing.T) {
	s := stage(t)
	s.after(3*time.Hour, 3, false)
	s.st.Broken = true
	if s.step(settled, 2); s.asked() != "turn?n=3&max=1h30m0s&grace=2m0s" || !strings.Contains(s.read("sent"), "Go on where you stopped") || s.Turn != 3 {
		t.Errorf("turn %d, sent %q", s.Turn, s.read("sent"))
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
	// An answer that failed has no count. If the harness has the same total, nothing is missing.
	log(ok(100), ok(200), none)
	if err := s.count(); err != nil || len(s.Notes) != 1 {
		t.Errorf("%v %q", err, s.Notes)
	}
	if b, _ := os.ReadFile(s.path("metered.json")); strings.Contains(string(b), "came without") || total().Helpers != 1 {
		t.Errorf("a complete count is refused: %s", b)
	}
	s.Notes = nil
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

func TestErrorsAndQuestionsDoNotEndARun(t *testing.T) {
	s := stage(t)
	s.after(3*time.Hour, 5, true)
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
		l.projectSeed(context.Background(), s, slot, 8)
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
		about := body("work/project/START_HERE.md")
		if !strings.Contains(about, "**"+languages[slot.Language]+"**") || !strings.Contains(about, task+"/README.md") || body("work/project/"+task+"/README.md") == "" || body("work/project/RULES.md") == "" {
			t.Errorf("%s: the assignment is incomplete:\n%s", slot.ID, about)
		}
		if h := m["work/project/AGENTS.md"]; h == nil || body("work/project/AGENTS.md") != "" || body("work/project/CLAUDE.md") != "@AGENTS.md\n" || body("work/project/care/tools.md") == "" {
			t.Errorf("%s: AGENTS.md must be there and empty, and the care package complete", slot.ID)
		}
		if has := l.For(slot.Program, slot.On); !strings.Contains(about, fmt.Sprintf("%d cores, %d GB of memory", has.CPUs, has.MemoryGiB)) || strings.Contains(about, "graphics") != (slot.Program.GPUGiB > 0) {
			t.Errorf("%s: START_HERE.md has other limits than the sandbox", slot.ID)
		}
		var project []string
		for n, h := range m {
			if strings.HasPrefix(n, "work/project/") {
				project = append(project, n)
				if h.Uid != agentID {
					t.Errorf("%s: %s belongs to %d", slot.ID, n, h.Uid)
				}
			}
			for _, bad := range []string{"skills/ahbs", "round.json", "/config.", "results", "launch/", ".env", "turns/"} {
				if strings.Contains(strings.TrimPrefix(n, "work/project/"), bad) && strings.HasPrefix(n, "work/") {
					t.Errorf("%s: %s was handed out", slot.ID, n)
				}
			}
			for _, p := range r.Programs {
				if p.ID != slot.Program.ID && strings.Contains(n, "tasks/"+p.ID) {
					t.Errorf("%s: %s is another task's", slot.ID, n)
				}
			}
			if body := h.PAXRecords["body"]; strings.HasPrefix(n, "work/project/") && !strings.Contains(n, "/skills/") && strings.Contains(body, "{{") {
				t.Errorf("%s: %s still has a placeholder", slot.ID, n)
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

// A command that the lead left in the background keeps its turn, but not forever.
func TestAForgottenCommandEndsTheTurn(t *testing.T) {
	left := thread{Status: "completed", PendingBackgroundTasks: []struct{ Kind string }{{"command"}}}
	if left.idle() || !left.waits() || settled.waits() || working.waits() {
		t.Error("what is a lead waiting for?")
	}
	if n := len(left.PendingBackgroundTasks); n != 1 {
		t.Error("asking changed it")
	}
	s := stage(t)
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d) }
	for _, x := range []struct {
		began, last time.Duration
		open        int64
		want        bool
	}{{time.Hour, 11 * time.Minute, 0, true}, {time.Hour, 9 * time.Minute, 0, false}, {time.Hour, 11 * time.Minute, 1, false}, {time.Minute, time.Hour, 0, false}} {
		s.gate.last = ago(x.last)
		s.gate.open.Store(x.open)
		if got := s.silent(ago(x.began)); got != x.want {
			t.Errorf("%+v: %t", x, got)
		}
	}
}

// The prompts of all turns exist, and the one after the judges has their feedback.
func TestPrompts(t *testing.T) {
	ts, err := (&launcher{root: ".."}).prompts(context.Background(), "HEAD", 1)
	if err != nil {
		t.Fatal(err)
	}
	for i, x := range ts {
		if x.Turn != round.Turns[i] || strings.Contains(x.Text, "{{feedback}}") != x.Judged {
			t.Errorf("turn %d, %s: %s", i+1, x.Name, x.Text)
		}
	}
	if len(ts) != len(round.Turns) || !strings.Contains(ts[0].Text, "START_HERE.md") {
		t.Errorf("%d turns", len(ts))
	}
}

// A session at a higher pace is told what the times in its texts mean, and the
// sandbox gets the same ones.
func TestPace(t *testing.T) {
	want := "The budget is 30m of work, building begins at 3m45s, debugging at 18m45s, and it is stopped after 11m15s."
	if got := shorter(8); !strings.Contains(got, want) || shorter(1) != "" || shorter(0) != "" {
		t.Errorf("%q", got)
	}
	if got := shorter(2); !strings.Contains(got, "2h of work, building begins at 15m, debugging at 1h15m,") {
		t.Errorf("%q", got)
	}
	ts, err := (&launcher{root: ".."}).prompts(context.Background(), "HEAD", 8)
	if err != nil || ts[2].Max != 675*time.Second || !strings.HasSuffix(ts[3].Text, shorter(8)) {
		t.Errorf("%v %+v", err, ts)
	}
	if p := drafts.at(8); p.checks != 6*time.Minute || p.judge != 6*time.Minute || drafts.at(1) != drafts || drafts.at(0) != drafts {
		t.Errorf("%+v", p)
	}
}

func TestPod(t *testing.T) {
	r, err := round.Files("../round.json", "../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	n := round.Node{Name: "server", KubeNode: "server-1", Sandbox: "pod"}
	s := sandbox{host: host{n, &launcher{Round: r, owner: "abcdefgh"}}, id: "route-rust-opus-1", tag: "abc", limits: r.For(r.Programs[0], n)}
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
		c.Resources.Limits["cpu"] != "6" || c.Resources.Limits["memory"] != "6Gi" || c.Resources.Limits["ephemeral-storage"] != "64Gi" || c.Image != "localhost/ahbs-sandbox:abc" {
		t.Errorf("%+v", p)
	}
}

// Started again, the launcher neither forgets when a model was last at work nor ends a
// turn before the harness had time to ask again.
func TestSilenceSurvivesARestart(t *testing.T) {
	s := stage(t)
	limit := s.times.Silence
	for _, x := range []struct {
		what         string
		answer, runs time.Duration // ago
		want         bool
	}{
		{"never an answer, just begun", 0, time.Minute, false},
		{"never an answer", 0, limit + time.Second, true},
		{"a recent answer", time.Minute, 2 * limit, false},
		{"an old answer, just begun", 2 * limit, 10 * time.Second, false},
		{"an old answer", 2 * limit, reconnect + time.Second, true},
	} {
		s.gate.last = time.Time{}
		if x.answer > 0 {
			s.gate.last = time.Now().Add(-x.answer)
		}
		if got := s.silent(time.Now().Add(-x.runs)); got != x.want {
			t.Errorf("%s: %t", x.what, got)
		}
	}
}

// Every language starts with the same targets, and with what its build needs in Git.
func TestStarters(t *testing.T) {
	dirs, _ := filepath.Glob("../starter/*/Makefile")
	if len(dirs) != len(languages) {
		t.Fatalf("%d starters for %d languages", len(dirs), len(languages))
	}
	for l := range languages {
		b, err := os.ReadFile("../starter/" + l + "/Makefile")
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range []string{"build", "run", "test", "check", "fmt", "vendor", "clean"} {
			if !regexp.MustCompile(`(?m)^` + x + `:.*## \S`).Match(b) {
				t.Errorf("%s has no target %s with a line about it", l, x)
			}
		}
		for _, x := range []string{"build", "run"} {
			if i, err := os.Stat("../starter/" + l + "/" + x); err != nil || i.Mode()&0o111 == 0 {
				t.Errorf("%s/%s cannot be started: %v", l, x, err)
			}
		}
		if b, _ := os.ReadFile("../starter/" + l + "/run"); !strings.Contains(string(b), "/opt/ahbs/clock app --") {
			t.Errorf("%s is not measured", l)
		}
	}
}
