package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
)

const (
	agentID   = 10001
	agentHome = "home/agent/"
	project   = "work/project/"
)

type seed struct {
	buf  bytes.Buffer
	tw   *tar.Writer
	err  error
	fill *strings.Replacer // for Markdown the agent gets
}

func newSeed() *seed { s := &seed{}; s.tw = tar.NewWriter(&s.buf); return s }

func (s *seed) add(h tar.Header, b []byte) {
	if s.err != nil {
		return
	}
	h.Size, h.ModTime = int64(len(b)), time.Now()
	if s.err = s.tw.WriteHeader(&h); s.err == nil {
		_, s.err = s.tw.Write(b)
	}
}

// file belongs to the agent.
func (s *seed) file(name string, mode int64, b []byte) {
	s.add(tar.Header{Name: name, Mode: mode, Typeflag: tar.TypeReg, Uid: agentID, Gid: agentID}, b)
}

func (s *seed) dir(name string, id int) {
	s.add(tar.Header{Name: name, Mode: 0o755, Typeflag: tar.TypeDir, Uid: id, Gid: id}, nil)
}

func (s *seed) link(name, to string) {
	s.add(tar.Header{Name: name, Linkname: to, Mode: 0o777, Typeflag: tar.TypeSymlink, Uid: agentID, Gid: agentID}, nil)
}

// archive copies committed files only, so nothing private in a working copy
// can reach a session. id is their owner in the sandbox.
func (s *seed) archive(ctx context.Context, repo, ref, prefix string, id int, paths ...string) {
	if s.err != nil {
		return
	}
	c := exec.CommandContext(ctx, "git", append([]string{"-C", repo, "archive", "--format=tar", ref, "--"}, paths...)...)
	var out, errs bytes.Buffer
	c.Stdout, c.Stderr = &out, &errs
	if err := c.Run(); err != nil {
		s.err = fmt.Errorf("git archive %s: %w: %s", repo, err, tail(errs.String(), 300))
		return
	}
	r := tar.NewReader(&out)
	for s.err == nil {
		h, err := r.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			s.err = err
			return
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeSymlink {
			continue
		}
		b, err := io.ReadAll(r)
		if err != nil {
			s.err = err
			return
		}
		if s.fill != nil && id == agentID && strings.HasSuffix(h.Name, ".md") {
			b = []byte(s.fill.Replace(string(b)))
		}
		s.add(tar.Header{Name: path.Join(prefix, h.Name) + map[bool]string{true: "/"}[h.Typeflag == tar.TypeDir], Linkname: h.Linkname,
			Mode: h.Mode &^ 0o022, Typeflag: h.Typeflag, Uid: id, Gid: id}, b)
	}
}

func (s *seed) bytes() ([]byte, error) {
	err := errors.Join(s.err, s.tw.Close())
	return s.buf.Bytes(), err
}

var languages = map[string]string{"typescript": "TypeScript", "rust": "Rust", "python": "Python", "go": "Go"}

// prompts reads the turns as they were when the session was planned.
func (l *launcher) prompts(ctx context.Context, commit string, pace int) (out []turn, err error) {
	for i, t := range round.At(pace).Turns {
		b, err := exec.CommandContext(ctx, "git", "-C", l.root, "show", commit+":care/turns/"+t.File(i+1)).Output()
		if err != nil {
			return nil, fmt.Errorf("the prompt of turn %d, %s, is not in %s: %w", i+1, t.Name, commit, err)
		}
		out = append(out, turn{t, string(b) + shorter(pace)})
	}
	return out, nil
}

// shorter tells a lead that runs at a higher pace what the times in its texts
// mean.
func shorter(pace int) string {
	if pace <= 1 {
		return ""
	}
	t := round.At(pace)
	brief := func(d time.Duration) string {
		text := strings.Replace(d.Round(time.Second).String(), "m0s", "m", 1)
		return strings.Replace(text, "h0m", "h", 1)
	}
	return fmt.Sprintf("\n**This session has a short schedule.** The times in these texts and in RULES.md are divided by %d, and the shortest of them a little less. The budget is %s of work, "+
		"building begins at %s, debugging at %s, and it is stopped after %s. Plan for that: a small core that works, then what fits.\n",
		pace, brief(t.Budget), brief(t.Turns[1].At), brief(t.Turns[2].At), brief(t.Turns[2].Max))
}

// fill puts what differs between sessions into the texts they get.
func (l *launcher) fill(slot round.Slot) *strings.Replacer {
	has := l.For(slot.Program, slot.On)
	gpu, templates := "", ""
	if has.GPUGiB > 0 {
		gpu = fmt.Sprintf(", %d GB of graphics memory", has.GPUGiB)
	} else if slot.Program.GPUGiB > 0 {
		gpu = " (graphics use the same memory)"
	}
	if len(l.Launch.Templates) > 0 {
		templates = "\n- Use the organiser's own templates in `/opt/ahbs/templates`. They are private, so do\n  not publish them."
	}
	return strings.NewReplacer("{{task}}", slot.Program.ID, "{{language}}", languages[slot.Language], "{{templates}}", templates,
		"{{cpus}}", strconv.Itoa(has.CPUs), "{{memory}}", strconv.Itoa(has.MemoryGiB), "{{gpu}}", gpu)
}

// projectSeed is what a contestant starts from. Only the language and the task
// differ between sessions.
func (l *launcher) projectSeed(ctx context.Context, s *seed, slot round.Slot, pace int) {
	guides := []string{"skills/README.md"}
	out, err := exec.CommandContext(ctx, "git", "-C", l.root, "ls-tree", "--name-only", "HEAD", "skills/").Output()
	if err != nil {
		s.err = errors.Join(s.err, err)
		return
	}
	for _, n := range strings.Fields(string(out)) {
		if n != "skills/ahbs" && !slices.Contains(guides, n) { // that one is for the organiser
			guides = append(guides, n)
		}
	}
	task := "tasks/" + slot.Program.ID
	s.dir("work/", agentID)
	s.dir(project, agentID)
	s.archive(ctx, l.root, "HEAD:starter/"+slot.Language, project, agentID)
	s.fill = l.fill(slot)
	s.archive(ctx, l.root, "HEAD", project, agentID, append(guides, "RULES.md", task, "care", ":(exclude)care/turns", ":(exclude)care/START_HERE.md")...)
	start, err := exec.CommandContext(ctx, "git", "-C", l.root, "show", "HEAD:care/START_HERE.md").Output()
	s.err = errors.Join(s.err, err)
	s.file(project+"START_HERE.md", 0o644, []byte(s.fill.Replace(string(start))+shorter(pace)))
	s.file(project+"AGENTS.md", 0o644, nil) // the contestant's own
	s.file(project+"CLAUDE.md", 0o644, []byte("@AGENTS.md\n"))
	for _, d := range []string{".claude", ".agents"} {
		s.dir(project+d+"/", agentID)
		s.link(project+d+"/skills", "../skills")
	}
	s.dir("opt/ahbs/templates/", 0)
	for _, t := range l.Launch.Templates {
		if t.Name == "" || strings.ContainsAny(t.Name, "/.") {
			s.err = errors.Join(s.err, fmt.Errorf("template name %q", t.Name))
			return
		}
		s.archive(ctx, expand(t.From), t.Ref, "opt/ahbs/templates/"+t.Name, 0, t.Paths...)
	}
}

// hooks returns the clock's hook file for a harness that has no folder of its
// own under /etc. The image has the others.
func (l *launcher) hooks(ctx context.Context, provider string, s *seed) []byte {
	if provider != "antigravity" {
		return nil
	}
	c := exec.CommandContext(ctx, "go", "run", "./clock", "config", "antigravity")
	c.Dir = l.root
	out, err := c.Output()
	s.err = errors.Join(s.err, err)
	return out
}

// hookFolder is where T3 Code has Antigravity look for hooks. The lead owns it.
func hookFolder(provider string) string {
	return agentHome + ".t3/userdata/providers/antigravity/" + fmt.Sprintf("%x", sha256.Sum256([]byte(provider))) + "/config/"
}

// profile sets up T3 Code with only the session's own harness. The address
// and key it gets lead nowhere but to box.
func profile(s *seed, m round.Model, allowed []string, hooks []byte) {
	const local = "http://127.0.0.1:8317"
	type o = map[string]any
	off := o{"enabled": false}
	providers := o{}
	for _, d := range []string{"codex", "claudeAgent", "antigravity", "cursor", "opencode", "pi", "kiro", "muse", "fx"} {
		p := o{"driver": d}
		for k, v := range off {
			p[k] = v
		}
		providers[d] = p
	}
	on := o{"driver": m.Provider, "enabled": true}
	js := func(v any) []byte { b, _ := json.MarshalIndent(v, "", "  "); return append(b, '\n') }
	s.dir("home/", 0)
	s.dir(agentHome, agentID)
	s.dir(agentHome+".t3/", agentID)
	s.dir(agentHome+".t3/userdata/", agentID)
	s.file(agentHome+".gitconfig", 0o644, []byte("[user]\n\tname = Contestant\n\temail = contestant@example.invalid\n[init]\n\tdefaultBranch = main\n[advice]\n\tdetachedHead = false\n"))
	switch m.Provider {
	case "claudeAgent":
		on["config"] = o{"binaryPath": "/usr/local/bin/claude", "homePath": "/home/agent/.claude"}
		s.dir(agentHome+".claude/", agentID)
		s.file(agentHome+".claude/settings.json", 0o644, js(o{"env": o{"ANTHROPIC_BASE_URL": local, "ANTHROPIC_AUTH_TOKEN": "none", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1"}}))
	case "codex":
		var custom []o
		for _, id := range allowed {
			custom = append(custom, o{"slug": id, "name": id})
		}
		on["config"] = o{"binaryPath": "/usr/local/bin/codex", "homePath": "/home/agent/.codex", "customModels": custom}
		s.dir(agentHome+".codex/", agentID)
		s.file(agentHome+".codex/config.toml", 0o644, []byte(fmt.Sprintf(`model = %q
model_provider = "ahbs"
check_for_update_on_startup = false

[model_providers.ahbs]
name = "ahbs"
base_url = "%s/v1"
wire_api = "responses"
experimental_bearer_token = "none"

[projects."/work/project"]
trust_level = "trusted"
`, m.ID, local)))
	case "antigravity":
		on["config"] = o{"binaryPath": "/usr/local/bin/antigravity", "authMethod": "gemini-api-key", "apiKey": "none"}
		on["environment"] = []o{{"name": "GOOGLE_GEMINI_BASE_URL", "value": local, "sensitive": false}}
		// T3 Code gives each provider entry a folder named after its hash.
		d := agentHome + ".t3/userdata/"
		for n := range strings.SplitSeq(strings.TrimSuffix(strings.TrimPrefix(hookFolder(m.Provider), d), "/"), "/") {
			d += n + "/"
			s.add(tar.Header{Name: d, Mode: 0o700, Typeflag: tar.TypeDir, Uid: agentID, Gid: agentID}, nil)
		}
		s.file(d+"hooks.json", 0o644, hooks)
	default:
		s.err = errors.Join(s.err, fmt.Errorf("no profile for provider %q", m.Provider))
	}
	providers[m.Provider] = on
	servers := o{}
	for _, x := range round.MCP {
		way := o{"type": "stdio", "command": x.Command, "args": x.Args, "env": []o{}}
		if x.URL != "" {
			way = o{"type": "http", "url": x.URL, "headers": []o{}}
		}
		servers[x.Name] = o{"enabled": true, "transport": way}
	}
	s.file(agentHome+".t3/userdata/settings.json", 0o600, js(o{
		"deviceOnboardingCompleted": true, "promptSuggestionsEnabled": false, "enableProviderUpdateChecks": false, "autoResumeLimitedThreads": true,
		"mcpServers": servers, "disabledAgentMcpServers": []string{"t3-code"}, "agentFeedback": o{"mode": "off"},
		"defaultRuntimeMode": "full-access", "defaultThreadEnvMode": "local", "providerInstances": providers,
		"defaultModelSelection": o{"instanceId": m.Provider, "model": m.ID, "options": []o{{"id": m.Option, "value": m.Effort}}},
	}))
}

// commit makes what the contestant got the first commit of the entry.
const commit = `set -e
cd /work/project
git init -q
git add -A
git commit -qm "The task"
`
