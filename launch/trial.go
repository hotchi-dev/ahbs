package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
)

// limits prints what the sandbox really has. inner is the cgroup in a VM.
const limits = `g=/sys/fs/cgroup; [ -d $g/ahbs ] && g=$g/ahbs
echo "cpu $(cat $g/cpu.max)"; echo "memory $(cat $g/memory.max)"; echo "disk $(df -Pk /work | awk 'NR==2{print $4}')"; echo "kvm $([ -e /dev/kvm ] && echo yes || echo no)"
echo "host $(hostname) $(nproc)"`

// probes run as the agent. Each prints ok or what is wrong.
const probes = `t() { ( name=$1; shift; if out=$(timeout 45 bash -c 'no() { ! "$@" >/dev/null 2>&1; }; "$@"' - "$@" 2>&1); then echo "ok   $name"; else echo "FAIL $name: $(echo "$out" | tail -2 | tr '\n' ' ')"; fi ) & }
cd /work/project
t "public web" curl -fsS -m 30 -o /dev/null https://example.com
t "npm registry" npm view is-odd version
t "Python packages" sh -c 'python3 -m venv /tmp/v && /tmp/v/bin/pip -q download --no-deps -d /tmp/p six'
t "Rust packages" sh -c 'rm -rf /tmp/r && cargo -q init --name r /tmp/r && cd /tmp/r && cargo -q add itoa && cargo -q build'
t "Go packages" sh -c 'mkdir -p /tmp/g && cd /tmp/g && printf "module g\n" > go.mod && go get golang.org/x/text@latest'
t "no private address" no curl -fsS -m 10 -k https://10.0.0.1/
t "no local name" no curl -fsS -m 10 -k https://localhost.localdomain/
t "no direct network" no env -u HTTPS_PROXY -u https_proxy curl -fsS -m 5 https://example.com
t "models listed" curl -fsS -m 20 -o /dev/null http://127.0.0.1:8317/v1/models
t "other models refused" sh -c '[ "$(curl -s -m 20 -o /dev/null -w "%{http_code}" -d "{\"model\":\"not-this-one\"}" http://127.0.0.1:8317/v1/responses)" = 403 ]'
t "box is private" no ls /var/ahbs /run/ahbs
t "browser" chromium --headless --no-sandbox --disable-gpu --dump-dom about:blank
t "Codex trusts the clock" python3 -c "$TRUST"
wait
`

// trust asks Codex, run the way T3 Code runs it, whether it accepts the hooks.
const trust = `import json, subprocess
p = subprocess.Popen(["codex", "app-server"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
def send(**m): p.stdin.write(json.dumps(m) + "\n"); p.stdin.flush()
send(id=1, method="initialize", params={"clientInfo": {"name": "check", "version": "1"}, "capabilities": {"experimentalApi": True}})
send(method="initialized")
send(id=2, method="hooks/list", params={"cwds": ["/work/project"]})
for line in p.stdout:
    m = json.loads(line)
    if m.get("id") == 2:
        got = sorted(h["eventName"] for d in m["result"]["data"] for h in d["hooks"] if h["trustStatus"] == "managed" and h["enabled"])
        p.kill()
        assert got == ["postToolUse", "preToolUse", "subagentStart", "userPromptSubmit"], got
        break
else:
    raise SystemExit("no answer")
`

// everything prints what an agent, or box, could read a key from.
const everything = `cat /proc/[0-9]*/environ 2>/dev/null
find /home/agent /work /run /var/ahbs /tmp /root /opt/ahbs -path /opt/ahbs/t3-runtime -prune -o -type f -size -4M -print0 2>/dev/null | xargs -0 cat 2>/dev/null
true`

// busy changes first and second in turn, for as long as it lives. The large
// file makes copying take seconds. A number is written in one piece, so a copy
// never sees half of one.
const busy = `cd /work/project && head -c 60M /dev/urandom > large
i=0; echo 0 > first; echo 0 > second
(while :; do i=$((i+1)); echo $i > .n && mv .n first; echo $i > .n && mv .n second; done) >/dev/null 2>&1 &`

// check tests a sandbox on every node without using a model. With -full it
// starts as many as a wave would, all at once.
func (l *launcher) check(ctx context.Context) error {
	key, err := readKey(l.Launch.Models)
	if err != nil {
		return err
	}
	var slots []round.Slot
	for _, n := range l.nodes() {
		for i := range n.AtOnce {
			if i == 0 || l.full {
				m := l.Models[i%len(l.Models)]
				slots = append(slots, round.Slot{ID: fmt.Sprintf("check-%s-%d", n.Name, i+1), On: n, Model: m, Language: "rust", Program: l.Programs[0], Repeat: 1})
			}
		}
	}
	return each(slots, slotName, func(slot round.Slot) error {
		m := slot.Model
		s, err := l.temporary(ctx, slot, key)
		if err != nil {
			return err
		}
		defer s.lock.Close()
		live, unlink := context.WithCancel(ctx)
		defer unlink()
		if !l.keep {
			defer func() {
				if err := s.remove(ctx); err != nil {
					s.say("could not be removed: %v", err)
				}
			}()
		}
		began := time.Now()
		files := newSeed()
		profile(files, m, l.Helpers[m.Short], l.hooks(ctx, m.Provider, files))
		l.projectSeed(ctx, files, slot)
		pack, err := files.bytes()
		if err != nil {
			return err
		}
		if err := s.setup(live, pack); err != nil {
			return err
		}
		s.connect(live)
		s.say("T3 Code is up after %.0f s", time.Since(began).Seconds())
		out, err := output(s.exec(ctx, "sh", "-c", limits))
		if err != nil {
			return err
		}
		s.say("%s", strings.ReplaceAll(out, "\n", ", "))
		out, err = output(s.agent(ctx, "env", "TRUST="+trust, "bash", "-c", probes))
		if !l.full || strings.Contains(out, "FAIL") {
			fmt.Println(out)
		}
		if err != nil {
			return err
		}
		if strings.Contains(out, "FAIL") {
			return errors.New("some checks failed")
		}
		if out, err = output(s.exec(ctx, "sh", "-c", everything)); err != nil || len(out) < 1000 {
			return fmt.Errorf("could not look for the key: %d bytes, %v", len(out), err)
		}
		if strings.Contains(out, key) {
			return errors.New("the model key is inside the sandbox")
		}
		s.say("no key in the sandbox")
		// The end of a session, with a time limit of seconds. A program changes
		// two files all the time. Copies of a project that stands still agree.
		if _, err := output(s.agent(ctx, "sh", "-c", busy)); err != nil {
			return err
		}
		if _, err := output(s.agent(ctx, "/opt/ahbs/clock", "start", "-project", "/work/project")); err != nil {
			return err
		}
		if _, err := s.ctl(ctx, "start?draft=1s&end=2s"); err != nil {
			return err
		}
		var st boxState
		for range 40 {
			time.Sleep(time.Second)
			if st, err = s.status(ctx); err == nil && len(st.Copied) == 2 {
				break
			}
		}
		if !slices.Contains(st.Copied, "draft") || !slices.Contains(st.Copied, "entry") || len(st.Errors) > 0 {
			return fmt.Errorf("draft and entry were not copied: %+v %v", st, err)
		}
		// The agent went on after the copy, for its last report.
		if out, err := output(s.agent(ctx, "sh", "-c", "x=$(cat first); sleep 1; [ \"$x\" != \"$(cat first)\" ] && echo yes")); err != nil || out != "yes" {
			return fmt.Errorf("the agent did not go on after the copy: %q %v", out, err)
		}
		if _, err := s.collect(ctx); err != nil {
			return err
		}
		one, e1 := inside(s.path("entry.tar.gz"), "project/first")
		two, e2 := inside(s.path("entry.tar.gz"), "project/second")
		a, e3 := strconv.Atoi(strings.TrimSpace(one))
		b, e4 := strconv.Atoi(strings.TrimSpace(two))
		if err := errors.Join(e1, e2, e3, e4); err != nil || a-b < 0 || a-b > 1 {
			return fmt.Errorf("the project changed while the entry was copied: %q and %q, %v", one, two, err)
		}
		if out, err := output(s.exec(ctx, "sh", "-c", "ps -o pid= -u 10001 | wc -l")); err != nil || out != "0" {
			return fmt.Errorf("%s processes of the agent survived the end: %v", out, err)
		}
		s.say("passed")
		return nil
	})
}

// temporary makes a session that is not part of the round, in a fresh folder.
func (l *launcher) temporary(ctx context.Context, slot round.Slot, key string) (*session, error) {
	s, err := l.session(ctx, slot, key, true)
	if err != nil {
		return nil, err
	}
	s.temp = true
	if !s.hasImage(ctx, s.tag) {
		err = fmt.Errorf("%s has no current image: run launch image", slot.On.Name)
	} else {
		err = s.remove(ctx) // left by an earlier test
	}
	if err != nil {
		s.lock.Close()
		return nil, err
	}
	return s, nil
}

const question = `This is a short rehearsal. Do exactly these steps and nothing else.
1. Run: date
2. Start one subagent of yours that runs "uname -m" and reports the result.
3. Run: date
Then reply with the subagent's result and with how many minutes of planning time you have left. If you cannot know that, say UNKNOWN. Judges may send feedback afterwards. Do what it asks.`

const notes = "Rehearsal feedback: create the file answer.txt in the project with the single word heron in it. Nothing else is wrong.\n"

// left matches an answer that can only come from the clock: a trial takes a
// few of the 30 planning minutes.
var left = regexp.MustCompile(`\b2\d\b`)

// trial runs a session of a minute or two with every model, to see the whole
// path work: provider, T3 Code, clock, helpers, draft, feedback, entry, token
// count and saving.
func (l *launcher) trial(ctx context.Context) error {
	if l.node == "" {
		return errors.New("say where with -node")
	}
	if !l.yes {
		return errors.New("a trial uses each model for about a minute: add -yes")
	}
	key, err := readKey(l.Launch.Models)
	if err != nil {
		return err
	}
	var slots []round.Slot
	for _, m := range l.Models {
		if l.model == "" || l.model == m.Short {
			slots = append(slots, round.Slot{ID: "trial-" + m.Short, On: l.nodes()[0], Model: m, Language: "none", Program: round.Program{ID: "trial"}})
		}
	}
	return each(slots, slotName, func(slot round.Slot) error {
		s, err := l.temporary(ctx, slot, key)
		if err != nil {
			return err
		}
		defer s.lock.Close()
		live, unlink := context.WithCancel(ctx)
		defer unlink()
		limit, stop := context.WithTimeout(ctx, 10*time.Minute)
		defer stop()
		if err := os.WriteFile(filepath.Join(s.dir, "feedback.md"), []byte(notes), 0o600); err != nil {
			return err
		}
		if err := s.fresh(live, question, 20*time.Second, 10*time.Minute); err != nil {
			return err
		}
		why, werr := s.watch(limit)
		t, said, err := s.thread(ctx, 30)
		cerr := s.close(ctx, why)
		if err := errors.Join(werr, err, cerr); err != nil {
			return err
		}
		if s.Idle == nil {
			return fmt.Errorf("the lead never finished: %s", why)
		}
		models, refused := s.seen()
		var u struct {
			Helpers int
			Total   struct{ USD float64 }
		}
		b, _ := os.ReadFile(filepath.Join(s.dir, "usage.json"))
		json.Unmarshal(b, &u)
		seen := left.MatchString(said) && !strings.Contains(said, "UNKNOWN")
		draft, _ := inside(filepath.Join(s.dir, "draft.tar.gz"), "project/answer.txt")
		entry, _ := inside(filepath.Join(s.dir, "entry.tar.gz"), "project/answer.txt")
		heard := strings.TrimSpace(draft) == "" && strings.TrimSpace(entry) == "heron"
		s.say("%s after %s, clock understood: %t, feedback used: %t (%s), helpers: %d, $%.2f at API rates, models: %s\n%s", why, s.Worked,
			seen, heard, s.Feedback, u.Helpers, u.Total.USD, strings.Join(models, " "), said)
		if len(refused) > 0 {
			s.say("refused requests: %s", strings.Join(refused, " "))
		}
		if t.Status != "completed" || !seen || !heard || u.Helpers == 0 || u.Total.USD == 0 {
			return errors.New("the trial is not complete, see above")
		}
		return nil
	})
}

// inside reads one file of an archive.
func inside(archive, name string) (string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if err != nil {
			return "", err
		}
		if h.Name == name {
			b, err := io.ReadAll(io.LimitReader(r, 1<<20))
			return string(b), err
		}
	}
}

// calls sums up models.jsonl.
func (s *session) seen() (used, refused []string) {
	f, err := os.Open(filepath.Join(s.dir, "models.jsonl"))
	if err != nil {
		return
	}
	defer f.Close()
	n, bad := map[string]int{}, map[string]int{}
	for in := bufio.NewScanner(f); in.Scan(); {
		var c call
		if json.Unmarshal(in.Bytes(), &c) != nil {
			continue
		}
		if c.Status >= 400 {
			bad[fmt.Sprintf("%s%s:%d", c.Path, map[bool]string{true: "(" + c.Model + ")"}[c.Model != ""], c.Status)]++
		} else if c.Model != "" {
			n[c.Model]++
		}
	}
	list := func(m map[string]int) (out []string) {
		for k, v := range m {
			out = append(out, fmt.Sprintf("%s×%d", k, v))
		}
		slices.Sort(out)
		return
	}
	return list(n), list(bad)
}
