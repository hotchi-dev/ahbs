package round

import (
	"slices"
	"strings"
	"time"
)

// Turn is one of a session's prompts.
type Turn struct {
	Name   string
	At     time.Duration // not before this long after the first prompt
	Max    time.Duration // it is stopped after this long, zero means never
	Judged bool          // it waits for the judges to look at the draft
}

// File is the turn's prompt in care/turns.
func (t Turn) File(n int) string {
	return string(rune('0'+n)) + "-" + strings.ReplaceAll(strings.ToLower(t.Name), " ", "-") + ".md"
}

// Turns are those of every session. A turn never interrupts the one before it.
// RULES.md says the same.
var Turns = []Turn{
	{Name: "Plan"},
	{Name: "Build", At: 30 * time.Minute},
	{Name: "Debug and fix", At: 150 * time.Minute, Max: 90 * time.Minute},
	{Name: "Build", Judged: true},
	{Name: "Debug and fix", Max: 90 * time.Minute},
}

const (
	Budget     = 4 * time.Hour    // how long a lead may work, the time between turns is free
	Grace      = 2 * time.Minute  // from the end of a turn's time until everything in it is ended
	Judging    = 45 * time.Minute // how long the judges may take
	MostJudges = 3                // that fit into it, one after the other
	Call       = 2 * time.Minute  // the most of one call to an MCP server that is not work
	Silence    = 10 * time.Minute // how long a turn goes on only because of a command in the background
)

// Schedule holds the times of a session.
type Schedule struct {
	Turns                  []Turn
	Budget, Grace, Judging time.Duration
	Silence                time.Duration
	Call                   time.Duration
}

// At returns the schedule for a pace. At 8, which is for trying out a round, every
// time is an eighth. Saving an entry and judging it take some minutes at any pace.
func At(pace int) Schedule {
	s := Schedule{slices.Clone(Turns), Budget, Grace, Judging, Silence, Call}
	if pace <= 1 {
		return s
	}
	p := time.Duration(pace)
	for i := range s.Turns {
		s.Turns[i].At /= p
		s.Turns[i].Max /= p
	}
	s.Call = max(s.Call/p, 15*time.Second)
	s.Silence = max(s.Silence/p, 90*time.Second)
	s.Budget, s.Grace, s.Judging = s.Budget/p, max(s.Grace/p, 30*time.Second), max(s.Judging/p, 28*time.Minute)
	return s
}

// Now is the turn a lead has. The sandbox keeps it and the clock there reads it.
type Now struct {
	Turn  int           // counted from 1
	Since time.Time     // it began, later by every pause in it
	Free  time.Duration // since the start, not part of the budget
	Max   time.Duration // of this turn, zero for none
	Pace  int           // times are divided by it, zero for not at all
}
