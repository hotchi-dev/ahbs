// Command plan lays out an AHBS round over any number of nodes: which model
// runs where, in which wave. A set is one program, language and repeat, built
// by every model on one node, so models are only ever compared under the same
// conditions.
//
// round.json holds the public rules. config.local.json holds your own nodes and
// is ignored by Git.
//
//	plan            print the schedule as CSV
//	plan check      read free cores, memory and disk on every node (changes nothing)
package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Model names the T3 Code provider that runs it and that provider's own name
// for the effort setting.
type Model struct{ ID, Short, Provider, Option, Effort string }

type Program struct {
	ID        string
	Languages []string
	KVM       bool // its sessions start micro VMs
}

// Node is one computer. It runs its sets AtOnce sessions at a time and keeps KeepGiB free for
// whatever else it does. A set is "program/repeat" for all languages, or
// "program/repeat/language". A node without sets is a spare for reruns.
type Node struct {
	Name, SSH, Sandbox string // SSH is empty for the computer running plan
	Disk               string // SSD folder for its sessions, default the home folder
	AtOnce             int    `json:"at_once"`
	KeepGiB            int    `json:"keep_gib"`
	Sets               []string
}

// Round has one cap for every session on every node.
type Round struct {
	Hours      int
	Repeats    int
	Changeover int `json:"changeover_min"`
	CPUs       int
	MemoryGiB  int `json:"memory_gib"`
	DiskGiB    int `json:"disk_gib"` // on an SSD, freed once a run is collected
	Programs   []Program
	Models     []Model
	nodes      []Node
	slots      []Slot
}

type Slot struct {
	ID, Language string
	Program      Program
	Repeat, Wave int // Wave counts from 1 on each node
	Model        Model
	On           Node
}

func strict(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

func load(round, config []byte) (Round, error) {
	var r Round
	if err := strict(round, &r); err != nil {
		return r, fmt.Errorf("round: %w", err)
	}
	var c struct{ Nodes []Node }
	if err := strict(config, &c); err != nil {
		return r, fmt.Errorf("config: %w", err)
	}
	r.nodes = c.Nodes
	var bad []error
	names := map[string]bool{}
	seen := map[string]bool{}
	sets := 0 // over the round, so the model that goes first keeps changing
	for _, m := range r.nodes {
		if m.Name == "" || names[m.Name] {
			bad = append(bad, fmt.Errorf("every node needs its own name, have %q again", m.Name))
		}
		names[m.Name] = true
		if !slices.Contains([]string{"vm", "container", "pod"}, m.Sandbox) {
			bad = append(bad, fmt.Errorf("%s: sandbox %q: want vm, container or pod", m.Name, m.Sandbox))
		}
		if m.AtOnce < 1 {
			bad = append(bad, fmt.Errorf("%s: at_once must be at least 1", m.Name))
			continue
		}
		n := 0
		for _, set := range m.Sets {
			p, repeat, langs, err := r.parse(set)
			if err != nil {
				bad = append(bad, fmt.Errorf("%s: %w", m.Name, err))
				continue
			}
			if p.KVM && m.Sandbox != "vm" {
				bad = append(bad, fmt.Errorf("%s: %s needs micro VMs, which a %s cannot start", m.Name, set, m.Sandbox))
			}
			for i := range langs {
				l := langs[(repeat-1+i)%len(langs)]
				for j := range r.Models {
					q := r.Models[(sets+j)%len(r.Models)]
					id := fmt.Sprintf("%s-%s-%s-%d", p.ID, l, q.Short, repeat)
					if seen[id] {
						bad = append(bad, fmt.Errorf("%s is planned twice", id))
					}
					seen[id] = true
					r.slots = append(r.slots, Slot{id, l, p, repeat, n/m.AtOnce + 1, q, m})
					n++
				}
				sets++
			}
		}
	}
	if want := r.missing(seen); len(want) > 0 {
		bad = append(bad, fmt.Errorf("no node builds %s", strings.Join(want, ", ")))
	}
	return r, errors.Join(bad...)
}

// missing lists the sets of the round that no node has.
func (r Round) missing(seen map[string]bool) (out []string) {
	for _, p := range r.Programs {
		for repeat := 1; repeat <= r.Repeats; repeat++ {
			for _, l := range p.Languages {
				if !seen[fmt.Sprintf("%s-%s-%s-%d", p.ID, l, r.Models[0].Short, repeat)] {
					out = append(out, fmt.Sprintf("%s/%d/%s", p.ID, repeat, l))
				}
			}
		}
	}
	return
}

func (r Round) parse(set string) (p Program, repeat int, langs []string, err error) {
	v := strings.Split(set, "/")
	i := slices.IndexFunc(r.Programs, func(p Program) bool { return p.ID == v[0] })
	if i < 0 || len(v) < 2 || len(v) > 3 {
		return p, 0, nil, fmt.Errorf("unknown set %q", set)
	}
	p = r.Programs[i]
	if repeat, err = strconv.Atoi(v[1]); err != nil || repeat < 1 || repeat > r.Repeats {
		return p, 0, nil, fmt.Errorf("unknown set %q", set)
	}
	if len(v) == 2 {
		return p, repeat, p.Languages, nil
	}
	if !slices.Contains(p.Languages, v[2]) {
		return p, 0, nil, fmt.Errorf("%q: %s is not built in %s", set, p.ID, v[2])
	}
	return p, repeat, v[2:], nil
}

// share is the part of the core cap a session still gets when every session on
// the node is busy. Weight speeds by it before comparing nodes.
func (r Round) share(m Node, cores int) float64 {
	return min(1, float64(cores)/float64(m.AtOnce)/float64(r.CPUs))
}

// Waves is how many runs in a row the busiest node does.
func (r Round) Waves() (n int) {
	for _, s := range r.slots {
		n = max(n, s.Wave)
	}
	return
}

func main() {
	round := flag.String("round", "round.json", "rules of the round")
	config := flag.String("config", "config.local.json", "your nodes")
	flag.Parse()
	rules, err := os.ReadFile(*round)
	fail(err)
	nodes, err := os.ReadFile(*config)
	if errors.Is(err, os.ErrNotExist) {
		err = fmt.Errorf("%w: copy config.example.json to %s and describe your nodes", err, *config)
	}
	fail(err)
	r, err := load(rules, nodes)
	fail(err)
	switch flag.Arg(0) {
	case "":
		w := csv.NewWriter(os.Stdout)
		w.Write([]string{"slot", "machine", "sandbox", "wave", "project", "language", "repeat", "model", "provider", "option", "effort", "cpus", "memory_gib", "disk_gib"})
		for _, s := range r.slots {
			w.Write([]string{s.ID, s.On.Name, s.On.Sandbox, strconv.Itoa(s.Wave), s.Program.ID, s.Language, strconv.Itoa(s.Repeat), s.Model.ID, s.Model.Provider, s.Model.Option, s.Model.Effort, strconv.Itoa(r.CPUs), strconv.Itoa(r.MemoryGiB), strconv.Itoa(r.DiskGiB)})
		}
		w.Flush()
		wall := time.Duration(r.Waves()) * (time.Duration(r.Hours)*time.Hour + time.Duration(r.Changeover)*time.Minute)
		fmt.Fprintf(os.Stderr, "%d runs, %d agent-hours at most, about %.0f hours start to finish if every run uses its full time\n", len(r.slots), len(r.slots)*r.Hours, wall.Hours())
	case "check":
		if !r.check() {
			os.Exit(1)
		}
	default:
		fail(fmt.Errorf("unknown command %q", flag.Arg(0)))
	}
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "plan:", err)
		os.Exit(1)
	}
}

// probe prints cores, available KiB, free disk KiB, architecture and whether
// the node can start VMs, on Linux and macOS.
const probe = `if [ -r /proc/meminfo ]; then nproc; awk '/^MemAvailable/{print $2}' /proc/meminfo; k=$([ -e /dev/kvm ] && echo vm || echo none); else
sysctl -n hw.ncpu; f=$(memory_pressure | awk '/free percentage/{gsub("%","");print $NF}'); echo $(( $(sysctl -n hw.memsize) / 102400 * f )); k=$([ "$(sysctl -n kern.hv_support)" = 1 ] && echo vm || echo none); fi
df -Pk "${AHBS_DISK:-$HOME}" | awk 'NR==2{print $4}'; uname -m; echo $k`

type free struct {
	CPUs     int
	Mem, HDD float64 // GiB
	Arch     string
	VMs      bool
}

func parse(out string) (free, error) {
	v := strings.Fields(out)
	if len(v) != 5 {
		return free{}, fmt.Errorf("unexpected answer %q", out)
	}
	n, e1 := strconv.Atoi(v[0])
	m, e2 := strconv.ParseFloat(v[1], 64)
	d, e3 := strconv.ParseFloat(v[2], 64)
	return free{n, m / (1 << 20), d / (1 << 20), v[3], v[4] == "vm"}, errors.Join(e1, e2, e3)
}

const (
	keepDisk = 30 // GiB that stay free on every node
	// A VM fills its memory with file cache and keeps it, so all of its cap
	// has to exist. A container gives cache back, so 5 GiB each is enough to
	// plan with, and the caps may add up to more than the node has.
	containerGiB = 5
)

// short says what a node lacks for its share, or "" when it fits.
func (r Round) short(m Node, f free) string {
	each := min(containerGiB, r.MemoryGiB)
	var out []string
	if m.Sandbox == "vm" {
		each = r.MemoryGiB
		if !f.VMs {
			out = append(out, "virtualization")
		}
	}
	if need := float64(m.AtOnce*each + m.KeepGiB); f.Mem < need {
		out = append(out, fmt.Sprintf("%.0f GiB more memory", need-f.Mem))
	}
	if need := float64(m.AtOnce*r.DiskGiB + keepDisk); f.HDD < need {
		out = append(out, fmt.Sprintf("%.0f GiB more disk", need-f.HDD))
	}
	return strings.Join(out, ", ")
}

func (r Round) check() bool {
	lines := make([]string, len(r.nodes))
	ok := make([]bool, len(r.nodes))
	var wg sync.WaitGroup
	for i, m := range r.nodes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, stop := context.WithTimeout(context.Background(), 25*time.Second)
			defer stop()
			script := fmt.Sprintf("AHBS_DISK='%s'\n%s", m.Disk, probe)
			cmd := exec.CommandContext(ctx, "sh", "-c", script)
			if m.SSH != "" {
				cmd = exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", m.SSH, "sh -s")
				cmd.Stdin = strings.NewReader(script)
			}
			out, err := cmd.Output()
			f, perr := parse(string(out))
			if err = errors.Join(err, perr); err != nil {
				lines[i] = fmt.Sprintf("%-10s no answer: %v", m.Name, err)
				return
			}
			verdict := "fits"
			if s := r.short(m, f); s != "" {
				verdict = "needs " + s
			} else {
				ok[i] = true
			}
			if len(m.Sets) == 0 {
				verdict += ", spare"
			}
			lines[i] = fmt.Sprintf("%-10s %-7s %2d cores  %5.1f GiB free  %5.0f GiB disk   %2d %-10s core share %.2f   %s", m.Name, f.Arch, f.CPUs, f.Mem, f.HDD,
				m.AtOnce, m.Sandbox+"s", r.share(m, f.CPUs), verdict)
		}()
	}
	wg.Wait()
	all := true
	for i, l := range lines {
		fmt.Println(l)
		all = all && ok[i]
	}
	return all
}
