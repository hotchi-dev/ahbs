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
	Status                                  string     // starting, running, saving, done
	Thread                                  string     `json:",omitempty"`
	Sent                                    *time.Time `json:",omitempty"` // the prompt, by this computer's clock
	Started                                 *time.Time `json:",omitempty"` // the same by the clock in the sandbox
	Idle                                    *time.Time `json:",omitempty"` // the lead stopped working
	Ended                                   *time.Time `json:",omitempty"`
	Worked                                  string     `json:",omitempty"` // from the prompt to the last answer of a model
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
	dir      string
	lock     *os.File
	unlink   context.CancelFunc // of the connection that is up
	fetching atomic.Bool        // the draft
	length   time.Duration      // of the session, once it is over
	temp     bool               // not part of the round
	quiet    int                // looks in a row that found nothing running
	gate     *gate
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
	s = &session{sandbox: sandbox{h, slot.ID, tag}, Slot: slot, dir: l.dir(slot.ID)}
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
				err = errors.Join(err, os.Remove(s.path(e.Name())))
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
	}
	s.gate, err = newGate(l.Launch.Models, key, l.Helpers[slot.Model.Short], l.Launch.DenyHosts, s.dir)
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
func (s *session) begin(ctx context.Context, text string, draft, end time.Duration) error {
	if _, err := output(s.agent(ctx, "/opt/ahbs/clock", "start", "-project", "/work/project")); err != nil {
		return err
	}
	// From here on a restarted launcher must look for the thread before it
	// throws anything away. box knows that the session has started.
	st, err := s.ctl(ctx, fmt.Sprintf("start?draft=%s&end=%s", draft, end))
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	s.Started, s.Sent = st.Started, &now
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
	return s.running(find(out, "threadId"))
}

func (s *session) running(thread string) error {
	if thread == "" {
		return errors.New("T3 Code gave no thread id")
	}
	s.Thread, s.Status = thread, "running"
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

// feedbackPath is in a folder only root can change. /work is not.
const feedbackPath = "/opt/ahbs/feedback.md"

func (s *session) path(n string) string { return filepath.Join(s.dir, n) }

func (s *session) have(n string) bool {
	_, err := os.Stat(s.path(n))
	return err == nil
}

// watch looks after a running session until it is over and says why it ended.
func (s *session) watch(ctx context.Context) (why string, err error) {
	lost := time.Time{}
	ctx, stop := context.WithCancel(ctx)
	defer func() { // whoever saves the session fetches the draft again
		stop()
		for s.fetching.Load() {
			time.Sleep(100 * time.Millisecond)
		}
	}()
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
					s.say("the draft is ready for the judges: %s%s", s.path("draft.tar.gz"), late(st))
				}
			}()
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
		s.Worked = s.worked()
		if err := s.save(); err != nil {
			s.say("%v", err) // a full disk here must not end a session there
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
	notes, err := os.ReadFile(s.path("feedback.md"))
	if err == nil && s.Feedback == "" && !s.inTime(st) {
		s.Feedback = "too late"
		s.say("feedback came after its half hour and is not passed on")
	}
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
		if err := s.tell(ctx, "The judges' feedback on your draft is below. You have until the time limit to act on it.\n\n"+string(notes)); err != nil {
			return "", err // again at the next look
		}
		s.Feedback = "sent"
	case s.Feedback == "sent":
		return "finished", nil
	case time.Now().After(st.Draft.Add(feedbackFor)):
		return "finished without feedback", nil
	}
	return "", nil
}

// late says when a draft shows more than two hours of work.
func late(st boxState) string {
	if st.Draft == nil || st.DraftOf == nil || st.DraftOf.Sub(*st.Draft) < time.Minute {
		return ""
	}
	return fmt.Sprintf(" (copied %s late, because an earlier copy failed)", st.DraftOf.Sub(*st.Draft).Round(time.Second))
}

// inTime says whether the judges handed in their notes before the time for that
// was over. When they are delivered, which can be later, does not matter.
func (s *session) inTime(st boxState) bool {
	i, err := os.Stat(s.path("feedback.md"))
	if err != nil || s.Sent == nil {
		return err == nil
	}
	// The file has the time of this computer, so the deadline must too.
	return !i.ModTime().After(s.Sent.Add(st.Draft.Sub(*st.Started) + feedbackFor))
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
	if st.Started != nil && st.Ended != nil {
		s.length = st.Ended.Sub(*st.Started)
	}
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
	s.Notes = nil
	for _, e := range st.Errors {
		s.Notes = append(s.Notes, "box: "+e)
	}
	if st.Draft != nil && time.Now().After(*st.Draft) && !s.have("draft.tar.gz") {
		s.Notes = append(s.Notes, "there is no draft")
	}
	if l := late(st); l != "" {
		s.Notes = append(s.Notes, "the draft is late"+l)
	}
	if n := gaps(s.path("resources.jsonl"), st.Started, st.Ended); n != "" {
		s.Notes = append(s.Notes, n)
	}
	for n, argv := range map[string][]string{
		"usage.json":   {"/opt/ahbs/clock", "usage"},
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
		mine.Unread = append(mine.Unread, fmt.Sprintf("%d of %d answers came without a token count", unknown, len(cs)))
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
		if diff := max(x-y, y-x); diff*50 > x {
			s.Notes = append(s.Notes, fmt.Sprintf("the harness counted %d tokens, the launcher %d, so what helpers used is unknown", y, x))
		} else {
			mine.Sessions, mine.Helpers, mine.Total.Helper = theirs.Sessions, theirs.Helpers, theirs.Total.Helper
		}
	}
	b, _ := json.MarshalIndent(mine, "", "  ")
	return whole.Write(s.path("metered.json"), append(b, '\n'), 0o600)
}

// worked is the time from the prompt to the last answer of a model, by this
// computer's clock. A lead that was cut off while something was still running
// had worked until then.
func (s *session) worked() string {
	if s.Idle == nil && s.length > 0 {
		return s.length.Round(time.Second).String()
	}
	last := s.gate.lastAnswer()
	if s.Sent == nil || last.Before(*s.Sent) {
		return ""
	}
	return min(last.Sub(*s.Sent), time.Duration(s.l.Hours)*time.Hour).Round(time.Second).String()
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
	s.Status, s.Worked = "done", s.worked()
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
