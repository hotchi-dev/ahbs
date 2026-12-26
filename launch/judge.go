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
	"maps"
	"os"
	"os/exec"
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
// minutes the judges have, with some left for copying.
type plan struct {
	from          string
	checks, judge time.Duration
}

var (
	drafts  = plan{"draft", 15 * time.Minute, 8 * time.Minute}
	entries = plan{"entry", time.Hour, 20 * time.Minute}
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

// examine lets the checks and then the judges at the archive in the sandbox. It
// returns what they found, also when a part of it failed.
func (s *session) examine(ctx context.Context, p plan) (found []result, said map[string]opinion, err error) {
	err = s.host(ctx, func() (err error) {
		var lines []byte
		if found, lines, err = s.test(ctx, p); err == nil {
			said, err = s.hear(ctx, p, lines)
		}
		return
	})
	return
}

// host runs what judges do. Whatever happens, nobody stays behind.
func (s *session) host(ctx context.Context, work func() error) error {
	if err := os.MkdirAll(s.path("judged"), 0o700); err != nil {
		return err
	}
	err := work()
	_, e := s.ctl(context.WithoutCancel(ctx), "judge?from=")
	return errors.Join(err, e)
}

// enter gives whoever judges next a fresh copy.
func (s *session) enter(ctx context.Context, p plan) error {
	_, err := s.ctl(ctx, "judge?from="+p.from)
	return err
}

func (s *session) keep(p plan, name string, b []byte) error {
	return whole.Write(s.path("judged/"+p.from+"-"+name), b, 0o600)
}

// test runs the organiser's checks and returns what they saw, also as they said it.
func (s *session) test(ctx context.Context, p plan) (found []result, lines []byte, err error) {
	// The entry runs as the same user as its judges and could reach their files. A
	// person looks at every entry that names them.
	if err := s.enter(ctx, p); err != nil {
		return nil, nil, err
	}
	names, err := output(s.asJudge(ctx, "sh", "-c", mentions))
	if err != nil {
		return nil, nil, err
	}
	if err := s.keep(p, "mentions.txt", []byte(names)); err != nil {
		return nil, nil, err
	}
	if names != "" {
		s.say("LOOK AT IT: these files name the judges' own files: %s", strings.Join(strings.Fields(names), " "))
	}
	if names, err = output(s.asJudge(ctx, "sh", "-c", signed)); err != nil {
		return nil, nil, err
	}
	if err := s.keep(p, "signed.txt", []byte(names)); err != nil {
		return nil, nil, err
	}
	if names != "" {
		s.say("these files name a model, which may tell the judges who made it: %s", strings.Join(strings.Fields(names), " "))
	}
	pack, err := packed(s.l.Launch.Judges.Checks, s.Task, "run", "checks/")
	if err == nil && pack == nil && s.l.Launch.Judges.Checks != "" {
		err = fmt.Errorf("%s has no checks for %s", s.l.Launch.Judges.Checks, s.Task)
	}
	if err != nil || pack == nil {
		return nil, nil, err
	}
	if b, err := os.ReadFile(s.path("judged/" + p.from + "-checks.jsonl")); err == nil { // before the launcher was started again
		found, err = readResults(s.path("judged/" + p.from + "-checks.jsonl"))
		return found, b, err
	}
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
	var exit *exec.ExitError
	if e != nil && (!errors.As(e, &exit) || !slices.Contains([]int{124, 137}, exit.ExitCode())) {
		return nil, nil, fmt.Errorf("the checks broke, which says nothing about the %s: %w", p.from, e) // 124 and 137 are timeout's
	}
	if e != nil {
		s.say("the checks ended early: %v", e)
		r := result{Check: "the checks after these", Saw: "not reached in the time there was"}
		b, _ := json.Marshal(r)
		found, lines = append(found, r), append(append(lines, b...), '\n')
	}
	if err := s.keep(p, "checks.jsonl", lines); err != nil {
		return found, lines, err
	}
	// What the checks recorded, for example memory over time.
	if s.asJudge(ctx, "test", "-d", "/judge/home/keep").Run() == nil {
		if err := s.fetch(ctx, s.path("judged/"+p.from+"-kept.tar.gz"), boxBin, "judge", "tar", "-C", "/judge/home", "-cz", "keep"); err != nil {
			s.say("%v", err)
		}
	}
	return found, lines, ctx.Err()
}

// hear asks every judge. Lines is what the checks said.
func (s *session) hear(ctx context.Context, p plan, lines []byte) (map[string]opinion, error) {
	said := map[string]opinion{}
	given, err := packed(s.l.Launch.Judges.Checks, s.Task+"/given", "", "home/given/")
	if err != nil {
		return said, err
	}
	prompt, err := os.ReadFile(filepath.Join(s.l.root, "judge", p.from+".md"))
	if err != nil {
		return said, err
	}
	text := strings.NewReplacer("{{task}}", s.Task, "{{minutes}}", strconv.Itoa(int(p.judge.Minutes()))).Replace(string(prompt))
	models := turned(s.l.Launch.Judges.Models, s.id)
	if p.from == "entry" { // there is time for whoever fails to try again
		models = append(models, models...)
	}
	for _, m := range models {
		if _, done := said[m]; done {
			continue
		}
		var o opinion
		if b, err := os.ReadFile(s.path("judged/" + p.from + "-" + m + ".json")); err == nil && json.Unmarshal(b, &o) == nil && o.check(p.from) == nil {
			said[m] = o // before the launcher was started again
			continue
		}
		if err := s.enter(ctx, p); err != nil {
			return said, err
		}
		if p.from == "entry" { // drafts are advice, and were judged as they are from the first wave on
			names, err := output(s.asJudge(ctx, "sh", "-c", blank))
			if err != nil {
				return said, fmt.Errorf("hide the names of models: %w", err)
			}
			if err := s.keep(p, "blanked.txt", []byte(names)); err != nil {
				return said, err
			}
		}
		if given != nil {
			if err := s.write(ctx, bytes.NewReader(given), boxBin, "judge", "tar", "-x", "-C", "/judge", "-f", "-"); err != nil {
				return said, err
			}
		}
		o, err := s.consult(ctx, m, text, lines, p)
		if err != nil {
			s.say("judge %s: %v", m, err)
			continue
		}
		b, _ := json.MarshalIndent(o, "", "  ")
		if err := s.keep(p, m+".json", b); err != nil {
			return said, err
		}
		if s.beside != "" { // it cost time and tokens, so it outlives this launcher
			if err := whole.Write(filepath.Join(s.beside, p.from+"-"+m+".json"), b, 0o600); err != nil {
				return said, err
			}
		}
		said[m] = o
	}
	return said, nil
}

// turned starts the list somewhere else for each entry, so that those who judge at
// the same time do not all wait for one provider.
func turned(l []string, id string) []string {
	if len(l) == 0 {
		return nil
	}
	n := 0
	for _, c := range id {
		n += int(c)
	}
	n %= len(l)
	return slices.Concat(l[n:], l[:n])
}

// mentions lists the files of an entry that name what belongs to the judges.
const mentions = `cd /judge/project && grep -rIlE '/judge/|opinion\.json|checks\.jsonl' . --exclude-dir=.git --exclude-dir=node_modules --exclude-dir=target --exclude-dir=tasks --exclude-dir=skills --exclude-dir=care --exclude=RULES.md | head -20; true`

// signed lists the files that name one of the models of the round. Its history is gone
// from the copy that judges get.
const signed = `cd /judge/project && grep -rIliwE 'opus|sonnet|haiku|astra|neon|hydrogen|gpt-6[a-z0-9.-]*|gemini-[34][a-z0-9.-]*' . --include='*.md' --include='*.txt' --include='*.json' --include='*.toml' --include='*.html' --exclude-dir=.git --exclude-dir=node_modules --exclude-dir=target --exclude-dir=vendor --exclude-dir=tasks --exclude-dir=skills --exclude-dir=care --exclude=RULES.md | head -20; true`

// blank takes the names of models out of the documents in a judge's copy, and
// starts its history again, which would show them. Code stays as it is: a name in
// it can be data that a test needs. So do Claude Code, Codex and the like, which are
// apps that the infra task is about. It prints the files it changed.
const blank = `cd /judge/project || exit 1
changed=$(find . \( -name .git -o -name node_modules -o -name target -o -name vendor -o -name tasks -o -name skills -o -name care \) -prune -o \
  -type f -name '*.md' ! -name RULES.md -exec sh -c 'for f; do
    sed -E "s/\<(gpt-6|gemini[ -][34])([.-]?[a-z0-9]+)*( flash| neon| hydrogen)?\>/a model/gI
      s/(\<claude[ -])?\<(opus|sonnet|haiku|astra|neon|hydrogen)\>([ -][0-9]+([.-][0-9]+)*\>)?/a model/gI
      s/\<(Sol|Terra|Luna)\>/a model/g" "$f" > /tmp/blank.$$ || exit 1
    cmp -s "$f" /tmp/blank.$$ || { cat /tmp/blank.$$ > "$f" && echo "$f"; } || exit 1
  done; rm -f /tmp/blank.$$' sh {} +) || exit 1
[ -n "$changed" ] || exit 0
echo "$changed"
[ -e .git ] || exit 0
rm -rf .git && git init -q -b main . && git add -A && git -c user.name=Contestant -c user.email=contestant@example.invalid commit -q --allow-empty -m "The entry"`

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
gemini-*)
  mkdir -p ~/.gemini/config
  echo "{\"mcpServers\": {\"browser\": {$browser}}}" > ~/.gemini/config/mcp_config.json
  export GOOGLE_GEMINI_BASE_URL=http://127.0.0.1:8319 GEMINI_API_KEY=none AGY_CLI_DISABLE_AUTO_UPDATE=1
  exec timeout -k 10 "$2" antigravity --no-server --settings '{"modelProvider": "gemini"}' --dangerously-skip-permissions --model "$1" --effort high -p "$(cat ~/prompt.md)" < /dev/null ;;
esac
echo "no harness for $1" >&2
exit 1`

// consult asks one judge. What is in its file when the time is up counts, even
// if the harness was cut off.
func (s *session) consult(ctx context.Context, model, prompt string, checks []byte, p plan) (o opinion, err error) {
	for name, b := range map[string][]byte{"prompt.md": []byte(prompt), "checks.jsonl": checks} {
		if err := s.write(ctx, bytes.NewReader(b), boxBin, "judge", "sh", "-c", "cat > ~/"+name); err != nil {
			return o, err
		}
	}
	said, e := output(s.asJudge(ctx, "bash", "-c", harness, "judge", model, strconv.Itoa(int(p.judge.Seconds()))))
	whole.Write(s.path("judged/"+model+".log"), []byte(said), 0o600)
	b, err := output(s.asJudge(ctx, "sh", "-c", "cat ~/opinion.json"))
	if err != nil {
		return o, errors.Join(errors.New("it left no opinion"), e)
	}
	if err := json.Unmarshal([]byte(b), &o); err != nil {
		return o, fmt.Errorf("its opinion cannot be read: %w", err)
	}
	return o, o.check(p.from)
}

// marks are what a judge gives an entry besides the whole.
var marks = []string{"core", "reliable", "extras", "code", "guide"}

func (o opinion) check(from string) error {
	if len(o.Works)+len(o.Broken)+len(o.Missing)+len(o.Unclear) == 0 {
		return errors.New("its opinion is empty")
	}
	for _, k := range marks {
		if _, ok := o.Scores[k]; !ok && from == "entry" {
			return fmt.Errorf("there is no score for %s", k)
		}
	}
	if o.Score == nil && from == "entry" {
		return errors.New("there is no score")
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

// judge examines what sessions left when they ended, in fresh sandboxes on the
// node that built it. First come the checks, which also measure: one entry at a
// time on a computer, with nothing else beside it. Then the judges, for as many
// entries at once as the node has room for. Started again, it goes on where it was.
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
	slots = slices.DeleteFunc(slots, func(s round.Slot) bool {
		old, _ := filepath.Glob(filepath.Join(l.dir(s.ID), "judged-"+l.stage().from+"-*"))
		if len(old) > 0 && !l.again {
			fmt.Printf("%s is judged already, -again does it once more\n", s.ID)
			return true
		}
		return false
	})
	return passes(ctx, slots, func(s round.Slot) error { return l.checkOne(ctx, s, key) }, func(s round.Slot) error { return l.hearOne(ctx, s, key) })
}

// passes checks every entry of a computer alone, and then has them judged, as
// many at once as each node has places. A computer can be several nodes. What
// could not be checked is not judged either.
func passes(ctx context.Context, slots []round.Slot, check, hear func(round.Slot) error) error {
	computers := map[string][]round.Slot{}
	places := map[string]chan bool{}
	for _, s := range slots {
		computers[s.On.SSH] = append(computers[s.On.SSH], s)
		if places[s.On.Name] == nil {
			places[s.On.Name] = make(chan bool, s.On.AtOnce)
		}
	}
	return each(slices.Collect(maps.Keys(computers)), func(c string) string { return cmp.Or(c, "this computer") }, func(c string) error {
		var bad error
		var checked []round.Slot
		for _, s := range computers[c] {
			if ctx.Err() != nil {
				return errors.Join(bad, ctx.Err())
			}
			if each([]round.Slot{s}, slotName, check) != nil {
				bad = errors.Join(bad, fmt.Errorf("%s could not be checked", s.ID))
				continue
			}
			checked = append(checked, s)
		}
		if len(checked) == 0 {
			return bad
		}
		return errors.Join(bad, each(checked, slotName, func(s round.Slot) error {
			select {
			case places[s.On.Name] <- true:
				defer func() { <-places[s.On.Name] }()
			case <-ctx.Done():
				return ctx.Err()
			}
			return hear(s)
		}))
	})
}

func (l *launcher) stage() plan {
	if l.drafts {
		return drafts
	}
	return entries
}

// checkOne leaves what the checks saw in checked-entry, next to the entry.
func (l *launcher) checkOne(ctx context.Context, slot round.Slot, key string) error {
	to := filepath.Join(l.dir(slot.ID), "checked-"+l.stage().from)
	if _, err := os.Stat(to); err == nil {
		return nil // before it was stopped
	}
	return l.court(ctx, slot, key, func(s *session, p plan) error {
		s.say("the checks look at the %s", p.from)
		var found []result
		if err := s.host(ctx, func() (err error) { found, _, err = s.test(ctx, p); return }); err != nil {
			return err
		}
		s.say("%d checks", len(found))
		return publish(to, s.path("judged"))
	})
}

// hearOne has the judges look at an entry that is checked. Only a complete
// judging gets into the tables.
func (l *launcher) hearOne(ctx context.Context, slot round.Slot, key string) error {
	return l.court(ctx, slot, key, func(s *session, p plan) error {
		saved := l.dir(slot.ID)
		checked := filepath.Join(saved, "checked-"+p.from)
		lines, err := os.ReadFile(filepath.Join(checked, p.from+"-checks.jsonl"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		s.say("the judges look at the %s", p.from)
		s.beside = checked
		for _, m := range l.Launch.Judges.Models { // who had an opinion before it was stopped
			if b, err := os.ReadFile(filepath.Join(checked, p.from+"-"+m+".json")); err == nil {
				if err := s.keep(p, m+".json", b); err != nil {
					return err
				}
			}
		}
		var said map[string]opinion
		err = s.host(ctx, func() (err error) { said, err = s.hear(ctx, p, lines); return })
		if n := len(l.Launch.Judges.Models); err == nil && len(said) < n {
			err = fmt.Errorf("%d of %d judges gave an opinion", len(said), n)
		}
		s.say("%d opinions", len(said))
		name := "judged-" + p.from + "-"
		if err != nil {
			name = "incomplete-" + p.from + "-"
		}
		if e := publish(filepath.Join(saved, name+time.Now().Format("20060102-150405")), checked, s.path("judged")); err != nil || e != nil {
			return errors.Join(err, e) // what the checks saw stays for the next try
		}
		return os.RemoveAll(checked)
	})
}

// publish makes a folder from others. It has its name only once all of it is there,
// so whatever has the name is complete.
func publish(to string, from ...string) error {
	part := filepath.Join(filepath.Dir(to), "part-"+filepath.Base(to))
	if err := os.RemoveAll(part); err != nil {
		return err
	}
	for _, f := range from {
		if err := merge(part, f); err != nil {
			return err
		}
	}
	return os.Rename(part, to)
}

// merge adds the files of a folder to another. The log of requests to the judges'
// models is in both, and stays whole: an entry has no business in it.
func merge(to, from string) error {
	files, err := os.ReadDir(from)
	err = errors.Join(err, os.MkdirAll(to, 0o700))
	for _, f := range files {
		if filepath.Ext(f.Name()) == ".json" {
			os.Remove(filepath.Join(to, f.Name())) // an opinion is in both, and the same
		}
		b, e := os.ReadFile(filepath.Join(from, f.Name()))
		var w *os.File
		if e == nil {
			w, e = os.OpenFile(filepath.Join(to, f.Name()), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		}
		if e == nil {
			_, e = w.Write(b)
			e = errors.Join(e, w.Close())
		}
		err = errors.Join(err, e)
	}
	return err
}

// court is a fresh sandbox with what a session left in it.
func (l *launcher) court(ctx context.Context, slot round.Slot, key string, work func(*session, plan) error) error {
	p := l.stage()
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
	slot.ID = "judge-" + slot.ID
	s, err := l.temporary(ctx, slot, key)
	if err != nil {
		return err
	}
	defer s.lock.Close()
	defer s.remove(context.WithoutCancel(ctx))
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
	return work(s, p)
}
