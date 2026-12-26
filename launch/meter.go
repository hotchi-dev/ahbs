package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/hotchi-dev/ahbs/usage"
)

// meter reads the token counts out of a model's reply as it passes. The agent
// can edit what its harness wrote down, but not this.
type meter struct {
	line    []byte
	lost    bool  // the current line was too long to look at
	written int64 // to the cache in all. The last message of a reply repeats this without the split
	tokens  usage.Tokens
}

const longestLine = 32 << 20 // a reply that is not streamed is one line

func (m *meter) Write(b []byte) (int, error) {
	n := len(b)
	for len(b) > 0 {
		part, rest, ended := bytes.Cut(b, []byte("\n"))
		if m.lost = m.lost || len(m.line)+len(part) > longestLine; m.lost {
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

// end looks at a finished line. Counts repeat and grow within one reply, so
// the largest of each is the total.
func (m *meter) end() {
	l := bytes.TrimSpace(m.line)
	m.line, m.lost = m.line[:0], false
	l = bytes.TrimSpace(bytes.TrimPrefix(l, []byte("data:")))
	if !bytes.Contains(l, []byte(`"usage`)) || l[0] != '{' {
		return
	}
	var v struct {
		counts
		Message, Response *counts // where Anthropic and OpenAI put them in a stream
	}
	if json.Unmarshal(l, &v) != nil {
		return
	}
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

// calls reads models.jsonl. A last line that was cut off is left out.
func calls(path string) (out []call, err error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	in := bufio.NewScanner(f)
	in.Buffer(nil, 1<<20)
	for in.Scan() {
		var c call
		if json.Unmarshal(in.Bytes(), &c) == nil {
			out = append(out, c)
		}
	}
	return out, in.Err()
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
