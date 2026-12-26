package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
	"github.com/hotchi-dev/ahbs/internal/whole"
)

// host runs commands on a node.
type host struct {
	round.Node
	l *launcher
}

func quote(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}

// over runs argv on another computer. A login over SSH often lacks the
// folders Homebrew and others install to.
func over(ctx context.Context, ssh string, argv []string) *exec.Cmd {
	c := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=4", ssh,
		"PATH=$PATH:/opt/homebrew/bin:/usr/local/bin; exec "+quote(argv))
	c.WaitDelay = 5 * time.Second
	return c
}

func (h host) command(ctx context.Context, argv ...string) *exec.Cmd {
	if h.SSH != "" {
		return over(ctx, h.SSH, argv)
	}
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.WaitDelay = 5 * time.Second
	return c
}

// capped keeps the first part of what a command says. Commands in a sandbox can
// say as much as they like, and every session shares this computer's memory.
type capped struct {
	bytes.Buffer
	left int
}

func (c *capped) Write(b []byte) (int, error) {
	if len(b) > c.left {
		return 0, errors.New("the answer is too long")
	}
	c.left -= len(b)
	return c.Buffer.Write(b)
}

const longestAnswer = 64 << 20

func output(c *exec.Cmd) (string, error) {
	out, errs := capped{left: longestAnswer}, capped{left: 1 << 20}
	c.Stdout, c.Stderr = &out, &errs
	err := c.Run()
	if err != nil {
		err = fmt.Errorf("%w: %s", err, tail(errs.String()+out.String(), 600))
	}
	return strings.TrimSpace(out.String()), err
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = "…" + s[len(s)-n:]
	}
	return s
}

var locks sync.Map

// lock holds a named lock until the returned function runs.
func lock(name string) func() {
	m, _ := locks.LoadOrStore(name, new(sync.Mutex))
	m.(*sync.Mutex).Lock()
	return m.(*sync.Mutex).Unlock
}

type tagged struct{ arch, tag string }

func (h host) arch(ctx context.Context) (string, error) {
	out, err := output(h.command(ctx, "uname", "-m"))
	switch out {
	case "x86_64":
		return "amd64", err
	case "aarch64", "arm64":
		return "arm64", err
	}
	return "", errors.Join(err, fmt.Errorf("no sandbox image for %q", out))
}

// tag names the image this node needs right now.
func (h host) tag(ctx context.Context) (string, error) {
	defer lock("tag " + h.Name)()
	if v, ok := locks.Load("tag of " + h.Name); ok {
		return v.(tagged).tag, nil
	}
	arch, err := h.arch(ctx)
	if err != nil {
		return "", err
	}
	_, tag, _, err := h.l.buildContext(ctx, arch)
	if err == nil {
		locks.Store("tag of "+h.Name, tagged{arch, tag})
	}
	return tag, err
}

func (h host) engine() string {
	if h.Engine == "" {
		return "docker"
	}
	return h.Engine
}

func (h host) colima() bool { return h.Engine == "colima" }
func (h host) vm() bool     { return h.Sandbox == "vm" && !h.colima() }

// place is where a session or a base disk lives: a folder on the node's SSD
// when the config names one, else a volume of the container engine.
func (h host) place(name string) string {
	if h.Disk != "" {
		return h.Disk + "/ahbs/" + name
	}
	return name
}

// makePlace creates a session's folder or volume with the launcher's mark.
func (h host) makePlace(ctx context.Context, name string, sub ...string) error {
	me := h.l.owner
	if h.Disk == "" {
		_, err := output(h.command(ctx, h.engine(), "volume", "create", "--label", "ahbs.owner="+me, h.place(name)))
		return err
	}
	_, err := h.sh(ctx, `d=$1; me=$2; shift 2
mkdir -p "$(dirname "$d")" && mkdir "$d" && echo "$me" > "$d/owner" || exit 1
for s in "$@"; do mkdir "$d/$s" || exit 1; done`, append([]string{h.place(name), me}, sub...)...)
	return err
}

// placeOwner says whether a place exists and whose it is. Mounting it to find
// out would create it.
func (h host) placeOwner(ctx context.Context, name string) (there bool, owner string, err error) {
	p := h.place(name)
	if h.Disk != "" {
		out, err := h.sh(ctx, `[ -e "$1" ] || exit 0; echo there; cat "$1/owner" 2>/dev/null; true`, p)
		found, owner, _ := strings.Cut(out, "\n")
		return found != "", mark(owner), err
	}
	out, err := output(h.command(ctx, h.engine(), "volume", "ls", "-q"))
	if err != nil || !row(out, p) {
		return false, "", err
	}
	owner, err = output(h.command(ctx, h.engine(), "volume", "inspect", "--format", `{{index .Labels "ahbs.owner"}}`, p))
	return true, mark(owner), err
}

// ownPlace makes sure of a place that stays, such as a base disk. One that is
// there already must be this launcher's.
func (h host) ownPlace(ctx context.Context, name string) error {
	there, owner, err := h.placeOwner(ctx, name)
	switch {
	case err != nil:
		return err
	case !there:
		if err := h.makePlace(ctx, name); err != nil {
			return err
		}
		if _, owner, err = h.placeOwner(ctx, name); err != nil || owner == h.l.owner {
			return err // two may have made the same volume at once
		}
		fallthrough
	case owner != h.l.owner:
		return fmt.Errorf("%s has a place %s that this launcher did not make", h.Name, h.place(name))
	}
	return nil
}

// dropPlace deletes a session's folder. Its files belong to users that exist
// only inside the containers.
func (h host) dropPlace(ctx context.Context, name, tag string) error {
	_, err := output(h.command(ctx, h.engine(), "run", "--rm", "--network", "none", "-v", h.Disk+"/ahbs:/d", "--entrypoint", "rm", h.anyImage(tag), "-rf", "/d/"+name))
	return err
}

func (h host) anyImage(tag string) string {
	if h.vm() {
		return repo + "vmhost:" + tag
	}
	return repo + "sandbox:" + tag
}

const macImages = "$HOME/.cache/ahbs"

func (h host) hasImage(ctx context.Context, tag string) bool {
	ok := func(argv ...string) bool { return h.command(ctx, argv...).Run() == nil }
	switch {
	case h.colima():
		return ok("sh", "-c", "test -f "+macImages+"/"+tag+".tar")
	case h.vm():
		there, _, err := h.placeOwner(ctx, h.l.named("base-"+tag))
		return err == nil && there && ok(h.engine(), "image", "inspect", repo+"vmhost:"+tag) &&
			ok(h.engine(), "run", "--rm", "--network", "none", "-v", h.place(h.l.named("base-"+tag))+":/base:ro", "--entrypoint", "test", repo+"vmhost:"+tag, "-f", "/base/root.qcow2")
	case h.Sandbox == "pod":
		out, err := output(h.command(ctx, "k3s", "ctr", "images", "ls", "-q", "name=="+repo+"sandbox:"+tag))
		return err == nil && out != ""
	}
	return ok(h.engine(), "image", "inspect", repo+"sandbox:"+tag)
}

// putImage builds where the architecture matches, preferring this computer,
// and copies the result to the node.
func (h host) putImage(ctx context.Context, tag string) error {
	v, _ := locks.Load("tag of " + h.Name)
	arch := v.(tagged).arch
	if h.colima() {
		return h.putMacImage(ctx, tag, arch)
	}
	here := host{round.Node{Name: "here"}, h.l}
	if a, err := here.arch(ctx); err != nil || a != arch {
		return fmt.Errorf("build the %s image on a computer of that kind: run launch there", arch)
	}
	targets := []string{"sandbox"}
	if h.vm() {
		targets = []string{"vm", "vmhost"}
	}
	for _, t := range targets {
		if err := h.l.build(ctx, here, []string{"docker"}, t, tag, arch); err != nil {
			return err
		}
		save := here.command(ctx, "docker", "save", repo+t+":"+tag)
		switch {
		case h.Sandbox == "pod":
			if err := send(save, h.command(ctx, "k3s", "ctr", "images", "import", "-")); err != nil {
				return err
			}
		case h.SSH != "" || h.engine() != "docker":
			if err := send(save, h.command(ctx, h.engine(), "load")); err != nil {
				return err
			}
		}
	}
	if !h.vm() {
		return nil
	}
	if err := h.ownPlace(ctx, h.l.named("base-"+tag)); err != nil {
		return err
	}
	id, err := output(h.command(ctx, h.engine(), "create", "--entrypoint", "true", repo+"vm:"+tag))
	if err != nil {
		return err
	}
	defer h.command(ctx, h.engine(), "rm", id).Run()
	return send(h.command(ctx, h.engine(), "export", id), h.command(ctx, h.engine(), "run", "--rm", "-i", "--network", "none",
		"-v", h.place(h.l.named("base-"+tag))+":/base", "--entrypoint", "vm-disk", repo+"vmhost:"+tag, strconv.Itoa(h.l.DiskGiB)+"G"))
}

// colimaStart makes a new VM and leaves the Mac's current Docker context
// alone.
func (h host) colimaStart(ctx context.Context, profile string, l round.Limits, graphics bool) error {
	p := h.colimaPart(profile)
	if err := free(ctx, h.Name, []part{p}); err != nil {
		return err
	}
	argv := []string{"colima", "start", profile, "--activate=false", "--runtime", "docker", "--mount", "none",
		"--cpu", strconv.Itoa(l.CPUs), "--memory", strconv.Itoa(l.MemoryGiB), "--disk", strconv.Itoa(l.DiskGiB)}
	if graphics { // only this kind of VM gets the card, and it knows no other type of mount
		argv = append(argv, "--vm-type", "krunkit", "--mount-type", "sshfs")
	} else {
		argv = append(argv, "--vm-type", "vz")
	}
	_, err := output(h.command(ctx, argv...))
	if err == nil {
		_, err = h.sh(ctx, `echo "$2" > "$HOME/.colima/_lima/colima-$1/ahbs-owner"`, profile, h.l.owner)
	}
	if err != nil { // the name is this launcher's alone and was free a moment ago
		err = errors.Join(err, p.drop(context.WithoutCancel(ctx), profile))
	}
	return err
}

func (h host) putMacImage(ctx context.Context, tag, arch string) error {
	profile := h.l.named("build")
	builder := []part{h.colimaPart(profile)}
	if err := h.drop(ctx, builder); err != nil { // left by a build that was cut off
		return err
	}
	if err := h.colimaStart(ctx, profile, h.l.For(round.Program{}, h.Node), false); err != nil {
		return err
	}
	defer func() { h.drop(context.WithoutCancel(ctx), builder) }()
	docker := []string{"docker", "--context", "colima-" + profile}
	if err := h.l.build(ctx, h, docker, "sandbox", tag, arch); err != nil {
		return err
	}
	_, err := output(h.command(ctx, "sh", "-c", "mkdir -p "+macImages+" && cd "+macImages+" && docker --context colima-"+profile+" save -o "+tag+".part "+repo+"sandbox:"+tag+" && mv "+tag+".part "+tag+".tar"))
	return err
}

// sandbox is one session's machine.
type sandbox struct {
	host
	id, tag string
	limits  round.Limits
	lab     string // the tag of the lab's machines, for sessions that need them
}

func (s sandbox) name() string { return s.l.named(s.id) }

// docker is the engine command for this sandbox.
func (s sandbox) docker(args ...string) []string {
	if s.colima() {
		return append([]string{"docker", "--context", "colima-" + s.name()}, args...)
	}
	return append([]string{s.engine()}, args...)
}

func (s sandbox) kubectl(ctx context.Context, args ...string) *exec.Cmd {
	argv := append(append([]string{}, s.Kubectl...), "-n", "ahbs")
	if argv[0] == "ssh" && len(argv) > 2 { // everything after the host goes through its shell
		return over(ctx, argv[1], append(argv[2:], args...))
	}
	argv = append(argv, args...)
	return exec.CommandContext(ctx, argv[0], argv[1:]...)
}

// exec prepares a command that runs as root inside the sandbox.
func (s sandbox) exec(ctx context.Context, argv ...string) *exec.Cmd {
	switch {
	case s.Sandbox == "pod":
		return s.kubectl(ctx, append([]string{"exec", "-i", s.name(), "--"}, argv...)...)
	case s.vm():
		return s.command(ctx, s.docker("exec", "-i", s.name(), "vm-ssh", quote(argv))...)
	}
	return s.command(ctx, s.docker(append([]string{"exec", "-i", s.name()}, argv...)...)...)
}

const boxBin = "/opt/ahbs/box"

// agent prepares a command that runs as the agent.
func (s sandbox) agent(ctx context.Context, argv ...string) *exec.Cmd {
	return s.exec(ctx, append([]string{boxBin, "as"}, argv...)...)
}

// caps are the only privileges box needs to run things as another user.
const caps = "CHOWN,DAC_OVERRIDE,FOWNER,KILL,SETGID,SETUID"

func (s sandbox) create(ctx context.Context) error {
	if err := free(ctx, s.Name, s.parts()); err != nil {
		return err
	}
	r, me := s.limits, s.l.owner
	var err error
	run := []string{"run", "-d", "--name", s.name(), "--label", "ahbs=" + s.id, "--label", "ahbs.owner=" + me, "--pull", "never", "--network", "none", "--cap-drop", "ALL", "--security-opt", "no-new-privileges"}
	switch {
	case s.Sandbox == "pod":
		c := s.kubectl(ctx, "create", "-f", "-")
		c.Stdin = bytes.NewReader(s.pod(me))
		_, err = output(c)
		return err
	case s.vm():
		if err := s.makePlace(ctx, s.name()); err != nil {
			return err
		}
		run = append(run, "--device", "/dev/kvm", "-e", "CPUS="+strconv.Itoa(r.CPUs), "-e", "MEMORY_MIB="+strconv.Itoa(r.MemoryGiB*1024),
			"-v", s.place(s.l.named("base-"+s.tag))+":/base:ro", "-v", s.place(s.name())+":/session")
		if s.lab != "" {
			run = append(run, "-v", s.place(s.l.named("lab-"+s.lab))+":/lab:ro")
		}
		run = append(run, repo+"vmhost:"+s.tag)
		_, err = output(s.command(ctx, s.docker(run...)...))
		return err
	}
	memory := r.MemoryGiB * 1024
	if s.colima() {
		if err := s.colimaStart(ctx, s.name(), s.limits, s.GPU == "shared"); err != nil {
			return err
		}
		if _, err := output(s.command(ctx, "sh", "-c", "docker --context colima-"+s.name()+" load -i "+macImages+"/"+s.tag+".tar")); err != nil {
			return err
		}
		memory -= 512 // the VM itself needs some of its share
	} else if s.Disk != "" {
		if err := s.makePlace(ctx, s.name(), "work", "home", "tmp"); err != nil {
			return err
		}
		for _, m := range []string{"work:/work", "home:/home/agent", "tmp:/tmp"} {
			run = append(run, "-v", s.place(s.name())+"/"+m)
		}
	}
	for c := range strings.SplitSeq(caps, ",") {
		run = append(run, "--cap-add", c)
	}
	mem := strconv.Itoa(memory) + "m"
	if s.GPU == "shared" {
		run = append(run, "--device", "/dev/dri")
	}
	if r.GPUGiB > 0 {
		switch s.GPU {
		case "amd":
			run = append(run, "--device", "/dev/dri")
		case "nvidia":
			more, err := s.nvidia(ctx)
			if err != nil {
				return err
			}
			run = append(run, more...)
		}
	}
	run = append(run, "--cpus", strconv.Itoa(r.CPUs), "--memory", mem, "--memory-swap", mem, "--pids-limit", "8192", "--shm-size", "1g", "-e", "AHBS_WEB=pipe", repo+"sandbox:"+s.tag)
	if _, err = output(s.command(ctx, s.docker(run...)...)); err == nil && r.GPUGiB > 0 && s.GPU == "amd" {
		err = s.capGraphics(ctx)
	}
	return err
}

// nvidia hands the driver's own files to a container. NVIDIA's toolkit does the
// same, but needs root on the node.
func (s sandbox) nvidia(ctx context.Context) (args []string, err error) {
	const script = `v=$(nvidia-smi --query-gpu=driver_version --format=csv,noheader | head -1) && [ -n "$v" ] || exit 1
for f in /usr/lib/x86_64-linux-gnu/lib*nvidia*.so.$v /usr/share/vulkan/icd.d/nvidia_icd.json /usr/share/glvnd/egl_vendor.d/10_nvidia.json \
  /dev/nvidia[0-9]* /dev/nvidiactl /dev/nvidia-modeset /dev/nvidia-uvm /dev/dri/renderD*; do [ -e "$f" ] && echo "$f"; done; true`
	out, err := output(s.command(ctx, "sh", "-c", script))
	if err != nil {
		return nil, fmt.Errorf("the NVIDIA driver on %s: %w", s.Node.Name, err)
	}
	for f := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(f, "/dev/") {
			args = append(args, "--device", f)
		} else {
			args = append(args, "-v", f+":"+f+":ro")
		}
	}
	return args, nil
}

// capGraphics limits a container's graphics memory. Docker has no option for
// it, but the kernel has a limit in the container's cgroup, which only root on
// the node can set. What does not fit goes to the main memory. The driver of
// NVIDIA does not take part, so there the limit is only a rule.
func (s sandbox) capGraphics(ctx context.Context) error {
	id, err := output(s.command(ctx, s.docker("container", "inspect", "--format", "{{.Id}}", s.name())...))
	if err != nil {
		return err
	}
	const script = `set -e
g=$(find /cg -maxdepth 6 -type d -name "*$1*" | head -1)
grep '/vram' /cg/dmem.capacity | while read -r card size; do echo "$card $2"; done > "$g/dmem.max"
grep -q " $2" "$g/dmem.max"`
	if _, err = output(s.command(ctx, s.docker("run", "--rm", "--privileged", "--cgroupns", "host", "--network", "none", "-v", "/sys/fs/cgroup:/cg",
		"--entrypoint", "sh", repo+"sandbox:"+s.tag, "-c", script, "cap", id, strconv.Itoa(s.limits.GPUGiB<<30))...)); err != nil {
		return fmt.Errorf("limit the graphics memory: %w", err)
	}
	return nil
}

// pod is the manifest for a cluster. The namespace, its limits and its
// network rules are in nodes/k3s.yaml.
func (s sandbox) pod(owner string) []byte {
	type m = map[string]any
	node := s.KubeNode
	if node == "" {
		node = s.Name
	}
	gib := func(n int) string { return strconv.Itoa(n) + "Gi" }
	b, _ := json.Marshal(m{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": m{"name": s.name(), "labels": m{"app": "ahbs", "ahbs-owner": owner}},
		"spec": m{
			"nodeSelector": m{"kubernetes.io/hostname": node}, "tolerations": []m{{"operator": "Exists", "effect": "NoSchedule"}},
			"priorityClassName": "ahbs-run", "restartPolicy": "Never", "automountServiceAccountToken": false, "enableServiceLinks": false,
			"activeDeadlineSeconds": 24 * 3600, "terminationGracePeriodSeconds": 10,
			"containers": []m{{
				"name": "sandbox", "image": repo + "sandbox:" + s.tag, "imagePullPolicy": "Never",
				"resources": m{
					"requests": m{"cpu": "1", "memory": gib(min(5, s.limits.MemoryGiB))},
					"limits":   m{"cpu": strconv.Itoa(s.limits.CPUs), "memory": gib(s.limits.MemoryGiB), "ephemeral-storage": gib(s.limits.DiskGiB)}},
				"securityContext": m{"allowPrivilegeEscalation": false, "capabilities": m{"drop": []string{"ALL"}, "add": strings.Split(caps, ",")}},
				"env":             []m{{"name": "AHBS_WEB", "value": "pipe"}},
				"volumeMounts":    []m{{"name": "shm", "mountPath": "/dev/shm"}},
			}},
			"volumes": []m{{"name": "shm", "emptyDir": m{"medium": "Memory", "sizeLimit": "1Gi"}}},
		},
	})
	return b
}

// ready waits until box answers.
func (s sandbox) ready(ctx context.Context) error {
	ctx, stop := context.WithTimeout(ctx, 3*time.Minute)
	defer stop()
	for {
		_, err := s.status(ctx)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			log, _ := output(s.command(context.WithoutCancel(ctx), s.docker("logs", "--tail", "15", s.name())...))
			return fmt.Errorf("the sandbox does not answer: %w\n%s", err, log)
		case <-time.After(time.Second):
		}
	}
}

// boxState mirrors what box prints.
type boxState struct {
	T3, Stopped, Linked, Halted, NoDraft bool
	Held, Broken, Judging                bool
	Started, Work, Paused, Ended         *time.Time
	Used                                 time.Duration
	Copied, Errors                       []string
	T3Exits                              int
	round.Now
	raw string
}

func (s sandbox) ctl(ctx context.Context, path string) (st boxState, err error) {
	out, err := output(s.exec(ctx, boxBin, "ctl", path))
	if err == nil {
		err = json.Unmarshal([]byte(out), &st)
	}
	st.raw = out
	return st, err
}

func (s sandbox) status(ctx context.Context) (boxState, error) {
	ctx, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	return s.ctl(ctx, "status")
}

const (
	largestFile = 5 << 30  // of a session. box keeps a copy of the project below 4 GiB
	atOnce      = 4        // files on their way to this computer
	keepFree    = 10 << 30 // on its disk, whatever the sessions bring
)

var arriving = newRoom(atOnce)

// roomFor refuses to fill this computer's disk, even if every file that is on
// its way turns out as large as it may be.
func roomFor(dir string) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return err
	}
	if n := uint64(st.Bavail) * uint64(st.Bsize); n < keepFree+atOnce*largestFile {
		return fmt.Errorf("only %d GiB are free in %s on this computer", n>>30, dir)
	}
	return nil
}

type limited struct {
	f    *os.File
	left int64
}

func (l *limited) Write(b []byte) (int, error) {
	if l.left -= int64(len(b)); l.left < 0 {
		return 0, errors.New("it is larger than 5 GiB")
	}
	return l.f.Write(b)
}

// fetch saves a command's output as a file. A partial file never gets the
// final name.
func (s sandbox) fetch(ctx context.Context, dst string, argv ...string) error {
	if err := arriving.take(ctx, 1); err != nil {
		return err
	}
	defer arriving.give(1)
	if err := roomFor(filepath.Dir(dst)); err != nil {
		return err
	}
	f, err := os.OpenFile(dst+".part", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	c := s.exec(ctx, argv...)
	errs := capped{left: 1 << 20}
	c.Stdout, c.Stderr = &limited{f, largestFile}, &errs
	if err := whole.Finish(f, dst, c.Run()); err != nil {
		return fmt.Errorf("%s: %w: %s", filepath.Base(dst), err, tail(errs.String(), 300))
	}
	return nil
}

func (s sandbox) write(ctx context.Context, r io.Reader, argv ...string) error {
	c := s.exec(ctx, argv...)
	c.Stdin = r
	_, err := output(c)
	return err
}
