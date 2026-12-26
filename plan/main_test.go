package main

import (
	"os/exec"
	"testing"

	"github.com/hotchi-dev/ahbs/internal/round"
)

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

func TestShort(t *testing.T) {
	r, err := round.Files("../round.json", "../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	vm, small, spare := r.Nodes[0], r.Nodes[2], r.Nodes[4]
	// The workstation is there twice: 6 VMs of 10 GiB, 4 containers planned with
	// 5, and 8 that stay free. Disk: 10 sessions of 64 and 30 that stay free.
	for _, c := range []struct {
		m    round.Node
		f    free
		want string
	}{
		{vm, free{CPUs: 24, Mem: 88, HDD: 670, VMs: true}, ""},
		{r.Nodes[1], free{CPUs: 24, Mem: 82, HDD: 656}, "virtualization, 6 GiB more memory, 14 GiB more disk"},
		{small, free{CPUs: 12, Mem: 9, HDD: 94}, ""}, // the cap is 6, but this is a container
		{small, free{CPUs: 12, Mem: 5, HDD: 94}, "4 GiB more memory"},
	} {
		if s := short(r, c.m, c.f); s != c.want {
			t.Errorf("%s with %.0f GiB: %q, want %q", c.m.Name, c.f.Mem, s, c.want)
		}
	}
	if a, b := share(r, vm, 33), share(r, spare, 8); a != .5 || b != 1 {
		t.Errorf("core shares %.2f and %.2f, want 0.50 and 1.00", a, b)
	}
	if f, err := parse("16\n33554432\n1048576\naarch64\nvm\n"); err != nil || f.Mem != 32 || f.HDD != 1 || f.CPUs != 16 || !f.VMs {
		t.Error(f, err)
	}
	if _, err := parse("16\n"); err == nil {
		t.Error("a partial answer was accepted")
	}
}
