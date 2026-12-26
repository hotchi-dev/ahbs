package usage

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(body), 0o644)); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, home string) (Report, Total) {
	t.Helper()
	r, err := Read(home)
	if err != nil {
		t.Fatal(err)
	}
	return r, r.Total()
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func claudeLine(id, model string, in, cached, write, long, out int) string {
	return fmt.Sprintf(`{"type":"assistant","requestId":"r%s","message":{"id":"%s","model":"%s","usage":{"input_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_1h_input_tokens":%d},"output_tokens":%d}}}`+"\n", id, id, model, in, cached, write, long, out)
}

func TestClaude(t *testing.T) {
	home := t.TempDir()
	// A streamed message is written twice; only the last copy counts.
	put(t, filepath.Join(home, ".claude/projects/p/lead.jsonl"),
		claudeLine("a", "claude-opus-5-6", 10, 1000, 200, 200, 1)+
			claudeLine("a", "claude-opus-5-6", 10, 1000, 200, 200, 50)+
			`{"type":"user","message":{"content":"the word \"usage\" in a prompt"}}`+"\n"+
			claudeLine("b", "claude-opus-5-6", 5, 2000, 100, 0, 70)+
			`{"type":"assistant","message":{"id":"half","usa`) // still being written
	put(t, filepath.Join(home, ".claude/projects/p/lead/subagents/x.jsonl"), claudeLine("c", "claude-haiku-5-5-20260901", 1000, 0, 0, 0, 100))
	r, all := read(t, home)
	if r.Sessions != 2 || r.Helpers != 1 || len(r.Unread) != 0 {
		t.Errorf("sessions %d, helpers %d, unread %v", r.Sessions, r.Helpers, r.Unread)
	}
	if all.Input() != 1210+2105+1000 || all.CacheRead != 3000 || all.Output != 220 || all.Calls != 3 {
		t.Errorf("totals: %+v", all)
	}
	if all.Helper.Input() != 1000 || all.Helper.Output != 100 {
		t.Errorf("helpers: %+v", all.Helper)
	}
	// Opus: 15 fresh at $4, 3000 read at $0.20, 100 written at $5, 200 at $8
	// and 120 out at $20. Haiku: 1000 in at $0.10 and 100 out at $0.50.
	if want := (15*4 + 3000*0.2 + 100*5 + 200*8 + 120*20 + 1000*0.1 + 100*0.5) / 1e6; !near(all.USD, want) {
		t.Errorf("cost %.8f, want %.8f", all.USD, want)
	}
}

func codexCount(in, cached, out int) string {
	return fmt.Sprintf(`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"output_tokens":%d}}}}`+"\n", in, cached, out)
}

func TestCodex(t *testing.T) {
	home := t.TempDir()
	put(t, filepath.Join(home, ".codex/sessions/2026/12/26/lead.jsonl"),
		`{"type":"session_meta","payload":{"source":"cli"}}`+"\n"+`{"type":"turn_context","payload":{"model":"gpt-6.3-astra"}}`+"\n"+
			codexCount(1000, 0, 10)+codexCount(1000, 0, 10)+ // repeated, not a new call
			codexCount(301000, 200000, 110)) // a 300k prompt pays the long rate
	put(t, filepath.Join(home, ".codex/archived_sessions/help.jsonl"),
		`{"type":"session_meta","payload":{"source":{"subagent":{"thread_spawn":{}}}}}`+"\n"+`{"type":"session_meta","payload":{"source":"cli","thread_source":"user"}}`+"\n"+`{"type":"turn_context","payload":{"model":"gpt-6-luna"}}`+"\n"+codexCount(500, 0, 5))
	r, all := read(t, home)
	if r.Sessions != 2 || r.Helpers != 1 || all.Calls != 3 || all.Input() != 301500 || all.Output != 115 || all.Helper.Output != 5 {
		t.Errorf("%+v %+v", r, all)
	}
	want := (1000*8 + 10*40 + 100000*16 + 200000*0.8 + 100*60 + 500*0.1 + 5*0.5) / 1e6
	if !near(all.USD, want) {
		t.Errorf("cost %.8f, want %.8f", all.USD, want)
	}
}

func TestProblemsAreNamed(t *testing.T) {
	home := t.TempDir()
	if _, err := Read(home); err == nil {
		t.Error("an empty home gave a total")
	}
	put(t, filepath.Join(home, ".codex/sessions/a.jsonl"), `{"type":"turn_context","payload":{"model":"gpt-9-nova"}}`+"\n"+codexCount(1000, 0, 10)+codexCount(10, 0, 1))
	put(t, filepath.Join(home, ".claude/projects/p/b.jsonl"), claudeLine("a", "claude-opus-5-6", 1, 0, 0, 0, 1)+`{"usage" broken}`+"\n")
	r, all := read(t, home)
	if got := strings.Join(r.Unread, " "); !strings.Contains(got, "a.jsonl") || !strings.Contains(got, "b.jsonl") {
		t.Error("damaged files not reported:", got)
	}
	if len(all.Unpriced) != 1 || all.Unpriced[0] != "gpt-9-nova" {
		t.Error("a model without a rate was not reported:", all.Unpriced)
	}
}

// field encodes one protobuf field.
func field(n int, v any) []byte {
	num := func(x uint64) (b []byte) {
		for ; x > 127; x >>= 7 {
			b = append(b, byte(x)|128)
		}
		return append(b, byte(x))
	}
	switch x := v.(type) {
	case int:
		return append(num(uint64(n)<<3), num(uint64(x))...)
	case string:
		return field(n, []byte(x))
	case []byte:
		return append(append(num(uint64(n)<<3|2), num(uint64(len(x)))...), x...)
	}
	panic("type")
}

func join(b ...[]byte) (out []byte) {
	for _, x := range b {
		out = append(out, x...)
	}
	return
}

func TestAntigravity(t *testing.T) {
	bin, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 is not installed; the sandbox image has it")
	}
	home := t.TempDir()
	dir := filepath.Join(home, ".gemini/antigravity-cli")
	if err := os.MkdirAll(filepath.Join(dir, "conversations"), 0o755); err != nil {
		t.Fatal(err)
	}
	use := func(key string) []byte {
		return join(field(1, 7), field(2, 1000), field(5, 4000), field(3, 90), field(9, 60), field(10, 40), field(11, key))
	}
	gen := field(1, join(field(4, use("one")), field(19, "gemini-4-neon-high")))
	step := join(field(9, use("one")), field(24, field(12, "gemini-4-neon"))) // the same call again
	db := func(name string, sql string) {
		if out, err := exec.Command(bin, filepath.Join(dir, name), sql).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
	}
	tables := "CREATE TABLE gen_metadata(data BLOB); CREATE TABLE steps(metadata BLOB);"
	db("conversations/lead.db", tables+"INSERT INTO gen_metadata VALUES(x'"+hex.EncodeToString(gen)+"'); INSERT INTO steps VALUES(x'"+hex.EncodeToString(step)+"');")
	db("conversations/kid.db", tables+"INSERT INTO gen_metadata VALUES(x'"+hex.EncodeToString(field(1, join(field(4, use("two")), field(19, "gemini-4-hydrogen"))))+"');")
	db("conversation_summaries.db", "CREATE TABLE conversation_summaries(conversation_id, parent_conversation_id); INSERT INTO conversation_summaries VALUES('lead',''),('kid','lead');")
	r, all := read(t, home)
	if r.Sessions != 2 || r.Helpers != 1 || all.Calls != 2 || all.Input() != 10000 || all.Output != 200 || all.Reasoning != 120 || all.Helper.Output != 100 {
		t.Errorf("%+v %+v", r, all)
	}
	want := (1000*3 + 4000*0.15 + 100*15 + 1000*1.5 + 4000*0.075 + 100*7.5) / 1e6
	if !near(all.USD, want) {
		t.Errorf("cost %.8f, want %.8f", all.USD, want)
	}
}

func TestParseRejectsDamage(t *testing.T) {
	good := field(1, "hello")
	if _, err := parse(good); err != nil {
		t.Fatal(err)
	}
	for _, b := range [][]byte{good[:3], {0x80}, {0x0b}} {
		if _, err := parse(b); err == nil {
			t.Errorf("accepted %x", b)
		}
	}
}

// Every model a lead or helper may use needs a full rate.
func TestRatesCoverTheRound(t *testing.T) {
	for _, m := range []string{"claude-opus-5-5", "claude-opus-5-6", "claude-sonnet-5-5", "claude-sonnet-5-6", "claude-haiku-5-5", "gpt-6.3-astra", "gpt-6.2-sol", "gpt-6.1-terra", "gpt-6-luna", "gemini-4-neon", "gemini-4-hydrogen", "gemini-3.8-flash"} {
		if r := Pinned.Models[m]; r.Input <= 0 || r.CacheRead <= 0 || r.Output <= r.Input {
			t.Errorf("%s: %+v", m, r)
		}
	}
	for in, want := range map[string]string{"claude-opus-5-6[1m]": "claude-opus-5-6", "openai/gpt-6.2-sol": "gpt-6.2-sol", "Gemini 4 Neon (High)": "gemini-4-neon", "gemini-4-neon-xhigh": "gemini-4-neon", "gemini-3.8-flash-medium": "gemini-3.8-flash", "claude-haiku-5-5-20260901": "claude-haiku-5-5"} {
		if got := canonical(in); got != want {
			t.Errorf("canonical(%q) = %q, want %q", in, got, want)
		}
	}
}
