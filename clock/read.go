package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
)

// reading is the container's state. Memory excludes file cache the kernel can
// drop. Cores is -1 when the cgroup files are missing.
type reading struct {
	Cores, CoreCap                float64
	Memory, MemoryPeak, MemoryCap uint64
}

func (c clock) fields(name string) map[string]string {
	b, _ := os.ReadFile(filepath.Join(c.cgroup, name))
	m := map[string]string{}
	for l := range strings.SplitSeq(string(b), "\n") {
		switch f := strings.Fields(l); len(f) {
		case 1:
			m[""] = f[0]
		case 2:
			m[f[0]] = f[1]
		}
	}
	return m
}

func number(s string) uint64 {
	v, _ := strconv.ParseUint(s, 10, 64) // "max" and missing files read as 0
	return v
}

func (c clock) read(s *state, now time.Time) reading {
	r := reading{Cores: -1}
	if used := number(c.fields("cpu.stat")["usage_usec"]); used > 0 {
		from, at := s.CPUUsec, s.CPUAt
		if at.IsZero() || used < from || now.Sub(at) < 200*time.Millisecond {
			from, at = used, now
			time.Sleep(200 * time.Millisecond)
			used, now = number(c.fields("cpu.stat")["usage_usec"]), c.now()
		}
		if gap := now.Sub(at).Seconds(); gap > 0 {
			r.Cores = float64(used-from) / 1e6 / gap
		}
		s.CPUUsec, s.CPUAt = used, now
	}
	for q, p := range c.fields("cpu.max") { // "300000 100000"
		if a, b := number(q), number(p); a > 0 && b > 0 {
			r.CoreCap = float64(a) / float64(b)
		}
	}
	r.Memory = number(c.fields("memory.current")[""])
	r.Memory -= min(r.Memory, number(c.fields("memory.stat")["inactive_file"]))
	r.MemoryPeak, r.MemoryCap = number(c.fields("memory.peak")[""]), number(c.fields("memory.max")[""])
	return r
}

func binary(b uint64) string {
	if b < 1<<30 {
		return fmt.Sprintf("%d MiB", (b+1<<19)>>20)
	}
	return strings.Replace(fmt.Sprintf("%.1f GiB", float64(b)/(1<<30)), ".0 ", " ", 1)
}

func comma(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func kb(b int64) string {
	if b >= 1e6 || b <= -1e6 {
		return fmt.Sprintf("%.1f MB", float64(b)/1e6)
	}
	return fmt.Sprintf("%.0f KB", float64(b)/1e3)
}

func signed(n int64) string {
	if n < 0 {
		return comma(n)
	}
	return "+" + comma(n)
}

func signedKB(n int64) string {
	if n < 0 {
		return kb(n)
	}
	return "+" + kb(n)
}

// short prints token counts: 940, 18k, 1.2M.
func short(n int64) string {
	switch {
	case n >= 1e6:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1e3:
		return fmt.Sprintf("%.0fk", float64(n)/1e3)
	}
	return strconv.FormatInt(n, 10)
}

func percent(a, b int64) int64 {
	if b == 0 {
		return 0
	}
	return (100*a + b/2) / b
}

func brief(sec float64) string {
	if sec < 60 {
		return fmt.Sprintf("%.1fs", sec)
	}
	return span(time.Duration(sec * float64(time.Second)))
}

// code maps a file ending to its language. The rules limit how much
// of an entry may be in a second language, so each is counted.
var code = func() map[string]string {
	m := map[string]string{}
	for lang, ext := range map[string]string{"go": ".go", "rust": ".rs", "python": ".py", "typescript": ".ts .tsx .mts .cts", "javascript": ".js .jsx .mjs .cjs",
		"java": ".java", "c": ".c .h .cc .cpp .hpp", "sql": ".sql", "shell": ".sh", "web": ".css .html .vue .svelte"} {
		for _, e := range strings.Fields(ext) {
			m[e] = lang
		}
	}
	return m
}()

// size is the codebase as git sees it: tracked files plus new ones that are
// not ignored. Lines counts non-blank lines of source files only, without
// bundled libraries.
type size struct {
	Lines, Bytes int64
	Tests        int64            // of the lines, those in files that hold only tests
	Languages    map[string]int64 `json:",omitempty"`
}

// shares lists the languages above 1%, largest first.
func (m size) shares() string {
	var names []string
	for l, n := range m.Languages {
		if percent(n, m.Lines) >= 1 {
			names = append(names, l)
		}
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(m.Languages[b], m.Languages[a]), cmp.Compare(a, b))
	})
	for i, l := range names {
		names[i] = fmt.Sprintf("%s %d%%", l, percent(m.Languages[l], m.Lines))
	}
	return strings.Join(names, ", ")
}

// tests tells by its name whether a file holds tests.
var tests = regexp.MustCompile(`(?i)(^|/)(tests?|spec|__tests__|e2e|benches|testdata|fixtures)/|[._-](test|tests|spec)\.[a-z]+$|(^|/)(test_[^/]*|tests?|conftest)\.[a-z]+$`)

// bundled are folders with other people's code that an entry carries along.
var bundled = regexp.MustCompile(`(^|/)(vendor|third_party|third-party|node_modules|site-packages|\.cargo)/`)

func measure(root string) (size, error) {
	m := size{Languages: map[string]int64{}}
	out, err := exec.Command("git", "-c", "core.fsmonitor=false", "-C", root, "ls-files", "-co", "--exclude-standard", "-z").Output()
	if err != nil {
		return m, fmt.Errorf("%s is not a git repository: %w", root, err)
	}
	seen := map[string]bool{}
	for name := range strings.SplitSeq(string(out), "\x00") {
		path := filepath.Join(root, name)
		i, err := os.Lstat(path)
		if name == "" || seen[name] || err != nil || !i.Mode().IsRegular() {
			continue // deleted files stay listed until they are staged
		}
		seen[name] = true
		m.Bytes += i.Size()
		lang := code[filepath.Ext(name)]
		if bundled.MatchString(name) || lang == "" || i.Size() > 2<<20 {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for l := range bytes.SplitSeq(b, []byte("\n")) {
			if len(bytes.TrimSpace(l)) > 0 {
				m.Lines++
				m.Languages[lang]++
				if tests.MatchString(name) {
					m.Tests++
				}
			}
		}
	}
	return m, nil
}

// config prints the hook file for a harness. bin is the clock's path inside
// the sandbox. Claude Code and Codex read theirs from a folder only root can
// change. T3 Code runs Codex as a server, which skips hooks from the user's own
// folder unless a person has approved them.
func config(harness, bin string) ([]byte, error) {
	run := map[string]any{"type": "command", "command": bin + " hook " + harness, "timeout": 10}
	all := []any{map[string]any{"hooks": []any{run}}}
	calls := []any{map[string]any{"matcher": "mcp__.*", "hooks": []any{run}}} // to MCP servers
	var v any
	switch harness {
	case "claude": // /etc/claude-code/managed-settings.json
		var only []any
		for _, s := range round.MCP {
			only = append(only, map[string]string{"serverName": s.Name})
		}
		v = map[string]any{"allowedMcpServers": only, "attribution": map[string]string{"commit": "", "pr": ""}, "hooks": map[string]any{"UserPromptSubmit": all, "PostToolBatch": all, "SubagentStart": all, "PreToolUse": all,
			"PostToolUse": calls, "PostToolUseFailure": calls}}
	case "codex": // /etc/codex/requirements.toml
		out := fmt.Sprintf("[hooks]\nmanaged_dir = %q\n", filepath.Dir(bin))
		for _, e := range []string{"UserPromptSubmit", "PostToolUse", "SubagentStart", "PreToolUse"} {
			out += fmt.Sprintf("\n[[hooks.%s]]\n[[hooks.%[1]s.hooks]]\ntype = \"command\"\ncommand = %q\ntimeout = 10\n", e, bin+" hook codex")
		}
		for _, s := range round.MCP { // no others are started
			if s.URL != "" {
				out += fmt.Sprintf("\n[mcp_servers.%s]\nidentity = { url = %q }\n", s.Name, s.URL)
			} else {
				out += fmt.Sprintf("\n[mcp_servers.%s]\nidentity = { command = %q }\n", s.Name, s.Command)
			}
		}
		return []byte(out), nil
	case "antigravity": // hooks.json in the config folder T3 Code gives it
		v = map[string]any{"ahbs-clock": map[string]any{"PreInvocation": []any{run},
			"PreToolUse":  []any{map[string]any{"matcher": ".*", "hooks": []any{run}}},
			"PostToolUse": []any{map[string]any{"matcher": ".*", "hooks": []any{run}}}}}
	default:
		return nil, fmt.Errorf("unknown harness %q: want claude, codex or antigravity", harness)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	return append(b, '\n'), err
}
