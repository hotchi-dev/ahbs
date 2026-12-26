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
	"context"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
)

// together lists the nodes of the config that are the same computer: it can be
// there more than once, with different sets and limits.
func together(r round.Round, m round.Node) (out []round.Node) {
	for _, n := range r.Nodes {
		if n.SSH == m.SSH {
			out = append(out, n)
		}
	}
	return
}

// share is the part of the core cap a session still gets when every session on
// the node is busy. Weight speeds by it before comparing nodes.
func share(r round.Round, m round.Node, cores int) float64 {
	want := 0
	for _, n := range together(r, m) {
		want += n.AtOnce * r.Most(n).CPUs
	}
	return min(1, float64(cores)/float64(max(want, 1)))
}

func main() {
	rules := flag.String("round", "round.json", "rules of the round")
	config := flag.String("config", "config.local.json", "your nodes")
	flag.Parse()
	r, err := round.Files(*rules, *config)
	fail(err)
	switch flag.Arg(0) {
	case "":
		w := csv.NewWriter(os.Stdout)
		w.Write([]string{"slot", "machine", "sandbox", "wave", "project", "language", "repeat", "model", "provider", "option", "effort", "cpus", "memory_gib", "disk_gib", "gpu_gib"})
		for _, s := range r.Slots {
			l := r.For(s.Program, s.On)
			w.Write([]string{s.ID, s.On.Name, s.On.Sandbox, strconv.Itoa(s.Wave), s.Program.ID, s.Language, strconv.Itoa(s.Repeat), s.Model.ID, s.Model.Provider, s.Model.Option, s.Model.Effort, strconv.Itoa(l.CPUs), strconv.Itoa(l.MemoryGiB), strconv.Itoa(l.DiskGiB), strconv.Itoa(l.GPUGiB)})
		}
		w.Flush()
		wall := time.Duration(r.Waves()) * (round.Budget + round.Judging + time.Duration(r.Changeover)*time.Minute)
		fmt.Fprintf(os.Stderr, "%d runs, %d agent-hours at most. The %d waves take about %.0f hours if every lead uses its whole budget and the judges of the drafts all their time\n", len(r.Slots), len(r.Slots)*r.Hours, r.Waves(), wall.Hours())
		most := map[string]int{}
		for _, s := range r.Slots {
			most[s.On.SSH]++
		}
		fmt.Fprintf(os.Stderr, "The final judging comes after them. Its checks run alone on a computer, and one computer has %d entries\n", slices.Max(slices.Collect(maps.Values(most))))
	case "check":
		if !check(r) {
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

// short says what a computer lacks for everything planned on it, or "" when it
// all fits.
func short(r round.Round, m round.Node, f free) string {
	memory, disk, vm := 0, keepDisk, false
	for _, n := range together(r, m) {
		l := r.Most(n)
		each := l.MemoryGiB
		if n.Sandbox == "vm" {
			vm = true
		} else {
			each = min(containerGiB, each)
		}
		memory += n.AtOnce*each + n.KeepGiB
		disk += n.AtOnce * l.DiskGiB
	}
	var out []string
	if vm && !f.VMs {
		out = append(out, "virtualization")
	}
	if need := float64(memory); f.Mem < need {
		out = append(out, fmt.Sprintf("%.0f GiB more memory", need-f.Mem))
	}
	if need := float64(disk); f.HDD < need {
		out = append(out, fmt.Sprintf("%.0f GiB more disk", need-f.HDD))
	}
	return strings.Join(out, ", ")
}

func check(r round.Round) bool {
	lines := make([]string, len(r.Nodes))
	ok := make([]bool, len(r.Nodes))
	var wg sync.WaitGroup
	for i, m := range r.Nodes {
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
			if s := short(r, m, f); s != "" {
				verdict = "needs " + s
			} else {
				ok[i] = true
			}
			if len(m.Sets) == 0 {
				verdict += ", spare"
			}
			lines[i] = fmt.Sprintf("%-10s %-7s %2d cores  %5.1f GiB free  %5.0f GiB disk   %2d %-10s core share %.2f   %s", m.Name, f.Arch, f.CPUs, f.Mem, f.HDD,
				m.AtOnce, m.Sandbox+"s", share(r, m, f.CPUs), verdict)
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
