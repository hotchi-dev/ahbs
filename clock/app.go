package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// app is one run of the program being built. While it runs, Memory is what
// its processes hold now. Afterwards it is the peak of the largest process,
// the figure GNU time reports.
type app struct {
	PID     int
	Command string `json:",omitempty"`
	Started time.Time
	Running bool
	Memory  uint64
	CPU     float64 // seconds
	Seconds float64
	Exit    int
}

func (a app) Cores() float64 {
	if a.Seconds <= 0 {
		return 0
	}
	return a.CPU / a.Seconds
}

// app runs a command with its input, output and signals untouched, and
// records what it used. The supplied ./run script starts the program this way.
func (c clock) app(args []string) (int, error) {
	if len(args) == 0 {
		return 2, errors.New("usage: clock app -- COMMAND")
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	a := app{Started: time.Now(), Running: true, Command: strings.Join(args, " ")}
	if len(a.Command) > 200 {
		a.Command = a.Command[:200]
	}
	if err := cmd.Start(); err != nil {
		return 127, err
	}
	a.PID = cmd.Process.Pid
	c.saveApp(a)
	go func() {
		for s := range sig {
			_ = cmd.Process.Signal(s)
		}
	}()
	ended := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		c.watch(a, ended)
	}()
	err := cmd.Wait()
	a.Running, a.Seconds = false, time.Since(a.Started).Seconds()
	close(ended)
	<-watched
	st := cmd.ProcessState
	a.CPU = (st.UserTime() + st.SystemTime()).Seconds()
	if u, ok := st.SysUsage().(*syscall.Rusage); ok {
		a.Memory = uint64(u.Maxrss) << 10
	}
	a.Exit = st.ExitCode()
	if w, ok := st.Sys().(syscall.WaitStatus); ok && w.Signaled() {
		a.Exit = 128 + int(w.Signal())
	}
	c.saveApp(a)
	b, _ := json.Marshal(a)
	c.log("app.jsonl", string(b))
	var x *exec.ExitError
	if err != nil && !errors.As(err, &x) {
		return 1, err
	}
	return a.Exit, nil
}

// watch writes down what the program and its children hold while it runs, first
// many times a second and later every second, so that memory can be set against
// what the program was doing and not only its peak is known.
func (c clock) watch(a app, ended chan struct{}) {
	name := fmt.Sprintf("app-%d-%d.csv", a.Started.Unix(), a.PID)
	if os.MkdirAll(c.path("app"), 0o755) != nil {
		return
	}
	c.log("app/"+name, "seconds,memory_bytes,cpu_seconds")
	for {
		t := time.Since(a.Started)
		if mem, cpu := tree(a.PID); mem > 0 {
			c.log("app/"+name, fmt.Sprintf("%.2f,%d,%.2f", t.Seconds(), mem, cpu))
		}
		wait := time.Second
		if t < 10*time.Second {
			wait = time.Second / 4
		}
		if t < time.Second { // many runs are shorter than that
			wait = time.Second / 20
		}
		if t > time.Hour {
			wait = 10 * time.Second
		}
		select {
		case <-ended:
			return
		case <-time.After(wait):
		}
	}
}

func (c clock) saveApp(a app) {
	b, _ := json.Marshal(a)
	tmp := c.path(fmt.Sprintf("app-%d", os.Getpid()))
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, c.path("app.json"))
	}
}

func (c clock) lastApp(now time.Time) (app, bool) {
	var a app
	b, err := os.ReadFile(c.path("app.json"))
	if err != nil || json.Unmarshal(b, &a) != nil {
		return a, false
	}
	if a.Running {
		a.Seconds = now.Sub(a.Started).Seconds()
		if a.Memory, a.CPU = tree(a.PID); a.Memory == 0 {
			return a, false // it was killed along with its wrapper
		}
	}
	return a, true
}

// tree adds up resident memory and CPU seconds for a process and everything
// below it.
func tree(root int) (mem uint64, cpu float64) {
	type proc struct {
		parent int
		rss    uint64
		ticks  float64
	}
	all := map[int]proc{}
	dirs, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, p := range dirs {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		// The command name is in brackets and may contain spaces.
		_, rest, ok := strings.Cut(string(b[strings.LastIndexByte(string(b), ')')+1:]), " ")
		f := strings.Fields(rest)
		if !ok || len(f) < 22 {
			continue
		}
		pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(p)))
		parent, _ := strconv.Atoi(f[1])
		ticks := 0.0
		for _, i := range []int{11, 12, 13, 14} { // own and reaped children, user and system
			v, _ := strconv.ParseFloat(f[i], 64)
			ticks += v
		}
		all[pid] = proc{parent, number(f[21]) * uint64(os.Getpagesize()), ticks}
	}
	for pid, p := range all {
		for q, n := pid, 0; n < 64; n++ {
			if q == root {
				mem += p.rss
				cpu += p.ticks / 100 // Linux reports these in 1/100 s
				break
			}
			x, ok := all[q]
			if !ok {
				break
			}
			q = x.parent
		}
	}
	return
}
