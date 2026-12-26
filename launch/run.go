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
	for _, s := range slots {
		if s.Program.KVM { // its four machines come from a command that does not exist yet
			if _, err := os.Stat(filepath.Join(l.root, "lab")); err != nil {
				return fmt.Errorf("%s needs lab, the command that runs its machines, which is not built yet", s.ID)
			}
		}
	}
	if out, err := output(exec.CommandContext(ctx, "git", "-C", l.root, "status", "--porcelain", "--", "RULES.md", "round.json", "tasks", "skills")); err != nil || out != "" {
		return errors.Join(err, fmt.Errorf("commit these first, sessions get the committed version:\n%s", out))
	}
	key, err := readKey(l.Launch.Models)
	if err != nil {
		return err
	}
	if !l.yes {
		for _, s := range slots {
			fmt.Printf("%-26s %-10s %s, %s\n", s.ID, s.On.Name, s.Model.ID, s.Model.Effort)
		}
		return fmt.Errorf("%d sessions of up to %d hours. Nothing was started: add -yes", len(slots), l.Hours)
	}
	return each(slots, slotName, func(slot round.Slot) error {
		s, err := l.session(ctx, slot, key)
		if err != nil {
			return err
		}
		switch s.Status {
		case "done":
			s.say("is done already")
			return nil
		case "failed":
			return fmt.Errorf("failed before (%s): look at %s, then remove that folder to run it again", s.Why, s.dir)
		}
		live, unlink := context.WithCancel(ctx)
		defer unlink()
		if s.Status == "" || s.Status == "starting" {
			if err := s.fresh(live, prompt, draftAt, time.Duration(l.Hours)*time.Hour); err != nil {
				return err
			}
			s.say("started")
		} else {
			s.say("picked up again")
			go s.connect(live)
		}
		if s.Status == "saving" {
			return s.close(ctx, s.Why)
		}
		why, err := s.watch(ctx)
		if ctx.Err() != nil {
			return errors.New("left running. Start launch again within three minutes, or its requests fail")
		}
		if err != nil {
			return err
		}
		return s.close(ctx, why)
	})
}

// fresh starts a session from nothing. What is left of an attempt that never
// got as far as the prompt is removed first.
func (s *session) fresh(ctx context.Context, text string, draft, end time.Duration) error {
	if !s.hasImage(ctx, s.tag) {
		return fmt.Errorf("%s has no current image: run launch image", s.sandbox.Node.Name)
	}
	if s.Status == "starting" {
		if err := s.remove(ctx); err != nil {
			return err
		}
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
	} else {
		s.l.projectSeed(ctx, files, s.Slot)
	}
	b, err := files.bytes()
	if err != nil {
		return err
	}
	if err := s.setup(ctx, b); err != nil {
		return err
	}
	go s.connect(ctx)
	for range 60 {
		if st, err := s.status(ctx); err == nil && st.Linked {
			return s.begin(ctx, text, draft, end)
		}
		time.Sleep(500 * time.Millisecond)
	}
	return errors.New("the sandbox did not connect")
}

func (l *launcher) status(context.Context) error {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "SESSION\tNODE\tWAVE\tSTATE\tUSED\tT3 CODE\tFEEDBACK\tLAST SEEN")
	count := map[string]int{}
	for _, s := range l.Slots {
		var r record
		b, err := os.ReadFile(filepath.Join(l.dir(s.ID), "run.json"))
		if err != nil || json.Unmarshal(b, &r) != nil {
			count["not started"]++
			continue
		}
		count[r.Status]++
		used, seen := "", time.Since(r.Seen).Round(time.Second).String()+" ago"
		if r.Started != nil {
			end := time.Now()
			if r.Idle != nil {
				end = *r.Idle
			} else if r.Ended != nil {
				end = *r.Ended
			}
			used = end.Sub(*r.Started).Round(time.Minute).String()
		}
		fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\n", s.ID, r.Node, r.Wave, r.Status, used, r.T3, r.Feedback, seen)
	}
	w.Flush()
	fmt.Println()
	for _, k := range []string{"not started", "starting", "running", "saving", "done", "failed"} {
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
			s.sandbox = sandbox{host{n, l}, id, s.Image}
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
		return errors.New("this session already has its feedback")
	}
	p := filepath.Join(s.dir, "feedback.md")
	if err := errors.Join(os.WriteFile(p+".part", b, 0o600), os.Rename(p+".part", p)); err != nil {
		return err
	}
	fmt.Println("the running launcher delivers it once the draft is copied")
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
	base := "http://" + ln.Addr().String()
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
		if r.Host != ln.Addr().String() {
			http.Error(w, "wrong address", http.StatusForbidden)
			return
		}
		if r.URL.Path != "/enter" {
			proxy.ServeHTTP(w, r)
			return
		}
		out, err := output(s.t3(r.Context(), "auth", "pairing", "create", "--base-url", base, "--ttl", "2m", "--label", "organiser", "--json",
			"--scope", "orchestration:read", "--scope", "filesystem:read", "--scope", "diagnostics:read"))
		at := strings.Index(out, base+"/pair")
		if err != nil || at < 0 {
			http.Error(w, "T3 Code gave no way in", http.StatusBadGateway)
			return
		}
		link, _, _ := strings.Cut(out[at:], `"`)
		http.Redirect(w, r, link, http.StatusSeeOther)
	})}
	context.AfterFunc(ctx, func() { srv.Close() })
	fmt.Printf("%s is at %s/enter (read only, until you press Ctrl+C)\n", id, base)
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
