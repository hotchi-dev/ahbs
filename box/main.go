// Command box is the part of AHBS inside a sandbox. As root it keeps the
// session's clockwork away from the agent: it carries model and web traffic to
// the launcher, records the resource trace, runs T3 Code, copies the project at
// the draft and at the end, and stops everything at the time limit. It needs no
// launcher for that, so a lost connection cannot give a session more time.
//
//	box serve             run as the sandbox's main process
//	box pipe              connect the launcher to it over stdin and stdout
//	box dial PORT         connect stdin and stdout to a local port
//	box as CMD ARGS       run a system command with the agent's rights
//	box judge CMD ARGS    the same for the judges, in their copy of the project
//	box ctl PATH          ask the main process: status, t3, start, pause, turn, go, draft, judge, finish
//	box versions          print the version of every tool
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// settings is where the main process leaves what it was started with. Commands
// that arrive over SSH do not inherit it.
const settings = "/run/ahbs-settings"

var saved = func() map[string]string {
	m := map[string]string{}
	b, _ := os.ReadFile(settings)
	for l := range strings.SplitSeq(string(b), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			m[k] = v
		}
	}
	return m
}()

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	if v := saved[k]; v != "" {
		return v
	}
	return d
}

// The BOX variables exist for the tests. The image sets none of them.
var (
	runDir = env("BOX_RUN", "/run/ahbs")            // sockets, root only
	varDir = env("BOX_VAR", "/var/ahbs")            // trace and snapshots, root only
	home   = env("BOX_HOME", "/home/agent")         // the agent's
	work   = env("BOX_WORK", "/work/project")       // the entry
	cgroup = env("AHBS_CGROUP", "/sys/fs/cgroup")   // the whole sandbox
	turns  = env("BOX_TURN", "/opt/ahbs/turn.json") // for the clock, which may only read it
	court  = env("BOX_COURT", "/judge")             // the judges' folder, while there are any
)

const (
	agent     = 10001 // user and group
	judge     = 10002
	modelPort = 8317
	judgePort = 8319 // models for the judges
	webPort   = 8318
	t3Port    = 3793
)

func main() {
	arg := func(i int) string {
		if len(os.Args) > i {
			return os.Args[i]
		}
		return ""
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch arg(1) {
	case "serve":
		err = serve(ctx)
	case "pipe":
		err = join("unix", filepath.Join(runDir, "pipe.sock"))
	case "dial":
		err = join("tcp", "127.0.0.1:"+arg(2))
	case "as":
		err = as(os.Args[2:], agent)
	case "judge":
		err = as(os.Args[2:], judge)
	case "ctl":
		err = ctl(arg(2))
	case "versions":
		err = versions()
	default:
		err = errors.New("usage: box serve|pipe|dial|as|judge|ctl|versions")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "box:", err)
		os.Exit(1)
	}
}

// join connects stdin and stdout to a socket until either side ends.
func join(network, address string) error {
	c, err := net.DialTimeout(network, address, 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	go func() {
		io.Copy(c, os.Stdin)
		if h, ok := c.(interface{ CloseWrite() error }); ok {
			h.CloseWrite()
		}
	}()
	_, err = io.Copy(os.Stdout, c)
	return err
}

func ctl(path string) error {
	client := http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", filepath.Join(runDir, "ctl.sock"))
	}}}
	r, err := client.Post("http://box/"+path, "", nil)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if r.StatusCode != http.StatusOK {
		return errors.New(strings.TrimSpace(string(b)))
	}
	_, err = os.Stdout.Write(b)
	return err
}

const systemPath = "/usr/local/cargo/bin:/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// environment is everything an agent's process starts with.
func environment() []string { return surroundings("agent", home) }

func surroundings(name, home string) []string {
	e := []string{
		"HOME=" + home, "USER=" + name, "LOGNAME=" + name, "SHELL=/bin/bash", "LANG=C.UTF-8", "TERM=xterm-256color",
		"PATH=" + home + "/.local/bin:" + home + "/.cargo/bin:" + home + "/go/bin:" + systemPath,
		"CARGO_HOME=" + home + "/.cargo", "RUSTUP_HOME=/usr/local/rustup", "GOPATH=" + home + "/go", "GOTOOLCHAIN=local",
		"CHROME_PATH=/usr/bin/chromium", "PUPPETEER_EXECUTABLE_PATH=/usr/bin/chromium", "PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH=/usr/bin/chromium",
		"DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "GIT_TERMINAL_PROMPT=0", "AHBS_CGROUP=" + cgroup,
		"NO_PROXY=127.0.0.1,localhost,::1", "no_proxy=127.0.0.1,localhost,::1",
	}
	if env("AHBS_WEB", "") == "pipe" { // no network of its own
		p := fmt.Sprintf("http://127.0.0.1:%d", webPort)
		e = append(e, "HTTPS_PROXY="+p, "https_proxy="+p, "NODE_USE_ENV_PROXY=1")
	}
	return e
}

func command(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, args[0], args[1:]...)
	c.Env, c.Dir = environment(), home
	if os.Getuid() == 0 {
		// Supplementary groups come from the image: kvm, where it exists.
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Credential: &syscall.Credential{Uid: agent, Gid: agent, Groups: groups("agent")}}
	}
	return c
}

func as(args []string, user int) error {
	if len(args) == 0 {
		return errors.New("usage: box as CMD ARGS")
	}
	name, home, work := "agent", home, work
	if user == judge {
		name, home, work = "judge", filepath.Join(court, "home"), filepath.Join(court, "project")
		// When memory runs out, the judges go before the lead's T3 Code.
		os.WriteFile("/proc/self/oom_score_adj", []byte("900"), 0)
	}
	for _, kv := range surroundings(name, home) {
		k, v, _ := strings.Cut(kv, "=")
		os.Setenv(k, v)
	}
	// The organiser asks for these commands, so they must not come from a
	// folder the agent can write to.
	os.Setenv("PATH", systemPath)
	if os.Getuid() == 0 {
		g := groups(name)
		ids := make([]int, len(g))
		for i := range g {
			ids[i] = int(g[i])
		}
		if err := errors.Join(syscall.Setgroups(ids), syscall.Setgid(user), syscall.Setuid(user)); err != nil {
			return err
		}
	}
	if err := os.Chdir(work); err != nil {
		os.Chdir(home)
	}
	bin, err := exec.LookPath(args[0])
	if err != nil {
		return err
	}
	return syscall.Exec(bin, args, os.Environ())
}

// groups lists a user's extra groups in /etc/group.
func groups(user string) (ids []uint32) {
	b, _ := os.ReadFile("/etc/group")
	for l := range strings.SplitSeq(string(b), "\n") {
		if f := strings.Split(l, ":"); len(f) == 4 && strings.Contains(","+f[3]+",", ","+user+",") {
			var id uint32
			if _, err := fmt.Sscan(f[2], &id); err == nil {
				ids = append(ids, id)
			}
		}
	}
	return
}

func versions() error {
	tmp := "/var/tmp/versions"
	defer os.RemoveAll(tmp)
	for _, kv := range append(environment(), "HOME="+tmp) {
		k, v, _ := strings.Cut(kv, "=")
		os.Setenv(k, v)
	}
	if err := errors.Join(os.MkdirAll(tmp+"/.t3", 0o755), os.Mkdir(tmp+"/.codex", 0o755), os.Symlink("/opt/ahbs/t3-runtime", tmp+"/.t3/runtime")); err != nil {
		return err
	}
	var missing error
	for _, c := range []string{"t3 --version", "claude --version", "codex --version", "antigravity --version", "go version", "rustc --version", "cargo --version",
		"python3 --version", "uv --version", "node --version", "tsc --version", "bun --version", "javac --version", "gopls version", "rust-analyzer --version", "cargo-nextest --version", "staticcheck --version", "ruff --version", "ty --version", "git --version", "chromium --version"} {
		f := strings.Fields(c)
		out, err := exec.Command(f[0], f[1:]...).Output()
		if err != nil {
			missing = errors.Join(missing, fmt.Errorf("%s: %w", f[0], err))
			continue
		}
		line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
		fmt.Printf("%-12s %s\n", f[0], line)
	}
	return missing
}
