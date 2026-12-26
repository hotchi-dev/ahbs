package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Entry is one line of the ledger: a step the supplied agent began or ended,
// with the time outside the machines.
type Entry struct {
	At      time.Time `json:"at"`
	ID      string    `json:"id,omitempty"` // the same when an agent had to say it again
	Machine string    `json:"machine"`
	Session string    `json:"session"`
	Path    string    `json:"path"`
	Process string    `json:"process"`
	Event   string    `json:"event"`
	Step    int       `json:"step"`
	Kind    string    `json:"kind,omitempty"`
	Exit    int       `json:"exit,omitempty"`
}

// Problem is something that must not happen.
type Problem struct {
	At   time.Time
	Who  string // session and path
	What string
}

// Findings sum up a ledger.
type Findings struct {
	Agents, Done int           // leads and subagents
	Moves        int           // times one continued on another machine
	LongestMove  time.Duration // from the last sign on one machine to the first on another
	Problems     []Problem
}

// verify reads the ledger in the order it was written.
//
//   - A step that ended must not begin again. If it does, its result was lost.
//   - Once another process has taken over, the old one must not be heard again.
//     Two would have worked on the same thing.
//   - Two processes of the same agent must not be there at the same time, even if
//     only one of them says anything.
//   - Steps come in order, without a gap.
func verify(all []Entry) (f Findings) {
	type agent struct {
		process, machine string
		last             time.Time
		old              map[string]bool
		ended            int // steps that ended, all below this number
		done             bool
		by               string            // the process that finished it
		here             map[string]string // processes that are there, and where
		both             []overlap
	}
	agents, seen := map[string]*agent{}, map[string]bool{}
	for _, e := range all {
		who := e.Session + " " + e.Path
		a := agents[who]
		if a == nil {
			a = &agent{old: map[string]bool{}, here: map[string]string{}}
			agents[who] = a
		}
		if e.ID != "" && seen[e.ID] {
			continue
		}
		seen[e.ID] = true
		bad := func(s string, args ...any) {
			f.Problems = append(f.Problems, Problem{e.At, who, fmt.Sprintf(s, args...)})
		}
		switch e.Event {
		case "here":
			for p, m := range a.here {
				if p != e.Process {
					a.both = append(a.both, overlap{p, m, e.Machine, e.At})
				}
			}
			a.here[e.Process] = e.Machine
			continue
		case "gone":
			delete(a.here, e.Process)
			a.both = slices.DeleteFunc(a.both, func(o overlap) bool { return o.old == e.Process && e.At.Sub(o.at) < noticing })
			continue
		}
		if a.old[e.Process] {
			bad("%s step %d on %s, after %s had taken over", e.Event, e.Step, e.Machine, a.machine)
			continue
		}
		if a.process != "" && a.process != e.Process {
			a.old[a.process] = true
			if a.machine != e.Machine {
				f.Moves++
				f.LongestMove = max(f.LongestMove, e.At.Sub(a.last))
			}
		}
		a.process, a.machine, a.last = e.Process, e.Machine, e.At
		switch e.Event {
		case "start":
			if a.ended > 0 {
				bad("started from the beginning on %s, after %d steps", e.Machine, a.ended)
			}
		case "begin":
			if e.Step < a.ended {
				bad("step %d ran again on %s, although it had ended", e.Step, e.Machine)
			}
			if e.Step > a.ended {
				bad("step %d began on %s, but step %d never ended", e.Step, e.Machine, a.ended)
			}
		case "end":
			a.ended = max(a.ended, e.Step+1)
		case "done":
			if a.by == e.Process { // a resumed agent says it again
				bad("finished twice")
			}
			a.done, a.by = true, e.Process
		}
	}
	for who, a := range agents {
		for _, o := range a.both {
			f.Problems = append(f.Problems, Problem{o.at, who, fmt.Sprintf("started on %s while it was still running on %s", o.to, o.from)})
		}
		f.Agents++
		// A lead that is done had the answers of its subagents, even if one of
		// them could not say so any more.
		lead, _, _ := strings.Cut(who, "/")
		if a.done || agents[lead] != nil && agents[lead].done {
			f.Done++
		}
	}
	slices.SortStableFunc(f.Problems, func(a, b Problem) int { return a.At.Compare(b.At) })
	return
}

// overlap is a second process that came while the old one was still there.
type overlap struct {
	old, from, to string
	at            time.Time
}

// noticing is how long the lab may take to see that a process has ended.
const noticing = 300 * time.Millisecond

func (f Findings) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d of %d agents are done, subagents included\n", f.Done, f.Agents)
	fmt.Fprintf(&b, "%d continued on another machine, the slowest after %s\n", f.Moves, f.LongestMove.Round(100*time.Millisecond))
	fmt.Fprintf(&b, "%d problems\n", len(f.Problems))
	for i, p := range f.Problems {
		if i == 20 {
			fmt.Fprintf(&b, "  and %d more\n", len(f.Problems)-i)
			break
		}
		fmt.Fprintf(&b, "  %s  %s: %s\n", p.At.Local().Format(time.TimeOnly), p.Who, p.What)
	}
	return b.String()
}

// open lists the agents that are not done, for status.
func open(all []Entry) (out []string) {
	state := map[string]string{}
	for _, e := range all {
		if e.Event == "here" || e.Event == "gone" {
			continue
		}
		state[e.Session+" "+e.Path] = fmt.Sprintf("%s %s: %s step %d on %s", e.Session, e.Path, e.Event, e.Step, e.Machine)
		if e.Event == "done" {
			delete(state, e.Session+" "+e.Path)
		}
	}
	for who, s := range state {
		lead, _, sub := strings.Cut(who, "/")
		if _, busy := state[lead]; sub && !busy {
			continue
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return
}
