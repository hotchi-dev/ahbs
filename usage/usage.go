// Package usage reads token counts from the files Claude Code, Codex and
// Antigravity write in a sandbox home, and prices them at published API rates.
// One sandbox holds one run, so every session found belongs to it.
package usage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Tokens counts disjoint input buckets. Output includes reasoning.
type Tokens struct {
	Fresh, CacheRead, CacheWrite, CacheWriteLong, Output, Reasoning int64
	Calls                                                           int64
}

// Scaled is an estimate: the same mix, for a total that was counted elsewhere.
func (t Tokens) Scaled(by float64) Tokens {
	n := func(v int64) int64 { return int64(float64(v) * by) }
	return Tokens{Fresh: n(t.Fresh), CacheRead: n(t.CacheRead), CacheWrite: n(t.CacheWrite), CacheWriteLong: n(t.CacheWriteLong), Output: n(t.Output), Reasoning: n(t.Reasoning), Calls: t.Calls}
}

func (t *Tokens) add(o Tokens) {
	t.Fresh += o.Fresh
	t.CacheRead += o.CacheRead
	t.CacheWrite += o.CacheWrite
	t.CacheWriteLong += o.CacheWriteLong
	t.Output += o.Output
	t.Reasoning += o.Reasoning
	t.Calls += o.Calls
}

// Input is everything the model read, cached or not.
func (t Tokens) Input() int64 { return t.Fresh + t.CacheRead + t.CacheWrite + t.CacheWriteLong }

// Row is one model's use by the lead or by its helpers.
type Row struct {
	Model  string
	Helper bool
	Tokens
	USD    float64
	Priced bool // false when the model has no published rate
}

// Report is a whole run. Unread names files that could not be read, so a
// partial total is never mistaken for a full one.
type Report struct {
	Rows     []Row
	Sessions int
	Helpers  int      // sessions run by helpers
	Unread   []string `json:",omitempty"`
}

type key struct {
	model  string
	helper bool
}

type book struct {
	rows map[key]*Row
	Report
}

func (b *book) call(model string, helper bool, t Tokens) {
	if t.Input()+t.Output == 0 {
		return
	}
	t.Calls = 1
	model = canonical(model)
	k := key{model, helper}
	if b.rows[k] == nil {
		b.rows[k] = &Row{Model: model, Helper: helper}
	}
	r := b.rows[k]
	r.add(t)
	usd, ok := price(model, t)
	r.USD, r.Priced = r.USD+usd, ok
}

func (b *book) session(helper bool) {
	b.Sessions++
	if helper {
		b.Helpers++
	}
}

func (b *book) bad(path string, err error) {
	b.Unread = append(b.Unread, fmt.Sprintf("%s: %v", filepath.Base(path), err))
}

// Read totals every session under home.
func Read(home string) (Report, error) {
	b := &book{rows: map[key]*Row{}}
	walk(filepath.Join(home, ".claude/projects"), ".jsonl", b.claude)
	for _, d := range []string{"sessions", "archived_sessions"} {
		walk(filepath.Join(home, ".codex", d), ".jsonl", b.codex)
	}
	b.antigravity(home)
	for _, r := range b.rows {
		b.Rows = append(b.Rows, *r)
	}
	sortRows(b.Rows)
	if b.Sessions == 0 {
		return b.Report, errors.New("no session files yet")
	}
	return b.Report, nil
}

// Metered is one model call that something else counted.
type Metered struct {
	Model string
	Tokens
}

// Sum prices calls like Read does. Who made them, lead or helper, is unknown.
func Sum(calls []Metered) Report {
	b := &book{rows: map[key]*Row{}}
	for _, c := range calls {
		b.call(c.Model, false, c.Tokens)
	}
	for _, r := range b.rows {
		b.Rows = append(b.Rows, *r)
	}
	sortRows(b.Rows)
	return b.Report
}

func walk(root, ext string, f func(string)) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && filepath.Ext(p) == ext {
			f(p)
		}
		return nil // a missing harness folder is normal
	})
}

// lines calls f for each complete line that contains any of the marks.
func lines(path string, f func([]byte) error, marks ...string) error {
	h, err := os.Open(path)
	if err != nil {
		return err
	}
	defer h.Close()
	r := bufio.NewReaderSize(h, 1<<20)
	for {
		l, err := r.ReadBytes('\n')
		if err != nil {
			return nil // the last line may still be being written
		}
		for _, m := range marks {
			if bytes.Contains(l, []byte(m)) {
				if err := f(l); err != nil {
					return err
				}
				break
			}
		}
	}
}

// claude reads one transcript. Streaming writes a message several times, so
// the last copy of each message and request pair counts.
func (b *book) claude(path string) {
	type usage struct {
		Input  int64 `json:"input_tokens"`
		Read   int64 `json:"cache_read_input_tokens"`
		Write  int64 `json:"cache_creation_input_tokens"`
		Output int64 `json:"output_tokens"`
		Split  struct {
			Long int64 `json:"ephemeral_1h_input_tokens"`
		} `json:"cache_creation"`
		Details struct {
			Thinking int64 `json:"thinking_tokens"`
		} `json:"output_tokens_details"`
	}
	type message struct {
		model string
		usage
	}
	last := map[string]message{}
	var order []string
	err := lines(path, func(l []byte) error {
		var v struct {
			Type      string
			RequestID string `json:"requestId"`
			Message   struct {
				ID, Model string
				Usage     *usage
			}
		}
		if err := json.Unmarshal(l, &v); err != nil {
			return err
		}
		if v.Type != "assistant" || v.Message.Usage == nil || v.Message.Model == "<synthetic>" {
			return nil
		}
		id := v.Message.ID + ":" + v.RequestID
		if _, ok := last[id]; !ok {
			order = append(order, id)
		}
		last[id] = message{v.Message.Model, *v.Message.Usage}
		return nil
	}, `"usage"`)
	if err != nil {
		b.bad(path, err)
	}
	if len(order) == 0 {
		return
	}
	helper := strings.Contains(filepath.ToSlash(path), "/subagents/")
	b.session(helper)
	for _, id := range order {
		m := last[id]
		long := min(m.Split.Long, m.Write)
		b.call(m.model, helper, Tokens{Fresh: m.Input, CacheRead: m.Read, CacheWrite: m.Write - long, CacheWriteLong: long, Output: m.Output, Reasoning: m.Details.Thinking})
	}
}

// codex reads one rollout. Its counters are cumulative and repeat, so each
// call is the change since the previous total.
func (b *book) codex(path string) {
	type counter struct {
		Input     int64 `json:"input_tokens"`
		Cached    int64 `json:"cached_input_tokens"`
		Write     int64 `json:"cache_write_input_tokens"`
		Output    int64 `json:"output_tokens"`
		Reasoning int64 `json:"reasoning_output_tokens"`
	}
	var prev counter
	model, helper, any, headed := "", false, false, false
	err := lines(path, func(l []byte) error {
		var v struct {
			Type    string
			Payload struct {
				Type         string
				Model        string
				Source       json.RawMessage
				ThreadSource string `json:"thread_source"`
				Info         *struct {
					Total counter `json:"total_token_usage"`
				}
			}
		}
		if err := json.Unmarshal(l, &v); err != nil {
			return err
		}
		switch {
		case v.Type == "session_meta" && !headed: // a helper's file repeats its parent's header after its own
			headed = true
			helper = v.Payload.ThreadSource == "subagent" || bytes.Contains(v.Payload.Source, []byte(`"subagent"`))
		case v.Type == "turn_context":
			model = v.Payload.Model
		case v.Type == "event_msg" && v.Payload.Type == "token_count" && v.Payload.Info != nil:
			n := v.Payload.Info.Total
			if n.Input < prev.Input || n.Output < prev.Output {
				return errors.New("token counters went backwards")
			}
			d := counter{n.Input - prev.Input, n.Cached - prev.Cached, n.Write - prev.Write, n.Output - prev.Output, n.Reasoning - prev.Reasoning}
			prev = n
			if d.Input+d.Output > 0 {
				any = true
				b.call(model, helper, Tokens{Fresh: d.Input - d.Cached - d.Write, CacheRead: d.Cached, CacheWrite: d.Write, Output: d.Output, Reasoning: d.Reasoning})
			}
		}
		return nil
	}, `"session_meta"`, `"turn_context"`, `"token_count"`)
	if err != nil {
		b.bad(path, err)
	}
	if any {
		b.session(helper)
	}
}
