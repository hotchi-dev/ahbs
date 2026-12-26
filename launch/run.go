package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/hotchi-dev/ahbs/internal/pipe"
	"github.com/hotchi-dev/ahbs/internal/round"
	"github.com/hotchi-dev/ahbs/internal/whole"
)

type execCmd = exec.Cmd

func (h host) local(ctx context.Context, argv ...string) *exec.Cmd {
	return exec.CommandContext(ctx, argv[0], argv[1:]...)
}

func slotName(s round.Slot) string { return s.ID }

func (l *launcher) chosen() (out []round.Slot, err error) {
	ids := strings.FieldsFunc(l.only, func(r rune) bool { return r == ',' })
	if l.wave == 0 && len(ids) == 0 {
		return nil, errors.New("say which sessions: -wave W or -only ID,ID")
	}
	for _, s := range l.Slots {
		i := slices.Index(ids, s.ID)
		if i >= 0 {
			ids = slices.Delete(ids, i, i+1)
		}
		if (i >= 0 || l.only == "" && s.Wave == l.wave) && (l.node == "" || s.On.Name == l.node) && (l.model == "" || s.Model.Short == l.model) {
			out = append(out, s)
		}
	}
	if len(ids) > 0 {
		return nil, fmt.Errorf("not in the plan: %s", strings.Join(ids, ", "))
	}
	if len(out) == 0 {
		return nil, errors.New("no session matches")
	}
	return out, nil
}

func (l *launcher) run(ctx context.Context) error {
	slots, err := l.chosen()
	if err != nil {
		return err
	}
	if out, err := output(exec.CommandContext(ctx, "git", "-C", l.root, "status", "--porcelain", "--", "RULES.md", "round.json", "care", "judge", "tasks", "skills")); err != nil || out != "" {
		return errors.Join(err, fmt.Errorf("commit these first, sessions get the committed version:\n%s", out))
	}
	if err := os.MkdirAll(l.results, 0o755); err != nil {
		return err
	}
	if err := roomFor(l.results); err != nil {
		return err
	}
	if time.Duration(l.Hours)*time.Hour != round.Budget {
		return fmt.Errorf("round.json has %d hours, internal/round/turns.go %s. Change both", l.Hours, round.Budget)
	}
	key, err := readKey(l.Launch.Models)
	if err != nil {
		return err
	}
	if !l.yes {
		for _, s := range slots {
			fmt.Printf("%-26s %-10s %s, %s\n", s.ID, s.On.Name, s.Model.ID, s.Model.Effort)
		}
		return fmt.Errorf("%d sessions with a budget of %s. Nothing was started: add -yes", len(slots), round.At(l.pace).Budget)
	}
	// A node may be asked for more than it can take at once, with -only.
	places := map[string]chan bool{}
	for _, s := range slots {
		if places[s.On.Name] == nil {
			places[s.On.Name] = make(chan bool, s.On.AtOnce)
		}
	}
	return each(slots, slotName, func(slot round.Slot) error {
		select {
		case places[slot.On.Name] <- true:
			defer func() { <-places[slot.On.Name] }()
		case <-ctx.Done():
			return ctx.Err()
		}
		s, err := l.session(ctx, slot, key, false)
		if err != nil {
			return err
		}
		defer s.lock.Close()
		if s.Status == "done" {
			s.say("is done already")
			return nil
		}
		if s.turns, err = l.prompts(ctx, s.Commit, s.Pace); err != nil {
			return err
		}
		live, unlink := context.WithCancel(ctx)
		defer unlink()
		switch s.Status {
		case "running":
			s.say("picked up again")
			s.connect(live)
		case "", "starting":
			for try := 1; ; try++ {
				if err = s.bring(live, s.turns[0].Text); err == nil || ctx.Err() != nil || try == 3 {
					break
				}
				s.say("did not start, trying again: %v", err)
				time.Sleep(10 * time.Second)
			}
			if err != nil {
				return err
			}
		}
		why := s.Why
		if s.Status != "saving" {
			why, err = s.watch(ctx)
			if ctx.Err() != nil {
				return errors.New("left running. Start launch again within three minutes, or its requests fail")
			}
			if err != nil {
				return err
			}
		}
		return s.close(ctx, why)
	})
}

// bring gets a session going, whatever an earlier attempt left. A sandbox is
// only thrown away when it is certain that its lead never got the prompt: the
// time of sending is written down before the prompt goes out.
func (s *session) bring(ctx context.Context, text string) error {
	if s.Sent != nil {
		there, err := s.exists(ctx)
		if err != nil {
			return err
		}
		if !there {
			return fmt.Errorf("%s is gone, although its lead may have had the prompt. If that is so, the run is lost: remove %s to repeat it, and report both", s.name(), s.dir)
		}
		st, err := s.status(ctx)
		if err != nil {
			return fmt.Errorf("%s does not answer, so it is unknown whether the session started: %w", s.name(), err)
		}
		s.connect(ctx)
		ids, err := s.threads(ctx)
		if err != nil {
			return fmt.Errorf("%s has started, but its threads cannot be read: %w", s.name(), err)
		}
		if len(ids) > 0 {
			s.Started, s.Turn = st.Started, 1
			s.say("had started already, picked up")
			return s.running(ids[len(ids)-1])
		}
		s.say("the prompt never arrived, starting over")
		s.Sent, s.Started = nil, nil
	}
	if err := s.fresh(ctx, text, s.times.Budget); err != nil {
		return err
	}
	s.say("started")
	return nil
}

// threads lists the threads of the project, newest first. Anything but a clear
// answer is an error: "none" means that a sandbox may be thrown away.
func (s *session) threads(ctx context.Context) (ids []string, err error) {
	out, err := output(s.t3(ctx, "thread", "list", "--project", "/work/project", "--json"))
	if err != nil {
		return nil, err
	}
	var v []struct{ ThreadID string }
	if err := json.Unmarshal([]byte(out), &v); err != nil || v == nil {
		return nil, fmt.Errorf("not a list of threads: %s", tail(out, 200))
	}
	for _, t := range v {
		if t.ThreadID == "" {
			return nil, fmt.Errorf("a thread without an id: %s", tail(out, 200))
		}
		ids = append(ids, t.ThreadID)
	}
	return ids, nil
}

// fresh starts a session from nothing. bring has made sure that what is left
// of an earlier attempt can go.
func (s *session) fresh(ctx context.Context, text string, budget time.Duration) error {
	if !s.hasImage(ctx, s.tag) {
		return fmt.Errorf("%s has no current image: run launch image", s.sandbox.Node.Name)
	}
	if err := s.remove(ctx); err != nil {
		return err
	}
	s.Status = "starting"
	if err := s.save(); err != nil {
		return err
	}
	files := newSeed()
	profile(files, s.Slot.Model, s.l.Helpers[s.Slot.Model.Short], s.l.hooks(ctx, s.Slot.Model.Provider, files))
	if s.temp {
		files.dir("work/", agentID)
		files.dir(project, agentID)
		files.file(project+"README.md", 0o644, []byte("A folder for a short test.\n"))
		files.file(project+"go.mod", 0o644, []byte("module birds\n\ngo 1.27\n"))
		files.file(project+"main.go", 0o644, []byte("package main\n\nfunc main() { println(plover(2)) }\n"))
		files.file(project+"bird.go", 0o644, []byte("package main\n\n// Birds of the shore.\n\nconst feet = 2\n\nfunc plover(n int) int { return n * feet }\n"))
	} else {
		s.l.projectSeed(ctx, files, s.Slot, s.Pace)
	}
	b, err := files.bytes()
	if err != nil {
		return err
	}
	if err := s.setup(ctx, b); err != nil {
		return err
	}
	s.connect(ctx)
	for range 60 {
		if st, err := s.status(ctx); err == nil && st.Linked {
			return s.begin(ctx, text, budget)
		}
		time.Sleep(500 * time.Millisecond)
	}
	return errors.New("the sandbox did not connect")
}

func (l *launcher) status(context.Context) error {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "SESSION\tNODE\tWAVE\tSTATE\tTURN\tWORKED\tT3 CODE\tFEEDBACK\tLAST SEEN")
	count := map[string]int{}
	for _, s := range l.Slots {
		var r record
		b, err := os.ReadFile(filepath.Join(l.dir(s.ID), "run.json"))
		if err != nil || json.Unmarshal(b, &r) != nil {
			count["not started"]++
			continue
		}
		count[r.Status]++
		seen := time.Since(r.Seen).Round(time.Second).String() + " ago"
		fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%d\t%s\t%s\t%s\t%s\n", s.ID, r.Node, r.Wave, r.Status, r.Turn, r.Worked, r.T3, r.Feedback, seen)
	}
	w.Flush()
	fmt.Println()
	for _, k := range []string{"not started", "starting", "running", "saving", "done"} {
		if count[k] > 0 {
			fmt.Printf("%d %s  ", count[k], k)
		}
	}
	fmt.Println()
	return nil
}

// existing finds a session that has a record.
func (l *launcher) existing(id string) (*session, error) {
	b, err := os.ReadFile(filepath.Join(l.dir(id), "run.json"))
	if id == "" || err != nil {
		return nil, fmt.Errorf("no session %q here", id)
	}
	s := &session{dir: l.dir(id)}
	if err := json.Unmarshal(b, &s.record); err != nil {
		return nil, err
	}
	for _, n := range l.Nodes {
		if n.Name == s.record.Node {
			s.sandbox = sandbox{host: host{n, l}, id: id, tag: s.Image}
			return s, nil
		}
	}
	return nil, fmt.Errorf("its node %s is not in the config", s.record.Node)
}

func (l *launcher) feedback(_ context.Context, id, file string) error {
	s, err := l.existing(id)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if s.Feedback != "" {
		return errors.New("this session has gone on already")
	}
	if err := whole.Write(s.path("feedback.md"), b, 0o600); err != nil {
		return err
	}
	fmt.Println("the running launcher sends it with the next turn")
	return nil
}

func (l *launcher) end(_ context.Context, id string) error {
	s, err := l.existing(id)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(s.dir, "finish"), nil, 0o600); err != nil {
		return err
	}
	fmt.Println("the running launcher ends and saves it")
	return nil
}

// open shows a session's T3 Code on this computer. The way in is made when the
// page is opened, so no link with a token is ever printed.
func (l *launcher) open(ctx context.Context, id string) error {
	s, err := l.existing(id)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	// Browsers share cookies between all ports of one host. A name of its own
	// keeps this page, which the contestant could have replaced, away from the
	// cookies of everything else that runs here.
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	at := s.name() + ".localhost:" + port
	base := "http://" + at
	const inside = "127.0.0.1:3793"
	tr := &http.Transport{MaxConnsPerHost: 32, DialContext: func(context.Context, string, string) (net.Conn, error) {
		c := s.exec(ctx, boxBin, "dial", "3793")
		in, e1 := c.StdinPipe()
		out, e2 := c.StdoutPipe()
		if err := errors.Join(e1, e2, c.Start()); err != nil {
			return nil, err
		}
		return pipe.New(out, in, func() { in.Close(); c.Process.Kill(); go c.Wait() }), nil
	}}
	proxy := &httputil.ReverseProxy{Transport: tr, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0), Rewrite: func(p *httputil.ProxyRequest) {
		p.Out.URL.Scheme, p.Out.URL.Host, p.Out.Host = "http", inside, inside
		if p.In.Header.Get("Origin") != "" {
			p.Out.Header.Set("Origin", "http://"+inside)
		}
	}}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != at {
			http.Error(w, "wrong address", http.StatusForbidden)
			return
		}
		if r.URL.Path != "/enter" {
			proxy.ServeHTTP(w, r)
			return
		}
		out, err := output(s.t3(r.Context(), "auth", "pairing", "create", "--base-url", base, "--ttl", "2m", "--label", "organiser", "--json",
			"--scope", "orchestration:read", "--scope", "filesystem:read", "--scope", "diagnostics:read"))
		i := strings.Index(out, base+"/pair")
		if err != nil || i < 0 {
			http.Error(w, "T3 Code gave no way in", http.StatusBadGateway)
			return
		}
		link, _, _ := strings.Cut(out[i:], `"`)
		http.Redirect(w, r, link, http.StatusSeeOther)
	})}
	context.AfterFunc(ctx, func() { srv.Close() })
	fmt.Printf("%s is at %s/enter until you press Ctrl+C. The page comes from the sandbox: look, but type nothing into it.\n", id, base)
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
