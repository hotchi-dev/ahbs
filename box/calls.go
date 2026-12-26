package main

import (
	"encoding/json"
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
// longer than round.Call.
type calls struct {
	mu     sync.Mutex
	open   map[string]time.Time // when each began
	models int                  // requests to models under way
	since  time.Time            // nothing but calls is under way, or zero
	spare  time.Duration        // free, and not given back yet
}

const mostCalls = 1000

// change adds up the time until now and then does what changes the state. Most
// calls are short, so this is exact and not a sample.
func (c *calls) change(now time.Time, do func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.since.IsZero() {
		var end time.Time // of the last call that is still free
		for _, at := range c.open {
			if e := at.Add(round.Call); e.After(end) {
				end = e
			}
		}
		if end.After(now) {
			end = now
		}
		c.spare += max(0, end.Sub(c.since))
	}
	do()
	for id, at := range c.open {
		if now.Sub(at) >= round.Call {
			delete(c.open, id)
		}
	}
	if c.since = (time.Time{}); len(c.open) > 0 && c.models == 0 {
		c.since = now
	}
}

func (c *calls) note(id string, begins bool, now time.Time) {
	c.change(now, func() {
		if !begins {
			delete(c.open, id)
			return
		}
		if c.open == nil {
			c.open = map[string]time.Time{}
		}
		if _, twice := c.open[id]; !twice && len(c.open) < mostCalls {
			c.open[id] = now
		}
	})
}

// think counts a request to a model in or out.
func (c *calls) think(n int) { c.change(time.Now(), func() { c.models += n }) }

// take returns what was free since the last time. While a call goes on, it does so
// once a second.
func (c *calls) take(now time.Time) (d time.Duration) {
	c.change(now, func() {
		if len(c.open) == 0 || c.models > 0 || c.spare >= time.Second {
			d, c.spare = c.spare, 0
		}
	})
	return d
}

// forget drops what happened while the lead waited. That time was free anyway.
func (c *calls) forget() {
	c.mu.Lock()
	c.since, c.spare = time.Time{}, 0
	c.mu.Unlock()
}

// call takes a report of the clock.
func (b *box) call(w http.ResponseWriter, r *http.Request) {
	q, now := r.URL.Query(), time.Now().UTC()
	id, server := q.Get("id"), q.Get("server")
	if r.Method != http.MethodPost || id == "" || len(id) > 200 || !round.Listed(server) {
		http.Error(w, "not a call", http.StatusBadRequest)
		return
	}
	if s := b.get(); s.Work == nil || s.Stopped {
		return
	}
	begins := q.Get("ended") == ""
	b.calls.note(id, begins, now)
	line, _ := json.Marshal(struct {
		At         time.Time
		ID, Server string
		Begins     bool
	}{now, id, server, begins})
	f, err := os.OpenFile(filepath.Join(varDir, "calls.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		f.Write(append(line, '\n'))
		f.Close()
	}
}

// spare gives time back to the budget and to the turn.
func (b *box) spare(d time.Duration) {
	b.clock.Lock()
	defer b.clock.Unlock()
	s := b.get()
	if s.Work == nil || s.Stopped {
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
