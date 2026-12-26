package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/hotchi-dev/ahbs/usage"
)

// meter reads the token counts out of a model's reply as it passes. The agent
// can edit what its harness wrote down, but not this.
type meter struct {
	off     bool // for lists, which are no answers
	kind    byte // of the reply: 0 not known yet, 's' a stream, 'j' one piece of JSON
	whole   bool // the model said that it was done
	line    []byte
	lost    bool  // what is in line has become too long to look at
	written int64 // to the cache in all. The last message of a reply repeats this without the split
	tokens  usage.Tokens
}

const longest = 4 << 20 // of a message in a stream, or of a reply in one piece

func (m *meter) Write(b []byte) (int, error) {
	n := len(b)
	if m.off {
		return n, nil
	}
	if m.kind == 0 {
		b = bytes.TrimLeft(b, " \r\n\t")
		if len(b) == 0 {
			return n, nil
		}
		if m.kind = 's'; b[0] == '{' || b[0] == '[' {
			m.kind = 'j'
		}
	}
	for len(b) > 0 {
		part, rest, ended := b, []byte(nil), false
		if m.kind == 's' {
			part, rest, ended = bytes.Cut(b, []byte("\n"))
		}
		if m.lost = m.lost || len(m.line)+len(part) > longest; m.lost {
			m.line = nil
		} else {
			m.line = append(m.line, part...)
		}
		if ended {
			m.end()
		}
		b = rest
	}
	return n, nil
}

// total also says whether the reply was complete.
func (m *meter) total() (usage.Tokens, bool) { m.end(); return m.tokens, m.whole }

// last has what each service only sends when the model is done.
var last = [][]byte{[]byte(`"message_stop"`), []byte(`"stop_reason":"`), []byte(`"response.completed"`), []byte(`"response.incomplete"`), []byte(`"response.failed"`), []byte(`"finishReason"`)}

// end looks at a finished message. Counts repeat and grow within one reply, so
// the largest of each is the total.
func (m *meter) end() {
	l := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(m.line), []byte("data:")))
	if m.kind == 's' {
		m.whole = m.whole || slices.ContainsFunc(last, func(w []byte) bool { return bytes.Contains(l, w) })
	} else {
		m.whole = json.Valid(l)
	}
	if m.line, m.lost = m.line[:0], false; !bytes.Contains(l, []byte(`"usage`)) {
		return
	}
	type message struct {
		counts
		Message, Response *counts // where Anthropic and OpenAI put them in a stream
	}
	all := make([]message, 1)
	var err error
	if l[0] == '[' { // Google, when asked for a stream without alt=sse
		err = json.Unmarshal(l, &all)
	} else {
		err = json.Unmarshal(l, &all[0])
	}
	if err != nil {
		return
	}
	for _, v := range all {
		for _, c := range []*counts{&v.counts, v.Message, v.Response} {
			if c == nil {
				continue
			}
			t, o := c.tokens(), &m.tokens
			m.written = max(m.written, t.CacheWrite+t.CacheWriteLong)
			o.Fresh, o.CacheRead, o.CacheWriteLong = max(o.Fresh, t.Fresh), max(o.CacheRead, t.CacheRead), max(o.CacheWriteLong, t.CacheWriteLong)
			o.CacheWrite = m.written - o.CacheWriteLong
			o.Output, o.Reasoning = max(o.Output, t.Output), max(o.Reasoning, t.Reasoning)
		}
	}
}

// counts has the fields of all three services.
type counts struct {
	Usage *struct {
		Input      int64 `json:"input_tokens"`
		Output     int64 `json:"output_tokens"`
		Read       int64 `json:"cache_read_input_tokens"`     // Anthropic, not part of input
		Write      int64 `json:"cache_creation_input_tokens"` // the same
		WriteSplit struct {
			Long int64 `json:"ephemeral_1h_input_tokens"`
		} `json:"cache_creation"`
		In *struct { // OpenAI, part of input
			Cached int64 `json:"cached_tokens"`
			Write  int64 `json:"cache_write_tokens"`
		} `json:"input_tokens_details"`
		Out struct {
			Reasoning int64 `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	}
	UsageMetadata *struct { // Google
		Prompt     int64 `json:"promptTokenCount"`
		Cached     int64 `json:"cachedContentTokenCount"`
		Candidates int64 `json:"candidatesTokenCount"`
		Thoughts   int64 `json:"thoughtsTokenCount"`
		ToolUse    int64 `json:"toolUsePromptTokenCount"`
	}
}

func (c *counts) tokens() (t usage.Tokens) {
	if u := c.Usage; u != nil {
		t = usage.Tokens{Fresh: u.Input, CacheRead: u.Read, CacheWrite: u.Write - u.WriteSplit.Long, CacheWriteLong: u.WriteSplit.Long, Output: u.Output, Reasoning: u.Out.Reasoning}
		if u.In != nil {
			t.CacheRead, t.CacheWrite = u.In.Cached, u.In.Write
			t.Fresh -= u.In.Cached + u.In.Write
		}
	}
	if g := c.UsageMetadata; g != nil {
		t = usage.Tokens{Fresh: g.Prompt + g.ToolUse - g.Cached, CacheRead: g.Cached, Output: g.Candidates + g.Thoughts, Reasoning: g.Thoughts}
	}
	return
}

// calls reads models.jsonl. A line that is damaged, like a last one that was
// cut off, is left out: it must not keep a session from being saved.
func calls(path string) (out []call, err error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	in := bufio.NewReader(f)
	for {
		l, err := in.ReadBytes('\n')
		var c call
		if json.Unmarshal(l, &c) == nil {
			out = append(out, c)
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

// metered prices what the launcher counted.
func metered(cs []call) usage.Report {
	var m []usage.Metered
	for _, c := range cs {
		if c.Tokens != nil {
			m = append(m, usage.Metered{Model: strings.TrimSpace(c.Model), Tokens: *c.Tokens})
		}
	}
	return usage.Sum(m)
}
