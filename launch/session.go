package main

import (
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
	"syscall"
	"time"

	"github.com/hotchi-dev/ahbs/internal/pipe"
	"github.com/hotchi-dev/ahbs/internal/round"
)

// The draft is copied after planning and implementation. RULES.md and
// clock/main.go have the same phases.
const (
	draftAt     = 2 * time.Hour
	feedbackFor = 30 * time.Minute
	poll        = 15 * time.Second
)

// record is run.json, everything the launcher knows about a session. A
// restarted launcher continues from it.
type record struct {
	ID, Node, Sandbox, Image, Commit        string
	Task, Language, Model, Provider, Effort string
	Repeat, Wave                            int
	Status                                  string // starting, running, saving, done, failed
	Thread                                  string `json:",omitempty"`
	Started                                 *time.Time
	Idle                                    *time.Time `json:",omitempty"` // the lead stopped working
	Ended                                   *time.Time `json:",omitempty"`
	Why                                     string     `json:",omitempty"`
	Feedback                                string     `json:",omitempty"` // left, or sent
	Resumed                                 int        // times the lead was told to go on after an error
	T3                                      string     `json:",omitempty"` // the thread's state
	Notes                                   []string   `json:",omitempty"`
	Seen                                    time.Time
}

type session struct {
	sandbox
	round.Slot
	record
	dir   string
	temp  bool // not part of the round
	quiet int  // looks in a row that found nothing running
	gate  *gate
}

func (l *launcher) dir(id string) string { return filepath.Join(l.results, "sessions", id) }

func (s *session) save() error {
	s.Seen = time.Now().UTC()
	b, _ := json.MarshalIndent(s.record, "", "  ")
	p := filepath.Join(s.dir, "run.json")
	return errors.Join(os.WriteFile(p+".part", append(b, '\n'), 0o600), os.Rename(p+".part", p))
}

func (s *session) say(f string, a ...any) {
	fmt.Printf("%s  %-26s %s\n", time.Now().Format("3:04:05 pm"), s.sandbox.id, fmt.Sprintf(f, a...))
}

// open takes hold of a session's folder. Only one launcher may look after it.
func (l *launcher) session(ctx context.Context, slot round.Slot, key string) (*session, error) {
	h := host{slot.On, l}
	tag, err := h.tag(ctx)
	if err != nil {
		return nil, err
	}
	s := &session{sandbox: sandbox{h, slot.ID, tag}, Slot: slot, dir: l.dir(slot.ID)}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.New("another launcher is running this session")
	}
	context.AfterFunc(ctx, func() { f.Close() })
	if b, err := os.ReadFile(filepath.Join(s.dir, "run.json")); err == nil {
		if err := json.Unmarshal(b, &s.record); err != nil {
			return nil, fmt.Errorf("run.json: %w", err)
		}
		s.tag = s.Image
	} else {
		commit, err := output(h.local(ctx, "git", "-C", l.root, "rev-parse", "HEAD"))
		if err != nil {
			return nil, err
		}
		s.record = record{ID: slot.ID, Node: slot.On.Name, Sandbox: slot.On.Sandbox, Image: tag, Commit: commit, Task: slot.Program.ID, Language: slot.Language,
			Model: slot.Model.ID, Provider: slot.Model.Provider, Effort: slot.Model.Effort, Repeat: slot.Repeat, Wave: slot.Wave}
	}
	s.gate, err = newGate(l.Launch.Models, key, l.Helpers[slot.Model.Short], l.Launch.DenyHosts, s.dir)
	return s, err
}

// connect keeps the sandbox linked to its gate until ctx ends.
func (s *session) connect(ctx context.Context) {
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
func (s *session) begin(ctx context.Context, text string, draft, end time.Duration) error {
	if _, err := output(s.agent(ctx, "/opt/ahbs/clock", "start", "-project", "/work/project")); err != nil {
		return err
	}
	st, err := s.ctl(ctx, fmt.Sprintf("start?draft=%s&end=%s", draft, end))
	if err != nil {
		return err
	}
	s.Started = st.Started
	c := s.t3(ctx, "thread", "start", "/work/project", "-", "--title", s.sandbox.id, "--provider", s.record.Provider, "--model", s.record.Model,
		"--option", s.Slot.Model.Option+"="+s.record.Effort, "--json")
	c.Stdin = strings.NewReader(text)
	out, err := output(c)
	if err != nil {
		return fmt.Errorf("start the thread: %w", err)
	}
	if s.Thread = find(out, "threadId"); s.Thread == "" {
		return fmt.Errorf("T3 Code gave no thread id: %s", tail(out, 300))
	}
	s.Status = "running"
	return s.save()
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

// thread reads the state and what the lead said in its last n messages.
func (s *session) thread(ctx context.Context, n int) (t thread, said string, err error) {
	ctx, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	out, err := output(s.t3(ctx, "thread", "show", s.Thread, "--messages", strconv.Itoa(n), "--json"))
	if err != nil {
		return t, "", err
	}
	var v struct {
		Thread   thread
		Messages []struct{ Role, Text string }
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return t, "", err
	}
	var all []string
	for _, m := range v.Messages {
		if m.Role == "assistant" {
			all = append(all, strings.TrimSpace(m.Text))
		}
	}
	return v.Thread, strings.Join(all, "\n"), nil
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

const feedbackPath = "/work/feedback.md"

// watch looks after a running session until it is over and says why it ended.
func (s *session) watch(ctx context.Context) (why string, err error) {
	lost := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(poll):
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
			return "time limit", nil
		}
		if _, err := os.Stat(filepath.Join(s.dir, "finish")); err == nil {
			return "ended by the organiser", nil
		}
		t, _, err := s.thread(ctx, 1)
		if err != nil {
			continue // T3 Code may be starting again; box has its own time limit
		}
		s.T3 = t.Status
		now := time.Now().UTC()
		if t.idle() {
			if s.quiet++; s.Idle == nil {
				s.Idle = &now
			}
		} else {
			s.quiet, s.Idle = 0, nil
		}
		if done, err := s.step(ctx, st, t); err != nil {
			s.say("%v", err)
		} else if done != "" {
			return done, nil
		}
		if err := s.save(); err != nil {
			return "", err
		}
	}
}

// step does what the state calls for: answer, resume, hand over feedback, end.
func (s *session) step(ctx context.Context, st boxState, t thread) (done string, err error) {
	if t.PendingRequestCount > 0 {
		s.say("asked a question")
		return "", s.tell(ctx, "Nobody can answer questions during the run. Decide yourself and go on.")
	}
	if now := time.Now(); now.After(*st.End) {
		return "", nil // box ends it
	}
	notes, err := os.ReadFile(filepath.Join(s.dir, "feedback.md"))
	if err == nil && s.Feedback == "" && slices.Contains(st.Copied, "draft") {
		// The clock tells a working lead about this file on its next turn.
		if err := s.write(ctx, bytes.NewReader(notes), "sh", "-c", "cat > "+feedbackPath+".part && chmod 644 "+feedbackPath+".part && mv "+feedbackPath+".part "+feedbackPath); err != nil {
			return "", err
		}
		s.Feedback = "left"
		s.say("feedback delivered")
	}
	if s.quiet < 2 {
		return "", nil
	}
	// A provider error ends the turn. Going on costs the session its time, as
	// the rules say, but not the run.
	if t.Status == "failed" || t.Status == "interrupted" {
		if wait := time.Minute * time.Duration(min(s.Resumed, 5)); s.Idle != nil && time.Since(*s.Idle) < wait {
			return "", nil // longer each time, up to five minutes
		}
		s.Resumed++
		s.say("stopped with an error, resuming (%d)", s.Resumed)
		return "", s.tell(ctx, "Your last turn ended with an error. Go on where you stopped.")
	}
	switch {
	case s.Feedback == "left":
		if told, err := output(s.agent(ctx, "/opt/ahbs/clock", "told")); err == nil && told == "yes" {
			return "finished", nil
		}
		s.Feedback = "sent"
		return "", s.tell(ctx, "The judges' feedback on your draft is below. You have until the time limit to act on it.\n\n"+string(notes))
	case s.Feedback == "sent":
		return "finished", nil
	case time.Now().After(st.Draft.Add(feedbackFor)):
		return "finished without feedback", nil
	}
	return "", nil
}

// logs are the harness's and T3 Code's own records, for the judges.
const logs = `cd /home/agent && find .claude/projects .codex/sessions .codex/archived_sessions .gemini .t3/userdata -type f \
 -not -path '*/secrets/*' -not -name '*token*' -not -name '*.exe' -size -200M -print0 2>/dev/null | tar --null --files-from=- --ignore-failed-read --warning=no-file-changed -cz`

// collect ends the session and saves it. The sandbox only goes once all of it
// is here.
func (s *session) collect(ctx context.Context) error {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Minute)
	defer stop()
	if _, err := s.ctl(ctx, "finish"); err != nil {
		return err
	}
	p := func(n string) string { return filepath.Join(s.dir, n) }
	errs := []error{
		s.fetch(ctx, p("entry.tar.gz"), "cat", "/var/ahbs/entry.tar.gz"),
		s.fetch(ctx, p("resources.jsonl"), "cat", "/var/ahbs/resources.jsonl"),
		s.fetch(ctx, p("box.json"), "cat", "/var/ahbs/state.json"),
		s.fetch(ctx, p("clock.tar.gz"), "tar", "-C", "/tmp", "-cz", "ahbs-clock"),
		s.fetch(ctx, p("logs.tar.gz"), "sh", "-c", logs),
	}
	// The logs are saved, so a count that fails here can be made later.
	if err := s.fetch(ctx, p("usage.json"), boxBin, "as", "/opt/ahbs/clock", "usage"); err != nil {
		s.Notes = append(s.Notes, err.Error())
	}
	if st, err := s.status(ctx); err == nil && slices.Contains(st.Copied, "draft") {
		errs = append(errs, s.fetch(ctx, p("draft.tar.gz"), "cat", "/var/ahbs/draft.tar.gz"))
	}
	return errors.Join(errs...)
}

// close saves the session, removes its sandbox and writes the last record.
func (s *session) close(ctx context.Context, why string) error {
	now := time.Now().UTC()
	s.Status, s.Why, s.Ended = "saving", why, &now
	if err := s.save(); err != nil {
		return err
	}
	if err := s.collect(ctx); err != nil {
		s.Status = "failed"
		s.save()
		return fmt.Errorf("the sandbox %s stays because saving it failed: %w", s.name(), err)
	}
	s.Status = "done"
	if s.l.keep {
		s.say("saved, sandbox kept")
		return s.save()
	}
	if err := s.remove(ctx); err != nil {
		return errors.Join(s.save(), fmt.Errorf("saved, but the sandbox %s could not be removed: %w", s.name(), err))
	}
	s.say("saved and removed (%s)", why)
	return s.save()
}
