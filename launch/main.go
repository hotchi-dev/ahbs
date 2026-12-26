// Command launch runs the sessions of a round in T3 Code, one sandbox each, on
// the nodes in config.local.json.
//
//	launch image  [-node N]            build the sandbox image and put it on the nodes
//	launch check  [-node N] [-full]    test an empty sandbox on each node, or a full wave of them, without a model
//	launch trial  -node N [-model M]   a two-minute rehearsal with each model, to test the whole path
//	launch run    -wave W|-only IDS    run sessions, or pick up the ones that are running
//	              -pace 8              with every time divided by 8, to try out a round
//	launch judge  -wave W|-only IDS    have the saved entries of finished sessions judged
//	launch scores                      write the judges' tables for the results PDF
//	launch status                      where every session is
//	launch open     ID                 show a session in the browser
//	launch feedback ID FILE            give a session the judges' feedback on its draft
//	launch finish   ID                 end a session early and save it
//
// trial and run use the subscription or key behind models.url, so they do
// nothing without -yes. The launcher has to stay up while sessions run: it
// carries their model and web traffic. When it restarts, sessions continue.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
)

type options struct {
	node, only, model string
	wave, pace        int
	yes, keep, full   bool
	drafts, again     bool
}

// launcher holds the plan and the place results go to.
type launcher struct {
	round.Round
	options
	root, results string // the repository, and results/ in it
	owner         string // the id of this launcher
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "launch:", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) < 2 {
		return errors.New("usage: launch image|check|trial|run|judge|scores|status|open|feedback|finish (see the top of launch/main.go)")
	}
	l := &launcher{}
	fs := flag.NewFlagSet("launch "+os.Args[1], flag.ExitOnError)
	rules := fs.String("round", "round.json", "rules of the round")
	config := fs.String("config", "config.local.json", "your nodes")
	fs.StringVar(&l.results, "results", "results", "where sessions are saved")
	fs.StringVar(&l.node, "node", "", "only this node")
	fs.StringVar(&l.only, "only", "", "only these sessions, separated by commas")
	fs.StringVar(&l.model, "model", "", "only this model, by its short name")
	fs.IntVar(&l.wave, "wave", 0, "the wave to run")
	fs.IntVar(&l.pace, "pace", 0, "divide every time by this, to try out a round. For run only new sessions, for judge the default is the session's own")
	fs.BoolVar(&l.yes, "yes", false, "really use the models")
	fs.BoolVar(&l.full, "full", false, "check as many sandboxes at once as a wave has")
	fs.BoolVar(&l.drafts, "draft", false, "judge the drafts, not the entries")
	fs.BoolVar(&l.again, "again", false, "judge what is judged already once more")
	fs.BoolVar(&l.keep, "keep", false, "leave the sandboxes in place afterwards")
	fs.Parse(os.Args[2:])
	var err error
	if l.Round, err = round.Files(*rules, *config); err != nil {
		return err
	}
	if l.root, err = filepath.Abs(filepath.Dir(*rules)); err != nil {
		return err
	}
	if l.results, err = filepath.Abs(l.results); err != nil {
		return err
	}
	if l.owner, err = ownerIn(l.results); err != nil {
		return err
	}
	if l.node != "" && !slices.ContainsFunc(l.Nodes, func(n round.Node) bool { return n.Name == l.node }) {
		return fmt.Errorf("no node is called %q", l.node)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch os.Args[1] {
	case "image":
		return l.image(ctx)
	case "check":
		return l.check(ctx)
	case "trial":
		return l.trial(ctx)
	case "run":
		return l.run(ctx)
	case "judge":
		return l.judge(ctx)
	case "scores":
		return l.scores(ctx)
	case "status":
		return l.status(ctx)
	case "open":
		return l.open(ctx, fs.Arg(0))
	case "feedback":
		return l.feedback(ctx, fs.Arg(0), fs.Arg(1))
	case "finish":
		return l.end(ctx, fs.Arg(0))
	}
	return fmt.Errorf("unknown command %q", os.Args[1])
}

// nodes are the ones this command is about.
func (l *launcher) nodes() (out []round.Node) {
	for _, n := range l.Nodes {
		if l.node == "" || l.node == n.Name {
			out = append(out, n)
		}
	}
	return
}

// each runs f for every item at once and joins what went wrong. A failure is
// also printed when it happens, since the others may take hours.
func each[T any](items []T, name func(T) string, f func(T) error) error {
	errs := make(chan error)
	for _, it := range items {
		go func() {
			err := f(it)
			if err != nil {
				err = fmt.Errorf("%s: %w", name(it), err)
				fmt.Fprintf(os.Stderr, "%s  FAILED %v\n", time.Now().Format("3:04:05 pm"), err)
			}
			errs <- err
		}()
	}
	bad := 0
	for range items {
		if err := <-errs; err != nil {
			bad++
		}
	}
	if bad > 0 {
		return fmt.Errorf("%d of %d failed", bad, len(items))
	}
	return nil
}

func expand(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, rest)
	}
	return p
}
