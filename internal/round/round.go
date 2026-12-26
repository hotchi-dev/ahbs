// Package round reads the rules of a round and your nodes, and lays out which
// model runs where, in which wave. A set is one program, language and repeat,
// built by every model on one node, so models are only ever compared under the
// same conditions.
package round

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Model names the T3 Code provider that runs it and that provider's own name
// for the effort setting.
type Model struct{ ID, Short, Provider, Option, Effort string }

type Program struct {
	ID        string
	Languages []string
	KVM       bool // its sessions start micro VMs
	Limits         // what differs from the round
}

// Limits are what one session may use. Zero means: as the round says.
type Limits struct {
	CPUs      int
	MemoryGiB int `json:"memory_gib"`
	DiskGiB   int `json:"disk_gib"` // on an SSD, freed once a run is collected
	GPUGiB    int `json:"gpu_gib"`  // graphics memory, none by default
}

// over lets the limits in b replace those in a.
func (a Limits) over(b Limits) Limits {
	pick := func(x, y int) int {
		if y != 0 {
			return y
		}
		return x
	}
	return Limits{pick(a.CPUs, b.CPUs), pick(a.MemoryGiB, b.MemoryGiB), pick(a.DiskGiB, b.DiskGiB), pick(a.GPUGiB, b.GPUGiB)}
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
	Engine             string   // docker (default), podman, or colima on a Mac
	Kubectl            []string // for pods: the command that reaches the cluster
	KubeNode           string   `json:"kube_node"` // for pods: default Name
	GPU                string   // amd or nvidia, or shared when it uses the main memory
	GPUTotal           int      `json:"gpu_total_gib"` // graphics memory the sessions may use together
	Limits             Limits   // for every session here, whatever its program
}

// Launch is what the launcher needs besides the nodes. It stays on the
// computer that runs it.
type Launch struct {
	Models    Endpoint
	DenyHosts []string   `json:"deny_hosts"` // web hosts sessions may not reach
	Templates []Template // private files every session may read
	Judges    Judges
}

// Judges are the same for every session. Models judge one after the other.
// Checks is a folder with one folder for each task.
type Judges struct {
	Models []string
	Checks string
}

// Endpoint speaks the Anthropic, OpenAI and Gemini APIs. KeyFile holds the key
// as plain text, or as JSON with an apiKey field.
type Endpoint struct {
	URL     string
	KeyFile string `json:"key_file"`
}

// Template copies Paths of a Git checkout at Ref to /opt/ahbs/templates/Name.
type Template struct {
	Name, From, Ref string
	Paths           []string
}

// Round has one cap for every session on every node.
type Round struct {
	Hours      int
	Repeats    int
	Changeover int `json:"changeover_min"`
	Limits         // of a session, unless its program or node says otherwise
	Programs   []Program
	Models     []Model
	Helpers    map[string][]string // models each lead may use, itself included
	Nodes      []Node              `json:"-"`
	Slots      []Slot              `json:"-"`
	Launch     Launch              `json:"-"`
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

// Load joins the public rules with your own nodes and lays out the schedule.
func Load(round, config []byte) (Round, error) {
	var r Round
	if err := strict(round, &r); err != nil {
		return r, fmt.Errorf("round: %w", err)
	}
	var c struct {
		Nodes []Node
		Launch
	}
	if err := strict(config, &c); err != nil {
		return r, fmt.Errorf("config: %w", err)
	}
	r.Nodes, r.Launch = c.Nodes, c.Launch
	var bad []error
	names := map[string]bool{}
	seen := map[string]bool{}
	sets := 0 // over the round, so the model that goes first keeps changing
	for _, m := range r.Nodes {
		if m.Name == "" || names[m.Name] {
			bad = append(bad, fmt.Errorf("every node needs its own name, have %q again", m.Name))
		}
		names[m.Name] = true
		if !slices.Contains([]string{"vm", "container", "pod"}, m.Sandbox) {
			bad = append(bad, fmt.Errorf("%s: sandbox %q: want vm, container or pod", m.Name, m.Sandbox))
		}
		if !slices.Contains([]string{"", "docker", "podman", "colima"}, m.Engine) || m.Engine == "colima" && m.Sandbox != "vm" {
			bad = append(bad, fmt.Errorf("%s: engine %q: want docker or podman, or colima for VMs on a Mac", m.Name, m.Engine))
		}
		if !slices.Contains([]string{"", "amd", "nvidia", "shared"}, m.GPU) {
			bad = append(bad, fmt.Errorf("%s: gpu %q: want amd, nvidia or shared", m.Name, m.GPU))
		}
		if m.Sandbox == "pod" && len(m.Kubectl) == 0 {
			bad = append(bad, fmt.Errorf("%s: pods need kubectl, the command that reaches the cluster", m.Name))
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
			if p.GPUGiB > 0 && m.GPU == "" {
				bad = append(bad, fmt.Errorf("%s: %s needs a GPU, which this node does not have", m.Name, set))
			}
			if l := r.For(p, m); l.GPUGiB*m.AtOnce > m.GPUTotal && l.GPUGiB > 0 && m.GPU != "" {
				bad = append(bad, fmt.Errorf("%s: %d sessions of %s need %d GiB of graphics memory, and gpu_total_gib is %d", m.Name, m.AtOnce, p.ID, l.GPUGiB*m.AtOnce, m.GPUTotal))
			}
			if p.GPUGiB > 0 && m.GPU == "nvidia" && m.AtOnce > 1 {
				bad = append(bad, fmt.Errorf("%s: nothing can limit how much of an NVIDIA card a session uses, so at_once must be 1", m.Name))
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
					r.Slots = append(r.Slots, Slot{id, l, p, repeat, n/m.AtOnce + 1, q, m})
					n++
				}
				sets++
			}
		}
	}
	if n := len(r.Launch.Judges.Models); n > MostJudges {
		bad = append(bad, fmt.Errorf("judges: %d models do not fit into the %s there are for a draft, at most %d", n, Judging, MostJudges))
	}
	for _, m := range r.Launch.Judges.Models {
		if !slices.ContainsFunc([]string{"claude-", "gpt-", "gemini-"}, func(p string) bool { return strings.HasPrefix(m, p) }) {
			bad = append(bad, fmt.Errorf("judges: no harness for %q", m))
		}
	}
	for _, m := range r.Models {
		if !slices.Contains(r.Helpers[m.Short], m.ID) {
			bad = append(bad, fmt.Errorf("round: helpers.%s must list %s and its helpers", m.Short, m.ID))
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

// Files reads the two files the tools take.
func Files(rules, config string) (Round, error) {
	a, err := os.ReadFile(rules)
	if err != nil {
		return Round{}, err
	}
	b, err := os.ReadFile(config)
	if errors.Is(err, os.ErrNotExist) {
		err = fmt.Errorf("%w: copy config.example.json to %s and describe your nodes", err, config)
	}
	if err != nil {
		return Round{}, err
	}
	return Load(a, b)
}

// For returns the limits of a program's sessions on a node.
func (r Round) For(p Program, n Node) Limits {
	l := r.Limits.over(p.Limits).over(n.Limits)
	if n.GPU == "shared" { // the main memory is the graphics memory
		l.GPUGiB = 0
	}
	return l
}

// Most returns the largest limits among the sessions planned for a node, or
// among all it could run if it is a spare.
func (r Round) Most(n Node) (l Limits) {
	for _, p := range r.Programs {
		if len(n.Sets) > 0 && !slices.ContainsFunc(n.Sets, func(s string) bool { return strings.HasPrefix(s, p.ID+"/") }) ||
			p.KVM && n.Sandbox != "vm" || p.GPUGiB > 0 && n.GPU == "" {
			continue
		}
		x := r.For(p, n)
		l = Limits{max(l.CPUs, x.CPUs), max(l.MemoryGiB, x.MemoryGiB), max(l.DiskGiB, x.DiskGiB), max(l.GPUGiB, x.GPUGiB)}
	}
	return
}

// Waves is how many runs in a row the busiest node does.
func (r Round) Waves() (n int) {
	for _, s := range r.Slots {
		n = max(n, s.Wave)
	}
	return
}
