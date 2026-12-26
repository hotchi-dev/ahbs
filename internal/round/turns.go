package round

import (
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
	Budget  = 4 * time.Hour    // how long a lead may work, the time between turns is free
	Grace   = 2 * time.Minute  // from the end of a turn's time until everything in it is ended
	Judging = 45 * time.Minute // how long the judges may take
)

// Now is the turn a lead has. The sandbox keeps it and the clock there reads it.
type Now struct {
	Turn  int           // counted from 1
	Since time.Time     // it began, later by every pause in it
	Free  time.Duration // since the start, not part of the budget
	Max   time.Duration // of this turn, zero for none
}
