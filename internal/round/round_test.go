package round

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func file(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func example(t *testing.T) Round {
	t.Helper()
	r, err := Load([]byte(file(t, "round.json")), []byte(file(t, "config.example.json")))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Any number of nodes works, as long as each set has exactly one.
func TestOneNode(t *testing.T) {
	r, err := Load([]byte(file(t, "round.json")), []byte(`{"nodes":[{"name":"only","sandbox":"vm","gpu":"amd","gpu_total_gib":9,"at_once":3,"sets":["route/1","route/2","route/3","infra/1","infra/2","infra/3"]}]}`))
	if err != nil || len(r.Slots) != 72 || r.Waves() != 24 {
		t.Errorf("%v: %d runs in %d waves", err, len(r.Slots), r.Waves())
	}
}

// The example covers the whole round: 72 runs, three of each combination, and
// every set on one node.
func TestExample(t *testing.T) {
	r := example(t)
	if len(r.Slots) != 72 || r.Waves() != 7 {
		t.Fatalf("%d runs, %d waves", len(r.Slots), r.Waves())
	}
	runs, where, busy := map[string]int{}, map[string]map[string]int{}, map[string]int{}
	for _, s := range r.Slots {
		runs[s.Program.ID+" "+s.Language+" "+s.Model.Short]++
		set := fmt.Sprint(s.Program.ID, s.Language, s.Repeat)
		if where[set] == nil {
			where[set] = map[string]int{}
		}
		where[set][s.On.Name]++
		busy[fmt.Sprint(s.On.Name, " ", s.Wave)]++
		if n := busy[fmt.Sprint(s.On.Name, " ", s.Wave)]; n > s.On.AtOnce {
			t.Errorf("%s runs %d at once, limit %d", s.On.Name, n, s.On.AtOnce)
		}
		busy[fmt.Sprint("first ", s.Model.Short)] += map[bool]int{true: 1}[s.Wave == 1]
	}
	for k, n := range runs {
		if n != 3 {
			t.Errorf("%s: %d runs, want 3", k, n)
		}
	}
	if len(runs) != 24 || len(where) != 18 {
		t.Errorf("%d combinations and %d sets", len(runs), len(where))
	}
	for set, on := range where {
		for _, n := range on {
			if n != 4 {
				t.Errorf("%s is split over nodes: %v", set, on)
			}
		}
	}
	for _, m := range r.Models { // providers limit parallel use
		if n := busy["first "+m.Short]; n < 2 || n > 5 {
			t.Errorf("the first wave has %d %s runs of 12", n, m.Short)
		}
	}
}

func TestBadPlansAreRefused(t *testing.T) {
	for change, want := range map[string]string{
		`"route/2"|"route/1"`:                           "planned twice",
		`"route/2"|"web/2"`:                             "unknown set",
		`"route/2"|"route/4"`:                           "unknown set",
		`"route/3/rust"|"route/3/go"`:                   "not built in go",
		`"route/2"|"infra/3"`:                           "needs micro VMs",
		`"route/1", "route/2"|"route/1"`:                "no node builds route/2/typescript, route/2/rust, route/2/python",
		`"at_once": 6|"at_once": 0`:                     "at least 1",
		`"sandbox": "pod"|"sandbox": "jail"`:            "want vm, container or pod",
		`"name": "laptop"|"name": "server"`:             "its own name",
		`"keep_gib"|"keep_gb"`:                          "unknown field",
		`"kubectl"|"engine"`:                            "cannot unmarshal",
		`"gpu": "nvidia"|"gpu": ""`:                     "needs a GPU",
		`_gib": 6, "at_once": 1|_gib": 6, "at_once": 2`: "at_once must be 1",
		`"gpu": "nvidia"|"gpu": "intel"`:                "want amd, nvidia or shared",
		`_gib": 12, "at|_gib": 11, "at`:                 "4 sessions of route need 12 GiB of graphics memory, and gpu_total_gib is 11",
		`"podman"|"runc"`:                               "want docker or podman",
		`"nodes"|"judges": {"models": ["claude-a", "gpt-b", "gemini-c", "gpt-d"]}, "nodes"`: "at most 3",
		`"nodes"|"judges": {"models": ["llama-a"]}, "nodes"`:                                "no harness for",
	} {
		a, b, _ := strings.Cut(change, "|")
		good := file(t, "config.example.json")
		bad := strings.Replace(good, a, b, 1)
		if bad == good {
			t.Fatalf("the example no longer contains %s", a)
		}
		if _, err := Load([]byte(file(t, "round.json")), []byte(bad)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", change, err)
		}
	}
}

// What a node says beats the program, and that beats the round.
func TestLimits(t *testing.T) {
	r := example(t)
	want := map[string]Limits{
		"infra workstation":     {7, 10, 64, 0},
		"route workstation-gpu": {6, 6, 64, 3},
		"route laptop":          {8, 8, 64, 0}, // graphics use the main memory
	}
	for _, s := range r.Slots {
		k := s.Program.ID + " " + s.On.Name
		if w, ok := want[k]; ok && r.For(s.Program, s.On) != w {
			t.Errorf("%s: %+v, want %+v", k, r.For(s.Program, s.On), w)
		}
	}
	if m := r.Most(r.Nodes[0]); m != want["infra workstation"] {
		t.Errorf("the most a session of the workstation can use: %+v", m)
	}
}

// A lead whose helpers are not listed would be refused its own model.
func TestHelpersAreListed(t *testing.T) {
	bad := strings.Replace(file(t, "round.json"), `"neon": ["gemini-4-neon", `, `"neon": [`, 1)
	if _, err := Load([]byte(bad), []byte(file(t, "config.example.json"))); err == nil || !strings.Contains(err.Error(), "helpers.neon") {
		t.Error(err)
	}
}
