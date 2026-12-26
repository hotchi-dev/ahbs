package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
	"github.com/hotchi-dev/ahbs/internal/whole"
)

// Waiting for the browser or the docs is not the lead's work. The clock reports
// when a call to an MCP server begins and ends, and while one runs and no model
// is at work, the budget stands still. The lead could report calls it never made.
// So each report is written down where it cannot reach it, and no call is free for
// longer than a call may.
type calls struct {
	mu     sync.Mutex
	open   map[string]started // by their id
	models int                // requests to models under way
	since  time.Time          // nothing but calls is under way, or zero
	spare  time.Duration      // free, and not given back yet
}

// started is a call under way: which agent made it, and how long it can be free.
type started struct {
	agent string
	until time.Time
}

const mostCalls = 1000

// change adds up the time until now and then does what changes the state. Most
// calls are short, so this is exact and not a sample.
func (c *calls) change(now time.Time, do func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.since.IsZero() {
		var end time.Time // of the last call that is still free
		for _, x := range c.open {
			if x.until.After(end) {
				end = x.until
			}
		}
		if end.After(now) {
			end = now
		}
		c.spare += max(0, end.Sub(c.since))
	}
	do()
	for id, x := range c.open {
		if !now.Before(x.until) {
			delete(c.open, id)
		}
	}
	if c.since = (time.Time{}); len(c.open) > 0 && c.models == 0 {
		c.since = now
	}
}

func (c *calls) begin(id, agent string, now time.Time, most time.Duration) {
	c.change(now, func() {
		if c.open == nil {
			c.open = map[string]started{}
		}
		if _, twice := c.open[id]; !twice && len(c.open) < mostCalls {
			c.open[id] = started{agent, now.Add(most)}
		}
	})
}

// end takes one call out, or without an id all of an agent. A harness that goes on
// to its next step has no call open, even if it never said how the last one ended.
func (c *calls) end(id, agent string, now time.Time) {
	c.change(now, func() {
		maps.DeleteFunc(c.open, func(k string, x started) bool { return k == id || id == "" && x.agent == agent })
	})
}

// think counts a request to a model in or out.
func (c *calls) think(n int) { c.change(time.Now(), func() { c.models += n }) }

// take returns what was free since the last time.
func (c *calls) take(now time.Time) (d time.Duration) {
	c.change(now, func() { d, c.spare = c.spare, 0 })
	return d
}

// forget is for the end of a stretch of work. A call that goes on with the next turn
// is not free any more.
func (c *calls) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.open, c.since, c.spare = nil, time.Time{}, 0
}

// call takes a report of the clock.
func (b *box) call(w http.ResponseWriter, r *http.Request) {
	q, now := r.URL.Query(), time.Now().UTC()
	id, agent, server, ended := q.Get("id"), q.Get("agent"), q.Get("server"), q.Get("ended")
	if r.Method != http.MethodPost || len(id)+len(agent) > 200 || ended != "all" && (id == "" || !round.Free(server)) {
		http.Error(w, "not a call", http.StatusBadRequest)
		return
	}
	if s := b.get(); s.Work == nil || s.Stopped {
		return
	}
	switch ended {
	case "all":
		b.calls.end("", agent, now)
		return // it says so at every step
	case "":
		b.calls.begin(id, agent, now, round.At(b.get().Pace).Call)
	default:
		b.calls.end(id, agent, now)
	}
	line, _ := json.Marshal(struct {
		At                time.Time
		ID, Agent, Server string
		Begins            bool
	}{now, id, agent, server, ended == ""})
	f, err := os.OpenFile(filepath.Join(varDir, "calls.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		f.Write(append(line, '\n'))
		f.Close()
	}
}

// settle gives back what is free by now. Nothing may end a turn in between.
func (b *box) settle(now time.Time) {
	b.clock.Lock()
	defer b.clock.Unlock()
	b.spare(b.calls.take(now))
}

// spare gives time back to the budget and to the turn. The clock is held.
func (b *box) spare(d time.Duration) {
	s := b.get()
	if d <= 0 || s.Work == nil || s.Stopped || s.Held {
		return
	}
	next, work := s.Now, s.Work.Add(d)
	next.Free += d
	next.Since = next.Since.Add(d)
	raw, _ := json.Marshal(next)
	if err := whole.Write(turns, raw, 0o644); err != nil {
		b.trouble("give time back", err)
		return
	}
	b.set(func(s *State) { s.Now, s.Work, s.Calls = next, &work, s.Calls+d })
}
