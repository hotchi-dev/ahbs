package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hotchi-dev/ahbs/internal/pipe"
	"github.com/hotchi-dev/ahbs/internal/round"
	"github.com/hotchi-dev/ahbs/internal/whole"
	"github.com/hotchi-dev/ahbs/usage"
)

const poll = 15 * time.Second

// turn is one of the session's, with its prompt. {{feedback}} in it becomes what
// the judges said.
type turn struct {
	round.Turn
	Text string
}

// record is run.json, everything the launcher knows about a session. A
// restarted launcher continues from it.
type record struct {
	ID, Node, Sandbox, Image, Commit        string
	Task, Language, Model, Provider, Effort string
	Repeat, Wave                            int
	Pace                                    int        `json:",omitempty"` // every time is divided by it
	Status                                  string     // starting, running, saving, done
	Thread                                  string     `json:",omitempty"`
	Sent                                    *time.Time `json:",omitempty"` // the prompt, by this computer's clock
	Started                                 *time.Time `json:",omitempty"` // the same by the clock in the sandbox
	Idle                                    *time.Time `json:",omitempty"` // the lead stopped working
	Ended                                   *time.Time `json:",omitempty"`
	Worked                                  string     `json:",omitempty"` // of its budget, as the sandbox counts
	Why                                     string     `json:",omitempty"`
	Turn                                    int        // prompts that arrived
	Free                                    string     `json:",omitempty"` // between the turns, not part of the budget
	Halted                                  int        // turns that were ended by their limit
	Judging                                 *time.Time `json:",omitempty"` // the lead was done with what the judges look at
	Feedback                                string     `json:",omitempty"` // sent, or none
	Resumed                                 int        // times the lead was told to go on after an error
	T3                                      string     `json:",omitempty"` // the thread's state
	Notes                                   []string   `json:",omitempty"`
	Seen                                    time.Time
}

type session struct {
	sandbox
	round.Slot
	record
	dir      string
	lock     *os.File
	unlink   context.CancelFunc // of the connection that is up
	fetching atomic.Bool        // the draft
	temp     bool               // not part of the round
	quiet    int                // looks in a row that found nothing running
	gate     *gate
	turns    []turn
	times    round.Schedule
	judging  atomic.Bool // under way
	calls    int         // times the judges were called
	dismiss  context.CancelFunc
	beside   string // where opinions about an entry are kept until all are there
}

func (l *launcher) dir(id string) string { return filepath.Join(l.results, "sessions", id) }

func (s *session) save() error {
	s.Seen = time.Now().UTC()
	b, _ := json.MarshalIndent(s.record, "", "  ")
	return whole.Write(s.path("run.json"), append(b, '\n'), 0o600)
}

func (s *session) say(f string, a ...any) {
	fmt.Printf("%s  %-26s %s\n", time.Now().Format("3:04:05 pm"), s.sandbox.id, fmt.Sprintf(f, a...))
}

// session takes hold of a session's folder, which only one launcher may look
// after. With empty set, what an earlier test left in it goes.
func (l *launcher) session(ctx context.Context, slot round.Slot, key string, empty bool) (s *session, err error) {
	defer func() {
		if err != nil && s != nil && s.lock != nil {
			s.lock.Close()
			s = nil
		}
	}()
	h := host{slot.On, l}
	tag, err := h.tag(ctx)
	if err != nil {
		return nil, err
	}
	s = &session{sandbox: sandbox{host: h, id: slot.ID, tag: tag, limits: l.For(slot.Program, slot.On)}, Slot: slot, dir: l.dir(slot.ID)}
	if slot.Program.KVM {
		if _, s.lab, err = l.labPack(ctx); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another launcher is running this session")
	}
	s.lock = f // until the process ends, or the session is let go
	if empty {
		old, err := os.ReadDir(s.dir)
		for _, e := range old {
			if e.Name() != "lock" {
				rm := os.Remove
				if e.Name() == "judged" {
					rm = os.RemoveAll
				}
				err = errors.Join(err, rm(s.path(e.Name())))
			}
		}
		if err != nil {
			return s, err
		}
	}
	b, err := os.ReadFile(s.path("run.json"))
	if err == nil {
		if err := json.Unmarshal(b, &s.record); err != nil {
			return s, fmt.Errorf("run.json: %w", err)
		}
		s.tag = s.Image
	} else if !errors.Is(err, os.ErrNotExist) {
		return s, err // not a new session, just one that cannot be read
	} else {
		commit, err := output(h.local(ctx, "git", "-C", l.root, "rev-parse", "HEAD"))
		if err != nil {
			return s, err
		}
		s.record = record{ID: slot.ID, Node: slot.On.Name, Sandbox: slot.On.Sandbox, Image: tag, Commit: commit, Task: slot.Program.ID, Language: slot.Language,
			Model: slot.Model.ID, Provider: slot.Model.Provider, Effort: slot.Model.Effort, Repeat: slot.Repeat, Wave: slot.Wave}
		if l.pace > 1 {
			s.Pace = l.pace
		}
	}
	s.times = round.At(s.Pace)
	s.gate, err = newGate(l.Launch.Models, key, l.Helpers[slot.Model.Short], l.Launch.DenyHosts, s.dir)
	if err == nil && len(l.Launch.Judges.Models) > 0 {
		if err = os.MkdirAll(s.path("judged"), 0o700); err == nil {
			s.gate.judges, err = newGate(l.Launch.Models, key, l.Launch.Judges.Models, l.Launch.DenyHosts, s.path("judged"))
		}
	}
	return s, err
}

// connect keeps the sandbox linked to its gate until ctx ends, or until it is
// called again.
func (s *session) connect(ctx context.Context) {
	if s.unlink != nil {
		s.unlink()
	}
	ctx, s.unlink = context.WithCancel(ctx)
	go s.serve(ctx)
}

func (s *session) serve(ctx context.Context) {
	for ctx.Err() == nil {
		c := s.exec(ctx, boxBin, "pipe")
		in, e1 := c.StdinPipe()
		out, e2 := c.StdoutPipe()
		if err := errors.Join(e1, e2); err != nil {
			s.say("pipe: %v", err)
			return
		}
		if err := c.Start(); err == nil {
			pipe.Serve(ctx, pipe.New(out, in, func() { in.Close(); c.Process.Kill() }), s.gate)
			c.Wait()
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// start builds the sandbox up to a waiting T3 Code with the project in it.
func (s *session) setup(ctx context.Context, files []byte) error {
	if err := s.create(ctx); err != nil {
		return fmt.Errorf("create the sandbox: %w", err)
	}
	if err := s.ready(ctx); err != nil {
		return err
	}
	if err := s.write(ctx, bytes.NewReader(files), "tar", "-x", "-C", "/", "-f", "-"); err != nil {
		return fmt.Errorf("copy the project: %w", err)
	}
	if _, err := output(s.agent(ctx, "sh", "-c", commit)); err != nil {
		return fmt.Errorf("prepare the project: %w", err)
	}
	_, err := s.ctl(ctx, "t3") // returns when it is up
	if err == nil {
		_, err = output(s.t3(ctx, "project", "add", "/work/project", "--title", s.sandbox.id))
	}
	if err != nil {
		log, _ := output(s.exec(ctx, "sh", "-c", "grep -v oken /var/ahbs/t3.log | tail -c 900"))
		return fmt.Errorf("T3 Code does not start: %w\n%s", err, log)
	}
	return nil
}

// begin sends the prompt. The clock starts first, so nothing is unmeasured.
func (s *session) begin(ctx context.Context, text string, budget time.Duration) error {
	if _, err := output(s.agent(ctx, "/opt/ahbs/clock", "start", "-project", "/work/project")); err != nil {
		return err
	}
	// From here on a restarted launcher must look for the thread before it
	// throws anything away. box knows that the session has started.
	st, err := s.ctl(ctx, fmt.Sprintf("start?budget=%s&pace=%d", budget, s.Pace))
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	s.Started, s.Sent, s.Turn = st.Started, &now, 1
	if err := s.save(); err != nil {
		return err
	}
	c := s.t3(ctx, "thread", "start", "/work/project", "-", "--title", s.sandbox.id, "--provider", s.record.Provider, "--model", s.record.Model,
		"--option", s.Slot.Model.Option+"="+s.record.Effort, "--json")
	c.Stdin = strings.NewReader(text)
	out, err := output(c)
	if err != nil {
		return fmt.Errorf("start the thread: %w", err)
	}
	// T3 Code ignores a settings file it does not understand and would then ask
	// for every command.
	if mode, err := s.mode(ctx, find(out, "threadId")); err != nil || mode != "full-access" {
		return errors.Join(err, fmt.Errorf("the session's settings do not apply, its mode is %q", mode))
	}
	return s.running(find(out, "threadId"))
}

func (s *session) mode(ctx context.Context, thread string) (string, error) {
	out, err := output(s.t3(ctx, "thread", "show", thread, "--messages", "1", "--json"))
	return find(out, "runtimeMode"), err
}

// confirm tells the sandbox that the prompt of a turn arrived. Until then the
// lead's time runs on trial. If this fails, the next look says it again.
func (s *session) confirm(n int) error {
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()
	_, err := s.ctl(ctx, "go?n="+strconv.Itoa(n))
	return err
}

func (s *session) running(thread string) error {
	if thread == "" {
		return errors.New("T3 Code gave no thread id")
	}
	s.Thread, s.Status = thread, "running"
	if err := s.save(); err != nil {
		return err
	}
	return s.confirm(1)
}

// find returns the first string field with this name anywhere in some JSON.
func find(text, name string) string {
	var v any
	if json.Unmarshal([]byte(text), &v) != nil {
		return ""
	}
	var walk func(any) string
	walk = func(v any) string {
		switch v := v.(type) {
		case map[string]any:
			if s, ok := v[name].(string); ok {
				return s
			}
			for _, x := range v {
				if s := walk(x); s != "" {
					return s
				}
			}
		case []any:
			for _, x := range v {
				if s := walk(x); s != "" {
					return s
				}
			}
		}
		return ""
	}
	return walk(v)
}

func (s sandbox) t3(ctx context.Context, args ...string) *execCmd {
	return s.agent(ctx, append(append([]string{"t3"}, args...), "--base-dir", "/home/agent/.t3")...)
}

// thread is the part of T3 Code's answer that matters here.
type thread struct {
	Status                 string
	ActiveRunID            *string
	PendingRequestCount    int
	BlockedOnThreadWait    bool
	PendingBackgroundTasks []struct{ Kind string }
}

func (t thread) idle() bool {
	return t.ActiveRunID == nil && !t.BlockedOnThreadWait && len(t.PendingBackgroundTasks) == 0 && t.PendingRequestCount == 0 &&
		slices.Contains([]string{"idle", "completed", "failed", "interrupted", "cancelled"}, t.Status)
}

// waits says that the lead has stopped and only wants to hear from a command it
// left in the background.
func (t thread) waits() bool {
	n := len(t.PendingBackgroundTasks)
	t.PendingBackgroundTasks = nil
	return n > 0 && t.idle()
}

// reconnect is what a harness may take to try again after the launcher was away.
const reconnect = 3 * time.Minute

// silent says that no model has been at work for too long. The log of
// requests says when one was, also before this launcher began.
func (s *session) silent(began time.Time) bool {
	last := s.gate.lastAnswer()
	if last.IsZero() {
		last = began
	} else if time.Since(began) < reconnect {
		return false
	}
	return s.gate.asked() == 0 && time.Since(last) > s.times.Silence
}

// thread reads the state and what the lead said in its last n messages.
func (s *session) thread(ctx context.Context, n int) (t thread, said string, err error) {
	t, all, err := s.messages(ctx, n, "assistant")
	return t, strings.Join(all, "\n"), err
}

func (s *session) messages(ctx context.Context, n int, role string) (t thread, said []string, err error) {
	ctx, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	out, err := output(s.t3(ctx, "thread", "show", s.Thread, "--messages", strconv.Itoa(n), "--json"))
	if err != nil {
		return t, nil, err
	}
	var v struct {
		Thread   thread
		Messages []struct{ Role, Text string }
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return t, nil, err
	}
	for _, m := range v.Messages {
		if m.Role == role {
			said = append(said, strings.TrimSpace(m.Text))
		}
	}
	return v.Thread, said, nil
}

// tell sends the lead a message. It is at work again from then on, even if it
// is done before the next look.
func (s *session) tell(ctx context.Context, text string) error {
	c := s.t3(ctx, "thread", "send", s.Thread, "-")
	c.Stdin = strings.NewReader(text)
	_, err := output(c)
	if err == nil {
		s.quiet, s.Idle = 0, nil
	}
	return err
}

func (s *session) path(n string) string { return filepath.Join(s.dir, n) }

func (s *session) have(n string) bool {
	_, err := os.Stat(s.path(n))
	return err == nil
}

// pace waits until the next look. Looking costs the sandbox a little work, so it
// is rare, unless the lead may just have stopped: no model has been asked
// anything for a few seconds. What it takes to notice that is the lead's time.
func (s *session) pace(ctx context.Context) error {
	for began := time.Now(); ; {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		last := s.gate.lastAnswer()
		if time.Since(began) >= poll || time.Since(began) >= 5*time.Second && s.gate.asked() == 0 && last.After(began.Add(-poll)) && time.Since(last) > 3*time.Second {
			return nil
		}
	}
}

// clocked notes what the sandbox says about the lead's time.
func (s *session) clocked(st boxState) {
	s.Worked = st.Used.Round(time.Second).String()
	if s.Free = ""; st.Free > 0 {
		s.Free = st.Free.Round(time.Second).String()
	}
}

// restart is how long T3 Code may be silent before it is started again.
const restart = 5 * time.Minute

// watch looks after a running session until it is over and says why it ended.
func (s *session) watch(ctx context.Context) (why string, err error) {
	var lost, deaf time.Time
	began := time.Now()
	stuck, again := 0, 0
	ctx, stop := context.WithCancel(ctx)
	defer func() { // whoever saves the session fetches the draft again
		stop()
		for s.fetching.Load() {
			time.Sleep(100 * time.Millisecond)
		}
	}()
	for {
		if err := s.pace(ctx); err != nil {
			return "", err
		}
		st, err := s.status(ctx)
		if err != nil {
			if lost.IsZero() {
				lost = time.Now()
				s.say("does not answer: %v", err)
			}
			if time.Since(lost) > time.Duration(s.l.Hours)*time.Hour {
				return "", fmt.Errorf("lost for %d hours: %w", s.l.Hours, err)
			}
			continue
		}
		lost = time.Time{}
		if st.Stopped {
			return "budget used up", nil
		}
		if s.have("finish") {
			return "ended by the organiser", nil
		}
		if slices.Contains(st.Copied, "draft") && !s.have("draft.tar.gz") && s.fetching.CompareAndSwap(false, true) {
			go func() { // on the side: a large one takes minutes, and the session goes on
				defer s.fetching.Store(false)
				ctx, stop := context.WithTimeout(ctx, 15*time.Minute)
				defer stop()
				if err := s.fetch(ctx, s.path("draft.tar.gz"), "cat", "/var/ahbs/draft.tar.gz"); err != nil {
					s.say("%v", err)
				} else {
					s.say("the draft is ready for the judges, who have %s: %s", s.times.Judging, s.path("draft.tar.gz"))
				}
			}()
		}
		t, _, err := s.thread(ctx, 1)
		if err != nil { // T3 Code may be starting again
			if deaf.IsZero() {
				deaf = time.Now()
			}
			switch gone := time.Since(deaf); {
			case gone > 4*restart:
				return "T3 Code stopped answering", nil
			case gone > restart*time.Duration(again+1):
				again++
				s.say("T3 Code does not answer and is started again: %v", err)
				s.ctl(ctx, "t3?again=1")
			}
			continue
		}
		deaf, again = time.Time{}, 0
		// Nothing of a halted turn is left, whatever T3 Code still waits for.
		// Started again, it sees that itself.
		if !st.Halted || t.idle() {
			stuck = 0
		} else if stuck++; stuck%10 == 0 {
			if stuck > 40 {
				return "T3 Code did not let go of a turn that was over", nil
			}
			s.say("T3 Code still waits for a turn that is over and is started again")
			s.ctl(ctx, "t3?again=1")
		}
		s.T3 = t.Status
		now := time.Now().UTC()
		if t.waits() {
			s.T3 = "waits for a command"
			if s.silent(began) { // it may hang forever, and the budget with it
				t.PendingBackgroundTasks = nil
			}
		}
		if t.idle() {
			if s.quiet++; s.Idle == nil {
				s.Idle = &now
			}
		} else {
			s.quiet, s.Idle = 0, nil
		}
		before := s.Turn
		if done, err := s.step(ctx, st, t); err != nil {
			s.say("%v", err)
		} else if done != "" {
			return done, nil
		}
		if s.Turn > before {
			s.T3 = "running"
		} else if st.Work == nil && s.Turn < len(s.turns) {
			s.T3 = "waits for turn " + strconv.Itoa(s.Turn+1)
			if s.turns[s.Turn].Judged {
				s.T3 = "waits for the judges"
			}
		}
		s.clocked(st)
		if err := s.save(); err != nil {
			s.say("%v", err) // a full disk here must not end a session there
		}
	}
}

// step does what the state calls for: answer, stop the lead's time, resume, send
// the next turn, end. The sandbox knows how far the session is. The launcher may
// have been away, or ended in the middle of any of this.
func (s *session) step(ctx context.Context, st boxState, t thread) (done string, err error) {
	working := st.Work != nil
	if st.Turn > s.Turn && !st.Held { // the launcher ended before it wrote this down
		if s.turns[st.Turn-1].Judged && s.Feedback == "" {
			s.Feedback = map[bool]string{true: "sent", false: "none"}[s.have("feedback.md")]
		}
		s.Turn = st.Turn
	}
	if t.PendingRequestCount > 0 && working {
		s.say("asked a question")
		return "", s.tell(ctx, "Nobody can answer questions during the run. Decide yourself and go on.")
	}
	if !t.idle() {
		// It was not done after all, or a message arrived that T3 Code had
		// reported as refused.
		if st.Halted || working && !st.Held {
			return "", nil
		}
		if st.Held { // is it this turn's prompt that keeps it busy?
			if there, err := s.arrived(ctx, st.Turn); err != nil || !there {
				return "", err
			}
		}
		if _, err = s.turn(ctx, st.Turn); err == nil {
			err = s.confirm(st.Turn)
		}
		return "", err
	}
	if st.Turn > s.Turn { // the launcher ended, or T3 Code refused, between the two
		return "", s.next(ctx, st)
	}
	if working && st.Held { // or what it has worked would not count
		return "", s.confirm(st.Turn)
	}
	if working {
		// A provider error ends the turn. Going on costs the session its time,
		// as the rules say, but not the run.
		if t.Status == "failed" || t.Status == "interrupted" {
			if wait := time.Minute * time.Duration(min(s.Resumed, 5)); s.quiet < 2 || s.Idle != nil && time.Since(*s.Idle) < wait {
				return "", nil // longer each time, up to five minutes
			}
			s.Resumed++
			s.say("stopped with an error, resuming (%d)", s.Resumed)
			return "", s.tell(ctx, "Your last turn ended with an error. Go on where you stopped.")
		}
		_, err := s.ctl(ctx, "pause")
		return "", err
	}
	if s.quiet < 2 {
		return "", nil
	}
	if st.Broken {
		s.say("the sandbox was down, resuming")
		if _, err := s.turn(ctx, st.Turn); err != nil {
			return "", err
		}
		return "", s.tell(ctx, "The computer went down for a while. That time is not counted. Go on where you stopped.")
	}
	if s.Turn >= len(s.turns) {
		if st.Halted {
			s.Halted++
		}
		return "finished", nil
	}
	if s.Sent == nil || time.Since(*s.Sent) < s.turns[s.Turn].At {
		return "", nil
	}
	return "", s.next(ctx, st)
}

// turn lets the lead's time run in this turn. Asking again changes nothing.
func (s *session) turn(ctx context.Context, n int) (boxState, error) {
	return s.ctl(ctx, fmt.Sprintf("turn?n=%d&max=%s&grace=%s", n, s.turns[n-1].Max, s.times.Grace))
}

// arrived looks whether the thread has a turn's prompt.
func (s *session) arrived(ctx context.Context, n int) (bool, error) {
	first, _, _ := strings.Cut(strings.TrimSpace(s.turns[n-1].Text), "\n")
	_, got, err := s.messages(ctx, 1000, "user")
	return slices.ContainsFunc(got, func(m string) bool { return strings.HasPrefix(m, first) }), err
}

// next sends the turn after the last one that arrived. It can be asked again
// after every way to fail: the prompt is not sent when the thread has it.
func (s *session) next(ctx context.Context, st boxState) error {
	next := s.turns[s.Turn]
	text, heard := next.Text, s.Feedback
	if next.Judged {
		notes, h, err := s.judged(ctx, st)
		if err != nil || h == "" {
			return err
		}
		text, heard = strings.ReplaceAll(text, "{{feedback}}", notes), h
	}
	if st.Judging || s.judging.Load() { // time is up, or the organiser was faster
		if s.dismiss != nil {
			s.dismiss()
		}
		_, err := s.ctl(ctx, "judge?from=")
		return err // at the next look they are gone
	}
	there := false
	if st.Turn > s.Turn { // tried before, and nobody knows how that ended
		var err error
		if there, err = s.arrived(ctx, s.Turn+1); err != nil {
			return err
		}
	}
	if _, err := s.turn(ctx, s.Turn+1); err != nil {
		return err
	}
	if !there {
		if err := s.tell(ctx, text); err != nil {
			_, e := s.ctl(ctx, "pause") // the lead does not know that its time runs
			return errors.Join(err, e)
		}
	}
	if err := s.confirm(s.Turn + 1); err != nil {
		return err // the next look finds the prompt and says it again
	}
	if st.Halted {
		s.Halted++
	}
	s.Turn, s.Feedback = s.Turn+1, heard
	s.say("turn %d of %d: %s", s.Turn, len(s.turns), next.Name)
	return nil
}

// copying is how long a draft may take to get to the judges.
const copying = 30 * time.Minute

// judged has the draft copied and waits for what the judges say about it. heard
// is empty as long as there is reason to wait.
func (s *session) judged(ctx context.Context, st boxState) (text, heard string, err error) {
	if s.Feedback != "" {
		b, err := os.ReadFile(s.path("feedback.md"))
		if s.Feedback == "none" || err != nil {
			return "The judges sent no feedback. Compare your work with the task yourself.", "none", nil
		}
		return said(b), "sent", nil
	}
	now := time.Now().UTC()
	if s.Judging == nil {
		s.Judging = &now
	}
	if !s.have("draft.tar.gz") {
		switch {
		case st.NoDraft || time.Since(*s.Judging) > copying:
			s.say("there is no draft, so nobody can judge it")
			return "The judges could not get your draft. It may be too large. Compare your work with the task yourself.", "none", nil
		case !slices.Contains(st.Copied, "draft"):
			_, err = s.ctl(ctx, "draft")
		}
		return "", "", err
	}
	draft, err := os.Stat(s.path("draft.tar.gz"))
	if err != nil {
		return "", "", err
	}
	limit := draft.ModTime().Add(s.times.Judging)
	i, err := os.Stat(s.path("feedback.md"))
	switch {
	case err == nil && !i.ModTime().After(limit):
		b, err := os.ReadFile(s.path("feedback.md"))
		if err != nil {
			return "", "", err
		}
		return said(b), "sent", nil
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return "", "", err
	case now.Before(limit):
		s.ask(ctx)
		return "", "", nil
	}
	s.say("no feedback came within %s", s.times.Judging)
	return "The judges sent no feedback in time. Compare your work with the task yourself.", "none", nil
}

func said(notes []byte) string {
	return "The judges' feedback on your draft:\n\n" + strings.TrimSpace(string(notes))
}

// logs packs the harness's and T3 Code's own records, for the judges.
const logs = `cd /home/agent || exit 1
set --
for d in .claude/projects .codex/sessions .codex/archived_sessions .gemini .t3/userdata; do [ -e "$d" ] && set -- "$@" "$d"; done
exec tar --exclude='*/secrets' --exclude='*token*' --warning=no-file-changed -cz "$@"`

// collect ends the session and saves it. Without the entry, the trace and what
// box noted there is no result, so their absence is an error. The rest comes
// from folders the agent could have damaged. When it is missing, the session
// counts as saved, but short is set and its sandbox must stay.
func (s *session) collect(ctx context.Context) (short bool, err error) {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Minute)
	defer stop()
	st, err := s.ctl(ctx, "finish")
	if err != nil {
		return false, err
	}
	if !slices.Contains(st.Copied, "entry") {
		return false, fmt.Errorf("the entry could not be copied: %s", strings.Join(st.Errors, "; "))
	}
	s.clocked(st)
	if err := whole.Write(s.path("state.json"), []byte(st.raw), 0o600); err != nil {
		return false, err
	}
	must := []string{"entry.tar.gz", "resources.jsonl"}
	if slices.Contains(st.Copied, "draft") && !s.have("draft.tar.gz") {
		must = append(must, "draft.tar.gz")
	}
	for _, n := range must {
		if err := s.fetch(ctx, s.path(n), "cat", "/var/ahbs/"+n); err != nil {
			return false, err
		}
	}
	if err := s.fetch(ctx, s.path("calls.jsonl"), "sh", "-c", "cat /var/ahbs/calls.jsonl 2>/dev/null || true"); err != nil {
		return false, err
	}
	s.Notes = nil
	for _, e := range st.Errors {
		s.Notes = append(s.Notes, "box: "+e)
	}
	if !s.have("draft.tar.gz") {
		s.Notes = append(s.Notes, "there is no draft")
	}
	if s.Provider == "antigravity" { // the others have theirs where only root can write
		files := newSeed()
		want := s.l.hooks(ctx, s.Provider, files)
		if got, err := output(s.exec(ctx, "cat", "/"+hookFolder(s.Provider)+"hooks.json")); files.err == nil && (err != nil || strings.TrimSpace(got) != strings.TrimSpace(string(want))) {
			s.Notes = append(s.Notes, "LOOK AT IT: the clock's hook file was changed, so tools may have gone around the rules")
		}
	}
	if n := gaps(s.path("resources.jsonl"), st.Started, st.Ended); n != "" {
		s.Notes = append(s.Notes, n)
	}
	for n, argv := range map[string][]string{
		"usage.json":   {"/opt/ahbs/clock", "usage"},
		"code.json":    {"/opt/ahbs/clock", "code"},
		"clock.tar.gz": {"tar", "-C", "/tmp", "-cz", "ahbs-clock"},
		"logs.tar.gz":  {"sh", "-c", logs},
	} {
		var err error
		for range 3 {
			if err = s.fetch(ctx, s.path(n), append([]string{boxBin, "as"}, argv...)...); err == nil {
				break
			}
		}
		if err != nil {
			if _, e := s.status(ctx); e != nil {
				return false, errors.Join(err, e) // the connection, not the file
			}
			short = true
			s.Notes = append(s.Notes, err.Error())
		}
	}
	return short, s.count()
}

// gaps says when the trace has fewer samples than the session had seconds.
func gaps(path string, from, to *time.Time) string {
	f, err := os.Open(path)
	if err != nil {
		return err.Error()
	}
	defer f.Close()
	if from == nil || to == nil {
		return "the trace cannot be compared with the session's times"
	}
	n := 0
	for in := bufio.NewScanner(f); in.Scan(); {
		var v struct{ At time.Time }
		if json.Unmarshal(in.Bytes(), &v) == nil && !v.At.Before(*from) && !v.At.After(*to) {
			n++
		}
	}
	if want := to.Sub(*from).Seconds(); float64(n) < want*0.95-3 {
		return fmt.Sprintf("the trace has %d samples for a session of %.0f seconds", n, want)
	}
	return ""
}

// count writes metered.json, the tokens and cost the launcher saw itself. It
// has the shape of usage.json, the harness's own count. Only the harness knows
// what helpers used, so that part comes from there, if the totals agree.
func (s *session) count() error {
	if err := errors.Join(s.gate.log("models", nil), s.gate.log("web", nil)); err != nil {
		return err
	}
	return s.recount()
}

// recount does it again from what was saved.
func (s *session) recount() error {
	cs, err := calls(s.path("models.jsonl"))
	if err != nil {
		return err
	}
	type file struct {
		usage.Report
		Total usage.Total
		Rates string
	}
	r := metered(cs)
	mine := file{r, r.Total(), usage.Pinned.Source + ", " + usage.Pinned.Fetched}
	unknown, cut := 0, 0
	for _, c := range cs {
		if c.answer() && c.Cut {
			cut++
		} else if c.answer() && c.Tokens == nil {
			unknown++
		}
	}
	if unknown > 0 {
		// The PDF tool refuses a count with something unread: it is too low.
		mine.Unread = []string{fmt.Sprintf("%d of %d answers came without a token count", unknown, len(cs))}
		s.Notes = append(s.Notes, mine.Unread...)
	}
	if cut > 0 {
		s.Notes = append(s.Notes, fmt.Sprintf("%d of %d answers were broken off, so their last tokens are not counted", cut, len(cs)))
	}
	var theirs file
	if b, err := os.ReadFile(s.path("usage.json")); err != nil || json.Unmarshal(b, &theirs) != nil {
		s.Notes = append(s.Notes, "what helpers used is unknown")
	} else {
		x, y := mine.Total.Input()+mine.Total.Output, theirs.Total.Input()+theirs.Total.Output
		// A turn that was broken off leaves the two a few percent apart. If it is more,
		// the harness's log is not to be trusted.
		if diff := max(x-y, y-x); diff*5 > x {
			s.Notes = append(s.Notes, fmt.Sprintf("the harness counted %d tokens, the launcher %d, so what helpers used is unknown", y, x))
		} else {
			mine.Sessions, mine.Helpers, mine.Total.Helper = theirs.Sessions, theirs.Helpers, theirs.Total.Helper
			if diff*50 <= x {
				mine.Unread = nil // an answer that failed has no count, and the harness missed nothing either
			} else {
				s.Notes = append(s.Notes, fmt.Sprintf("the harness counted %d tokens, the launcher %d, so the share of helpers is an estimate", y, x))
				mine.Total.Helper = theirs.Total.Helper.Scaled(float64(x) / float64(y))
			}
		}
	}
	b, _ := json.MarshalIndent(mine, "", "  ")
	return whole.Write(s.path("metered.json"), append(b, '\n'), 0o600)
}

// close saves the session, removes its sandbox and writes the last record. If
// saving fails, the sandbox stays and the next launcher tries again.
func (s *session) close(ctx context.Context, why string) error {
	if s.Ended == nil {
		now := time.Now().UTC()
		s.Status, s.Why, s.Ended = "saving", why, &now
	}
	if err := s.save(); err != nil {
		return err
	}
	var short bool
	var err error
	for try := range 5 {
		if short, err = s.collect(ctx); err == nil || ctx.Err() != nil {
			break
		}
		s.say("saving failed: %v", err)
		if try < 4 && !s.temp {
			select {
			case <-ctx.Done():
			case <-time.After(time.Minute):
			}
		}
	}
	if err != nil {
		s.save()
		return fmt.Errorf("%s stays because it could not be saved. Run the same command to try again: %w", s.name(), err)
	}
	s.Status = "done"
	for _, n := range s.Notes {
		s.say("note: %s", n)
	}
	if err := s.save(); err != nil {
		return err
	}
	switch {
	case s.l.keep:
		s.say("saved, sandbox kept")
		return nil
	case short:
		s.say("saved, but not all of it. %s is stopped and kept, so you can look", s.name())
		return s.halt(ctx)
	}
	if err := s.remove(ctx); err != nil {
		return fmt.Errorf("saved, but %s could not be removed: %w", s.name(), err)
	}
	s.say("saved and removed (%s)", why)
	return nil
}
