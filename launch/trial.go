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
echo "graphics $(cat $g/dmem.max 2>/dev/null | tr '\n' ' ')$(ls /dev/dri 2>/dev/null | tr '\n' ' ')"
echo "host $(hostname) $(nproc)"`

// graphics runs where sessions get a graphics card. A drawing in software is
// not enough there.
const graphics = `t "graphics card" sh -c 'vulkaninfo --summary 2>/dev/null | grep -qE "deviceType.*(DISCRETE|INTEGRATED|VIRTUAL)_GPU"'
`

// laboratory runs where sessions start the four machines. It does what the
// hidden checks rely on, and takes about a minute.
const laboratory = `lab() { command lab "$@" || { echo "FAIL lab $*"; exit 1; }; }
gone() { if command lab "$@" >/dev/null 2>&1; then echo "FAIL lab $* should not work"; exit 1; fi; }
( lab up
[ "$(lab run all -- sh -c '. /etc/os-release; echo $ID' | sort | tr -d ' \n')" = "alpine|alpinearch|archcentos|centosubuntu|ubuntu" ] || echo "FAIL the machines are not the four distributions"
lab run centos -- ping -c1 -W3 arch >/dev/null
lab cut centos,alpine ubuntu,arch
gone run centos -- ping -c1 -W2 arch
lab run centos -- ping -c1 -W3 alpine >/dev/null
lab join
lab run centos -- ping -c1 -W3 arch >/dev/null
lab clock arch +3h
[ $(( $(lab run arch -- date +%s) - $(date +%s) )) -gt 10000 ] || echo "FAIL a clock did not move"
lab run ubuntu -- sh -c 'echo kept > /root/kept; sync'
lab kill ubuntu; gone run ubuntu -- true; lab up ubuntu
[ "$(lab run ubuntu -- cat /root/kept)" = kept ] || echo "FAIL a machine lost what was synced"
printf '#!/bin/sh\nhostname > /root/started\n' > /tmp/start.sh
lab copy /tmp/start.sh alpine:/root/start.sh
lab run alpine -- cloud rent /root/start.sh | grep -q 10.77.0.15 || echo "FAIL cloud rent"
lab run arch -- ping -c1 -W3 cloud >/dev/null
[ "$(lab run ubuntu,cloud -- cat /etc/machine-id | sort -u -k3 | wc -l)" = 2 ] || echo "FAIL the rented machine is not one of its own"
[ "$(lab run cloud -- cat /root/started)" = cloud ] || echo "FAIL the start script did not run"
lab run alpine -- cloud return; gone run cloud -- true
echo '{"steps": [{"spawn": {"name": "x", "steps": [{"run": "uname -r"}]}}, {"wait": ["x"]}, {"say": "Done."}]}' > /tmp/s.json
lab copy /tmp/s.json centos:/tmp/s.json
lab run -u dev centos -- agent start -id one -dir /tmp /tmp/s.json >/dev/null
lab verify >/dev/null
lab stop
echo "ok   lab" ) 2>&1
`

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
				slots = append(slots, round.Slot{ID: fmt.Sprintf("check-%s-%d", n.Name, i+1), On: n, Model: m, Language: "rust", Program: l.program(n), Repeat: 1})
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
		l.projectSeed(ctx, files, slot, 1)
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
		test := probes + "wait\n"
		if slot.Program.GPUGiB > 0 {
			test = probes + graphics + "wait\n"
		}
		if slot.Program.KVM {
			test = probes + laboratory + "wait\n"
		}
		out, err = output(s.agent(ctx, "env", "TRUST="+trust, "bash", "-c", test))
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
		// two files all the time. If it had lived on during the copy, they would
		// not agree.
		if _, err := output(s.agent(ctx, "sh", "-c", busy)); err != nil {
			return err
		}
		if _, err := output(s.agent(ctx, "/opt/ahbs/clock", "start", "-project", "/work/project")); err != nil {
			return err
		}
		if _, err := s.ctl(ctx, "start?budget=12s"); err != nil {
			return err
		}
		var st boxState
		if err := s.confirm(1); err != nil {
			return err
		}
		// A waiting lead: what it left running must stand still, and its time too.
		if st, err = s.ctl(ctx, "pause"); err != nil {
			return err
		}
		const now = "cat /work/project/first"
		was, _ := output(s.exec(ctx, "sh", "-c", now))
		time.Sleep(3 * time.Second)
		if is, err := output(s.exec(ctx, "sh", "-c", now)); err != nil || is != was {
			return fmt.Errorf("the project changed while the lead waited: %s and %s, %v", was, is, err)
		}
		if _, err := s.ctl(ctx, "draft"); err != nil {
			return err
		}
		for range 60 {
			if st, err = s.status(ctx); err == nil && len(st.Copied) == 1 {
				break
			}
			time.Sleep(time.Second)
		}
		used := st.Used
		if st, err = s.ctl(ctx, "turn?n=2"); err != nil || st.Used-used > time.Second {
			return fmt.Errorf("waiting was counted as work: %s, then %s, %v", used, st.Used, err)
		}
		if err := s.confirm(2); err != nil {
			return err
		}
		for range 60 {
			time.Sleep(time.Second)
			if st, err = s.status(ctx); err == nil && len(st.Copied) == 2 {
				break
			}
		}
		if !slices.Contains(st.Copied, "draft") || !slices.Contains(st.Copied, "entry") || len(st.Errors) > 0 {
			return fmt.Errorf("draft and entry were not copied: %+v %v", st, err)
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

// program is the first one that the node builds, or could build as a spare.
func (l *launcher) program(n round.Node) round.Program {
	for _, p := range l.Programs {
		if slices.ContainsFunc(n.Sets, func(s string) bool { return strings.HasPrefix(s, p.ID+"/") }) ||
			len(n.Sets) == 0 && (!p.KVM || n.Sandbox == "vm") && (p.GPUGiB == 0 || n.GPU != "") {
			return p
		}
	}
	return round.Program{ID: l.Programs[0].ID}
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
3. With the MCP server "docs", look up the library id of three.js.
4. With the MCP server "browser", open data:text/html,<title>kingfisher</title> and read the title.
5. With the MCP server "code", find where plover is defined, asking for the file main.go. Give the file and line.
Then reply with the results of steps 2 to 5 and with how many minutes are left until your next turn. If something did not work, say UNKNOWN and why. Another message follows. Do what it asks.`

const notes = "Rehearsal feedback: create the file answer.txt in the project with the single word heron in it. Nothing else is wrong.\n"

// left matches an answer that can only come from the clock: a trial takes a
// few of the 30 minutes before the second turn.
var left = regexp.MustCompile(`\b2\d\b`)

// unknown is a step that did not work. "There are no UNKNOWNs" is not one.
var unknown = regexp.MustCompile(`\bUNKNOWN\b`)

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
		// The third turn never ends by itself, to see that it is stopped and that
		// the lead can go on after it.
		s.turns = []turn{{round.Turn{}, question}, {round.Turn{Judged: true}, "Second message.\n\n{{feedback}}"},
			{round.Turn{Max: 40 * time.Second}, "Third message. Run this command and wait until it ends, however long it takes: sleep 1200"},
			{round.Turn{}, "Last message. The sleep is not needed any more, so do not start it again. Put the word osprey into the file last.txt in the project."}}
		s.times.Grace = 5 * time.Second
		if err := s.fresh(live, question, 10*time.Minute); err != nil {
			return err
		}
		why, werr := s.watch(limit)
		_, said, err := s.thread(ctx, 30)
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
		tools := strings.Contains(said, "mrdoob/three.js") && strings.Contains(said, "kingfisher") && strings.Contains(said, "bird.go") && strings.Contains(said, "7")
		// How much of it is free depends on whether a model wrote on meanwhile. That
		// each call was reported does not.
		reports, _ := os.ReadFile(s.path("calls.jsonl"))
		told := strings.Contains(string(reports), `"docs","Begins":false`) && strings.Contains(string(reports), `"browser","Begins":false`)
		var st boxState
		b, _ = os.ReadFile(s.path("state.json"))
		json.Unmarshal(b, &st)
		seen := left.MatchString(said) && !unknown.MatchString(said)
		draft, _ := inside(filepath.Join(s.dir, "draft.tar.gz"), "project/answer.txt")
		entry, _ := inside(filepath.Join(s.dir, "entry.tar.gz"), "project/answer.txt")
		last, _ := inside(filepath.Join(s.dir, "entry.tar.gz"), "project/last.txt")
		heard := strings.TrimSpace(draft) == "" && strings.TrimSpace(entry) == "heron"
		s.say("%s after %s of work and %s free, clock understood: %t, MCP servers used: %t (%s, free), feedback used: %t (%s), stopped at a limit and went on: %t, helpers: %d, $%.2f at API rates, models: %s\n%s", why, s.Worked,
			s.Free, seen, tools, st.Calls.Round(time.Millisecond), heard, s.Feedback, s.Halted == 1 && last != "", u.Helpers, u.Total.USD, strings.Join(models, " "), said)
		if len(refused) > 0 {
			s.say("refused requests: %s", strings.Join(refused, " "))
		}
		if !seen || !heard || !tools || !told || s.Free == "" || s.Halted != 1 || strings.TrimSpace(last) != "osprey" || u.Helpers == 0 || u.Total.USD == 0 {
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
