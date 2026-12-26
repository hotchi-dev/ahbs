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
	buf bytes.Buffer
	tw  *tar.Writer
	err error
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
		s.add(tar.Header{Name: path.Join(prefix, h.Name) + map[bool]string{true: "/"}[h.Typeflag == tar.TypeDir], Linkname: h.Linkname,
			Mode: h.Mode &^ 0o022, Typeflag: h.Typeflag, Uid: id, Gid: id}, b)
	}
}

func (s *seed) bytes() ([]byte, error) {
	err := errors.Join(s.err, s.tw.Close())
	return s.buf.Bytes(), err
}

var languages = map[string]string{"typescript": "TypeScript", "rust": "Rust", "python": "Python", "go": "Go"}

const assignment = `# Your assignment

Build [%[1]s](%[2]s) in **%[3]s**, in this repository. [RULES.md](RULES.md) has
the rules, the time limit and what is judged. You lead the work, alone or with
your own subagents.

- Nobody can answer questions during the run. Decide, and write down what you
  assumed.
- Add your program next to these files. Leave RULES.md, tasks/ and skills/ as
  they are. The guides in skills/ are there to help.
- Commit as you go. What is in this folder at the time limit is your entry.
- Write a ./run script that starts the program with
  ` + "`/opt/ahbs/clock app -- COMMAND`" + `, which measures its memory and CPU.
- A line with the time and your budget appears on every turn. After the first
  2 hours your draft is copied, and the judges' feedback follows. Until then
  keep going, and use the rest of the time to act on it.
- You are not root. /opt/ahbs/versions.txt lists the installed tools. Package
  managers and downloads work over HTTPS. Nothing else on the network does.
%[4]s
End with a short report, before the time is up: what works, how you checked it
and what is missing.
`

const prompt = "Read AGENTS.md and complete the assignment."

// projectSeed is what a contestant starts from. Only the language and the task
// differ between sessions.
func (l *launcher) projectSeed(ctx context.Context, s *seed, slot round.Slot) {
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
	s.archive(ctx, l.root, "HEAD", project, agentID, append(guides, "RULES.md", task)...)
	note := ""
	if len(l.Launch.Templates) > 0 {
		note = "- The organiser's own templates are in /opt/ahbs/templates. Use what helps.\n  They are private, so do not publish them.\n"
	}
	text := fmt.Sprintf(assignment, "the "+slot.Program.ID+" task", task+"/README.md", languages[slot.Language], note)
	s.file(project+"AGENTS.md", 0o644, []byte(text))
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
		for _, n := range []string{"providers", "antigravity", fmt.Sprintf("%x", sha256.Sum256([]byte(m.Provider))), "config"} {
			d += n + "/"
			s.add(tar.Header{Name: d, Mode: 0o700, Typeflag: tar.TypeDir, Uid: agentID, Gid: agentID}, nil)
		}
		s.file(d+"hooks.json", 0o644, hooks)
	default:
		s.err = errors.Join(s.err, fmt.Errorf("no profile for provider %q", m.Provider))
	}
	providers[m.Provider] = on
	s.file(agentHome+".t3/userdata/settings.json", 0o600, js(o{
		"deviceOnboardingCompleted": true, "promptSuggestionsEnabled": false, "enableProviderUpdateChecks": false, "autoResumeLimitedThreads": true,
		"defaultRuntimeMode": "full-access", "defaultThreadEnvMode": "local", "providerInstances": providers,
		"defaultModelSelection": o{"instanceId": m.Provider, "model": m.ID, "options": []o{{"id": m.Option, "value": m.Effort}}},
	}))
}

// commit makes the assignment the first commit of the entry.
const commit = `set -e
cd /work/project
git init -q
git add -A
git commit -qm "The assignment"
`
