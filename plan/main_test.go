package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func file(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func round(t *testing.T) Round {
	t.Helper()
	r, err := load([]byte(file(t, "round.json")), []byte(file(t, "config.example.json")))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Your own setup must never reach a commit.
func TestLocalConfigIsIgnored(t *testing.T) {
	for _, f := range []string{"config.local.json", "nodes/k3s.local.yaml", "results/runs.csv", ".env"} {
		if err := exec.Command("git", "-C", "..", "check-ignore", "-q", f).Run(); err != nil {
			t.Errorf("%s is not ignored: %v", f, err)
		}
	}
	if out, err := exec.Command("git", "-C", "..", "ls-files", "*.local.*").Output(); err != nil || len(out) > 0 {
		t.Errorf("tracked local files: %s %v", out, err)
	}
}

// Any number of nodes works, as long as each set has exactly one.
func TestOneNode(t *testing.T) {
	r, err := load([]byte(file(t, "round.json")), []byte(`{"nodes":[{"name":"only","sandbox":"vm","at_once":3,"sets":["route/1","route/2","route/3","infra/1","infra/2","infra/3"]}]}`))
	if err != nil || len(r.slots) != 72 || r.Waves() != 24 {
		t.Errorf("%v: %d runs in %d waves", err, len(r.slots), r.Waves())
	}
}

// The example covers the whole round: 72 runs, three of each combination, and
// every set on one node.
func TestExample(t *testing.T) {
	r := round(t)
	if len(r.slots) != 72 || r.Waves() != 6 {
		t.Fatalf("%d runs, %d waves", len(r.slots), r.Waves())
	}
	runs, where, busy := map[string]int{}, map[string]map[string]int{}, map[string]int{}
	for _, s := range r.slots {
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
		if n := busy["first "+m.Short]; n < 3 || n > 6 {
			t.Errorf("the first wave has %d %s runs of 18", n, m.Short)
		}
	}
}

func TestBadPlansAreRefused(t *testing.T) {
	for change, want := range map[string]string{
		`"route/2"|"route/1"`:                "planned twice",
		`"route/2"|"web/2"`:                  "unknown set",
		`"route/2"|"route/4"`:                "unknown set",
		`"route/3/rust"|"route/3/go"`:        "not built in go",
		`"route/2"|"infra/3"`:                "needs micro VMs",
		`"route/1", "route/2"|"route/1"`:     "no node builds route/2/typescript, route/2/rust, route/2/python",
		`"at_once": 6|"at_once": 0`:          "at least 1",
		`"sandbox": "pod"|"sandbox": "jail"`: "want vm, container or pod",
		`"name": "laptop"|"name": "server"`:  "its own name",
		`"keep_gib"|"keep_gb"`:               "unknown field",
	} {
		a, b, _ := strings.Cut(change, "|")
		good := file(t, "config.example.json")
		bad := strings.Replace(good, a, b, 1)
		if bad == good {
			t.Fatalf("the example no longer contains %s", a)
		}
		if _, err := load([]byte(file(t, "round.json")), []byte(bad)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", change, err)
		}
	}
}

func TestShort(t *testing.T) {
	r := round(t)
	vm, small, spare := r.nodes[0], r.nodes[2], r.nodes[4]
	for _, c := range []struct {
		m    Node
		f    free
		want string
	}{
		{vm, free{CPUs: 24, Mem: 56, HDD: 414, VMs: true}, ""},
		{vm, free{CPUs: 24, Mem: 50, HDD: 400}, "virtualization, 6 GiB more memory, 14 GiB more disk"},
		{small, free{CPUs: 12, Mem: 19, HDD: 222}, ""}, // caps add up to 24, but these are containers
		{small, free{CPUs: 12, Mem: 15, HDD: 222}, "4 GiB more memory"},
	} {
		if s := r.short(c.m, c.f); s != c.want {
			t.Errorf("%s with %.0f GiB: %q, want %q", c.m.Name, c.f.Mem, s, c.want)
		}
	}
	if a, b := r.share(vm, 24), r.share(spare, 8); a != .5 || b != 1 {
		t.Errorf("core shares %.2f and %.2f, want 0.50 and 1.00", a, b)
	}
	if f, err := parse("16\n33554432\n1048576\naarch64\nvm\n"); err != nil || f.Mem != 32 || f.HDD != 1 || f.CPUs != 16 || !f.VMs {
		t.Error(f, err)
	}
	if _, err := parse("16\n"); err == nil {
		t.Error("a partial answer was accepted")
	}
}
