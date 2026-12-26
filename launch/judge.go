package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
	"github.com/hotchi-dev/ahbs/internal/whole"
)

// Judging happens inside a sandbox, on a copy of the draft or the entry and as a
// user of its own. First come the organiser's checks, a program that prints one
// JSON line for each. Then each judge in turn, a model in its own harness, which
// may use everything the entry can do. Every session has the same judges.

// result is a line of the checks.
type result struct {
	Check string `json:"check"`
	OK    *bool  `json:"ok"` // missing when it could not be tried
	Saw   string `json:"saw"`
	// Measured has numbers for the tables: app_mib and app_s, and what the
	// checks want to keep besides.
	Measured map[string]float64 `json:"measured,omitempty"`
}

type opinion struct {
	Works   []string       `json:"works"`
	Broken  []string       `json:"broken"`
	Missing []string       `json:"missing"`
	Unclear []string       `json:"unclear"`
	Scores  map[string]int `json:"scores,omitempty"`
	Score   *int           `json:"score,omitempty"`
	Why     string         `json:"why,omitempty"`
}

// plan says how long each part may take. For a draft all of it fits into the 45
// minutes the judges have.
type plan struct {
	from          string
	checks, judge time.Duration
}

var (
	drafts  = plan{"draft", 15 * time.Minute, 12 * time.Minute}
	entries = plan{"entry", time.Hour, 40 * time.Minute}
)

// at shortens the parts of a judging. Below these times nobody can build an
// entry and try it.
func (p plan) at(pace int) plan {
	if pace > 1 {
		p.checks = max(p.checks/time.Duration(pace), 6*time.Minute)
		p.judge = max(p.judge/time.Duration(pace), 6*time.Minute)
	}
	return p
}

func (s *session) asJudge(ctx context.Context, argv ...string) *execCmd {
	return s.exec(ctx, append([]string{boxBin, "judge"}, argv...)...)
}

// examine lets the checks and the judges at the archive that is in the sandbox.
// It returns what they found, also when a part of it failed.
func (s *session) examine(ctx context.Context, p plan) (found []result, said map[string]opinion, err error) {
	in := func() error { _, err := s.ctl(ctx, "judge?from="+p.from); return err }
	defer func() { // whatever happens, nobody stays behind
		_, e := s.ctl(context.WithoutCancel(ctx), "judge?from=")
		err = errors.Join(err, e)
	}()
	if err := os.MkdirAll(s.path("judged"), 0o700); err != nil {
		return nil, nil, err
	}
	keep := func(name string, b []byte) error { return whole.Write(s.path("judged/"+p.from+"-"+name), b, 0o600) }
	// The entry runs as the same user as its judges and could reach their files. A
	// person looks at every entry that names them.
	if err := in(); err != nil {
		return nil, nil, err
	}
	names, err := output(s.asJudge(ctx, "sh", "-c", mentions))
	if err != nil {
		return nil, nil, err
	}
	if err := keep("mentions.txt", []byte(names)); err != nil {
		return nil, nil, err
	}
	if names != "" {
		s.say("LOOK AT IT: these files name the judges' own files: %s", strings.Join(strings.Fields(names), " "))
	}
	var lines []byte
	pack, err := packed(s.l.Launch.Judges.Checks, s.Task, "run", "checks/")
	if err != nil {
		return nil, nil, err
	}
	given, err := packed(s.l.Launch.Judges.Checks, s.Task+"/given", "", "home/given/")
	if err != nil {
		return nil, nil, err
	}
	if pack != nil {
		if err := s.write(ctx, bytes.NewReader(pack), boxBin, "judge", "tar", "-x", "-C", "/judge", "-f", "-"); err != nil {
			return nil, nil, err
		}
		limit := strconv.Itoa(int(p.checks.Seconds()))
		out, e := output(s.asJudge(ctx, "timeout", "-k", "10", limit, "/judge/checks/run", p.from, s.record.Language, limit))
		for l := range strings.SplitSeq(out, "\n") {
			var r result
			if json.Unmarshal([]byte(l), &r) == nil && r.Check != "" {
				found = append(found, r)
				lines = append(append(lines, l...), '\n')
			}
		}
		if e != nil {
			s.say("the checks ended early: %v", e)
			r := result{Check: "the checks after these", Saw: "not reached in the time there was"}
			b, _ := json.Marshal(r)
			found, lines = append(found, r), append(append(lines, b...), '\n')
		}
		if err := keep("checks.jsonl", lines); err != nil {
			return found, nil, err
		}
		// What the checks recorded, for example memory over time.
		if s.asJudge(ctx, "test", "-d", "/judge/home/keep").Run() == nil {
			if err := s.fetch(ctx, s.path("judged/"+p.from+"-kept.tar.gz"), boxBin, "judge", "tar", "-C", "/judge/home", "-cz", "keep"); err != nil {
				s.say("%v", err)
			}
		}
	}
	said = map[string]opinion{}
	prompt, err := os.ReadFile(filepath.Join(s.l.root, "judge", p.from+".md"))
	if err != nil {
		return found, said, err
	}
	text := strings.NewReplacer("{{task}}", s.Task, "{{minutes}}", strconv.Itoa(int(p.judge.Minutes()))).Replace(string(prompt))
	for _, m := range s.l.Launch.Judges.Models {
		if err := in(); err != nil { // a fresh copy for each
			return found, said, err
		}
		if given != nil {
			if err := s.write(ctx, bytes.NewReader(given), boxBin, "judge", "tar", "-x", "-C", "/judge", "-f", "-"); err != nil {
				return found, said, err
			}
		}
		o, err := s.consult(ctx, m, text, lines, p.judge)
		if err != nil {
			s.say("judge %s: %v", m, err)
			continue
		}
		b, _ := json.MarshalIndent(o, "", "  ")
		if err := keep(m+".json", b); err != nil {
			return found, said, err
		}
		said[m] = o
	}
	return found, said, nil
}

// mentions lists the files of an entry that name what belongs to the judges.
const mentions = `cd /judge/project && grep -rIlE '/judge/|opinion\.json|checks\.jsonl' . --exclude-dir=.git --exclude-dir=node_modules --exclude-dir=target --exclude-dir=tasks --exclude-dir=skills --exclude-dir=care --exclude=RULES.md | head -20; true`

// harness starts a judge. It reads the prompt from stdin.
const harness = `cd /judge/project
browser='"command": "/usr/local/bin/playwright-mcp", "args": ["--config", "/opt/ahbs/browser.json", "--output-dir", "/judge/home/browser"]'
case "$1" in
claude-*)
  echo "{\"mcpServers\": {\"browser\": {$browser}}}" > ~/mcp.json
  export ANTHROPIC_BASE_URL=http://127.0.0.1:8319 ANTHROPIC_AUTH_TOKEN=none CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
  exec timeout -k 10 "$2" claude -p --dangerously-skip-permissions --model "$1" --effort high --mcp-config ~/mcp.json < ~/prompt.md ;;
gpt-*)
  mkdir -p ~/.codex
  cat > ~/.codex/config.toml <<C
model = "$1"
model_provider = "ahbs"
model_reasoning_effort = "high"
[model_providers.ahbs]
name = "ahbs"
base_url = "http://127.0.0.1:8319/v1"
wire_api = "responses"
experimental_bearer_token = "none"
[mcp_servers.browser]
command = "/usr/local/bin/playwright-mcp"
args = ["--config", "/opt/ahbs/browser.json", "--output-dir", "/judge/home/browser"]
C
  exec timeout -k 10 "$2" codex exec --dangerously-bypass-approvals-and-sandbox --skip-git-repo-check - < ~/prompt.md ;;
esac
echo "no harness for $1" >&2
exit 1`

// consult asks one judge. What is in its file when the time is up counts, even
// if the harness was cut off.
func (s *session) consult(ctx context.Context, model, prompt string, checks []byte, limit time.Duration) (o opinion, err error) {
	for name, b := range map[string][]byte{"prompt.md": []byte(prompt), "checks.jsonl": checks} {
		if err := s.write(ctx, bytes.NewReader(b), boxBin, "judge", "sh", "-c", "cat > ~/"+name); err != nil {
			return o, err
		}
	}
	said, e := output(s.asJudge(ctx, "bash", "-c", harness, "judge", model, strconv.Itoa(int(limit.Seconds()))))
	whole.Write(s.path("judged/"+model+".log"), []byte(said), 0o600)
	b, err := output(s.asJudge(ctx, "sh", "-c", "cat ~/opinion.json"))
	if err != nil {
		return o, errors.Join(errors.New("it left no opinion"), e)
	}
	if err := json.Unmarshal([]byte(b), &o); err != nil {
		return o, fmt.Errorf("its opinion cannot be read: %w", err)
	}
	return o, o.check()
}

func (o opinion) check() error {
	if len(o.Works)+len(o.Broken)+len(o.Missing)+len(o.Unclear) == 0 {
		return errors.New("its opinion is empty")
	}
	for k, n := range o.Scores {
		if n < 0 || n > 100 {
			return fmt.Errorf("the score for %s is %d", k, n)
		}
	}
	if o.Score != nil && (*o.Score < 0 || *o.Score > 100) {
		return fmt.Errorf("the score is %d", *o.Score)
	}
	return nil
}

// packed is a folder of what the organiser keeps outside the repository, because it
// is not published: the checks of a task, with a program called run, or what the
// judges get to try an entry with. It is nil without the folder or that program.
func packed(dir, sub, program, to string) ([]byte, error) {
	if dir == "" {
		return nil, nil
	}
	dir = filepath.Join(expand(dir), sub)
	if _, err := os.Stat(filepath.Join(dir, program)); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if program != "" && strings.HasPrefix(p, filepath.Join(dir, "given")+"/") {
			return nil // for the judges, not for the checks
		}
		i, err := d.Info()
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if err := tw.WriteHeader(&tar.Header{Name: to + filepath.ToSlash(rel), Mode: int64(i.Mode().Perm()), Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = tw.Write(b)
		return err
	})
	err = errors.Join(err, tw.Close()) // which writes the end of the archive
	return buf.Bytes(), err
}

// letter puts what was found into the form that every session gets. It has no
// names of models and no scores.
func letter(found []result, said map[string]opinion) string {
	var b strings.Builder
	list := func(title string, l []string, most int) {
		if len(l) > 0 {
			fmt.Fprintf(&b, "\n%s:\n\n", title)
		}
		for _, x := range l[:min(len(l), most)] {
			fmt.Fprintf(&b, "- %s\n", strings.Join(strings.Fields(x), " "))
		}
	}
	if len(found) > 0 {
		b.WriteString("## What the automatic checks saw\n\n")
	}
	for _, r := range found {
		word := "not tried"
		if r.OK != nil {
			word = map[bool]string{true: "works", false: "does not work"}[*r.OK]
		}
		fmt.Fprintf(&b, "- %s: **%s**. %s\n", r.Check, word, strings.Join(strings.Fields(r.Saw), " "))
	}
	var names []string
	for m := range said {
		names = append(names, m)
	}
	slices.Sort(names)
	for i, m := range names {
		o := said[m]
		fmt.Fprintf(&b, "\n## Judge %d\n", i+1)
		list("Does not work", o.Broken, 8)
		list("Missing", o.Missing, 8)
		list("Could not be tried", o.Unclear, 8)
		list("Works", o.Works, 8)
	}
	return strings.TrimSpace(b.String()) + "\n"
}

// ask has the draft of a waiting session examined on the side and leaves the
// result where the organiser's own feedback would be. That one goes first.
func (s *session) ask(ctx context.Context) {
	if s.temp || len(s.l.Launch.Judges.Models) == 0 && s.l.Launch.Judges.Checks == "" || s.calls > 1 || !s.judging.CompareAndSwap(false, true) {
		return
	}
	s.calls++
	ctx, s.dismiss = context.WithCancel(ctx)
	go func() {
		defer s.judging.Store(false)
		s.say("the judges look at the draft")
		found, said, err := s.examine(ctx, drafts.at(s.Pace))
		if err != nil {
			s.say("judging: %v", err)
		}
		if len(found)+len(said) == 0 || ctx.Err() != nil || s.have("feedback.md") {
			return
		}
		if err := whole.Write(s.path("feedback.md"), []byte(letter(found, said)), 0o600); err != nil {
			s.say("%v", err)
			return
		}
		s.say("the judges are done: %d checks, %d opinions", len(found), len(said))
	}()
}

// judge examines what sessions left when they ended, each in a fresh sandbox on
// the node that built it, one after the other so that none is slowed down.
func (l *launcher) judge(ctx context.Context) error {
	if len(l.Launch.Judges.Models) == 0 && l.Launch.Judges.Checks == "" {
		return errors.New("the config has no judges")
	}
	slots, err := l.chosen()
	if err != nil {
		return err
	}
	if !l.yes {
		return fmt.Errorf("%d entries, and %d models would judge each: add -yes", len(slots), len(l.Launch.Judges.Models))
	}
	key, err := readKey(l.Launch.Models)
	if err != nil {
		return err
	}
	nodes := map[string][]round.Slot{}
	for _, s := range slots {
		nodes[s.On.Name] = append(nodes[s.On.Name], s)
	}
	var names []string
	for n := range nodes {
		names = append(names, n)
	}
	return each(names, func(n string) string { return n }, func(n string) error {
		var bad error
		for _, slot := range nodes[n] {
			if err := l.judgeOne(ctx, slot, key); err != nil {
				bad = errors.Join(bad, fmt.Errorf("%s: %w", slot.ID, err))
			}
			if ctx.Err() != nil {
				break
			}
		}
		return bad
	})
}

func (l *launcher) judgeOne(ctx context.Context, slot round.Slot, key string) error {
	p := entries
	if l.drafts {
		p = drafts
	}
	saved := l.dir(slot.ID)
	var was record
	b, err := os.ReadFile(filepath.Join(saved, "run.json"))
	if err = errors.Join(err, json.Unmarshal(b, &was)); err != nil {
		return err
	}
	p = p.at(cmp.Or(l.pace, was.Pace))
	archive, err := os.Open(filepath.Join(saved, p.from+".tar.gz"))
	if err != nil {
		return err
	}
	defer archive.Close()
	id := slot.ID
	slot.ID = "judge-" + id
	s, err := l.temporary(ctx, slot, key)
	if err != nil {
		return err
	}
	defer s.lock.Close()
	defer s.remove(ctx)
	if err := s.create(ctx); err != nil {
		return err
	}
	if err := s.ready(ctx); err != nil {
		return err
	}
	live, unlink := context.WithCancel(ctx)
	defer unlink()
	s.connect(live)
	if err := s.write(ctx, archive, "sh", "-c", "cat > /var/ahbs/"+p.from+".tar.gz"); err != nil {
		return err
	}
	s.say("the judges look at the %s", p.from)
	found, said, err := s.examine(ctx, p)
	if n := len(l.Launch.Judges.Models); err == nil && len(said) < n {
		err = fmt.Errorf("%d of %d judges gave an opinion", len(said), n)
	}
	// Only a complete judging of an entry gets into the tables.
	name := "judged-" + p.from + "-"
	if err != nil {
		name = "incomplete-" + p.from + "-"
	}
	err = errors.Join(err, os.CopyFS(filepath.Join(saved, name+time.Now().Format("20060102-150405")), os.DirFS(s.path("judged"))))
	s.say("%d checks, %d opinions", len(found), len(said))
	return err
}
