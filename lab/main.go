// Command lab runs four machines with different Linux distributions as micro
// VMs, for a service that has to survive losing them. It needs no root, only
// QEMU and /dev/kvm.
//
//	lab up      [MACHINES]         start them, new ones from the original image
//	lab down    [MACHINES]         shut them down
//	lab kill    MACHINES           cut their power
//	lab reset   MACHINES           throw their disks away, the next start is a new one
//	lab run     [-u USER] [-d DIR] MACHINES [--] COMMAND
//	lab copy    FROM TO            one side is MACHINE:PATH, folders are copied whole
//	lab cut     GROUP [GROUP]      cut the links between two groups, or one and the rest
//	lab join    [GROUP [GROUP]]    restore them, without a group all of them
//	lab clock   MACHINES +90m|-2d|now
//	lab apps    MACHINES           install the real agent apps of this computer
//	lab add                        a fifth machine, new and empty, called cloud
//	lab remove                     take it away with its disk
//	lab status  [-json]
//	lab ledger  [-json] [-clear]   what the supplied agents did, seen from outside
//	lab verify                     whether anything was lost or ran twice
//	lab stop                       end everything
//
// MACHINES and groups are centos, alpine, ubuntu, arch, several with commas, or
// all. The fifth, cloud, is only meant when it is named. Commands reach a machine without using its network, so they work when
// every link is cut. The state is in $LAB_DIR, default ~/.lab.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func main() {
	home, _ := os.UserHomeDir()
	c := client{dir: env("LAB_DIR", filepath.Join(home, ".lab")), images: env("LAB_IMAGES", "/opt/lab")}
	code, err := c.command(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "lab:", err)
		code = max(code, 1)
	}
	os.Exit(code)
}

type client struct{ dir, images string }

func (c client) command(args []string) (code int, err error) {
	if len(args) == 0 {
		return 2, errors.New("usage: lab up|down|kill|reset|add|remove|apps|run|copy|cut|join|clock|status|ledger|verify|stop (see tasks/infra/LAB.md)")
	}
	cmd, args := args[0], args[1:]
	switch cmd {
	case "serve":
		return 0, serve(c.dir, c.images)
	case "up", "down", "kill", "reset":
		if len(args) == 0 && (cmd == "kill" || cmd == "reset") {
			return 2, fmt.Errorf("say which machines to %s, or all", cmd)
		}
		ms, err := machines(args)
		if err != nil {
			return 2, err
		}
		return 0, c.post("/"+cmd, url.Values{"m": {strings.Join(ms, ",")}})
	case "cut", "join":
		if cmd == "join" && len(args) == 0 {
			args = []string{"all"}
		}
		a, b, err := groups(args)
		if err != nil {
			return 2, err
		}
		return 0, c.post("/link", url.Values{"a": {strings.Join(a, ",")}, "b": {strings.Join(b, ",")}, "cut": {strconv.FormatBool(cmd == "cut")}})
	case "clock":
		if len(args) != 2 {
			return 2, errors.New("usage: lab clock MACHINES +90m|-2d|now")
		}
		ms, err := machines(args[:1])
		if err == nil {
			_, _, err = shift(args[1])
		}
		if err != nil {
			return 2, err
		}
		return 0, c.post("/clock", url.Values{"m": {strings.Join(ms, ",")}, "by": {args[1]}})
	case "apps":
		ms, err := machines(args)
		if err != nil || len(args) == 0 {
			return 2, errors.Join(err, errors.New("usage: lab apps MACHINES"))
		}
		return 0, c.apps(ms)
	case "add":
		return 0, c.post("/rent", nil)
	case "remove":
		return 0, c.post("/return", nil)
	case "run":
		return c.run(args)
	case "copy":
		if len(args) != 2 {
			return 2, errors.New("usage: lab copy FROM TO, one of them MACHINE:PATH")
		}
		return 0, c.copy(args[0], args[1])
	case "status":
		return 0, c.status(len(args) > 0 && args[0] == "-json")
	case "ledger":
		return 0, c.ledger(args)
	case "verify":
		es, err := c.entries()
		if err != nil {
			return 1, err
		}
		f := verify(es)
		if slices.Contains(args, "-json") {
			json.NewEncoder(os.Stdout).Encode(f)
			return map[bool]int{true: 1}[len(f.Problems) > 0], nil
		}
		fmt.Print(f)
		for _, s := range open(es) {
			fmt.Println("open:", s)
		}
		if len(f.Problems) > 0 {
			return 1, nil
		}
		return 0, nil
	case "stop":
		c.post("/stop", nil)
		return 0, nil
	}
	return 2, fmt.Errorf("unknown command %q", cmd)
}

func (c client) http() *http.Client {
	return &http.Client{Transport: &http.Transport{DisableCompression: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", filepath.Join(c.dir, "lab.sock"))
	}}}
}

// ensure starts the process behind the commands when it is not there.
func (c client) ensure() error {
	try := func() bool {
		n, err := net.Dial("unix", filepath.Join(c.dir, "lab.sock"))
		if err == nil {
			n.Close()
		}
		return err == nil
	}
	if try() {
		return nil
	}
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return err
	}
	// Two commands at once must not start two of them.
	lock, err := os.OpenFile(filepath.Join(c.dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil || try() {
		return err
	}
	if _, err := os.Stat(filepath.Join(c.images, "complete")); err != nil {
		return fmt.Errorf("the images of the machines are not in %s", c.images)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	logs, err := os.Create(filepath.Join(c.dir, "lab.log"))
	if err != nil {
		return err
	}
	defer logs.Close()
	s := exec.Command(self, "serve")
	s.Env = append(os.Environ(), "LAB_DIR="+c.dir, "LAB_IMAGES="+c.images)
	s.Stdout, s.Stderr = logs, logs
	s.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := s.Start(); err != nil {
		return err
	}
	s.Process.Release()
	for range 100 {
		if try() {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	b, _ := os.ReadFile(logs.Name())
	return fmt.Errorf("it does not start: %s", bytes.TrimSpace(b))
}

func (c client) do(path string, q url.Values, body io.Reader, head http.Header) (*http.Response, error) {
	if path == "/stop" {
		if _, err := os.Stat(filepath.Join(c.dir, "lab.sock")); err != nil {
			return nil, err
		}
	} else if err := c.ensure(); err != nil {
		return nil, err
	}
	r, err := http.NewRequest("POST", "http://lab"+path+"?"+q.Encode(), body)
	if err != nil {
		return nil, err
	}
	if head != nil {
		r.Header = head
	}
	res, err := c.http().Do(r)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		return nil, errors.New(strings.TrimSpace(string(b)))
	}
	return res, nil
}

func (c client) post(path string, q url.Values) error {
	res, err := c.do(path, q, nil, nil)
	if err == nil {
		res.Body.Close()
	}
	return err
}

func (c client) run(args []string) (int, error) {
	f := flag.NewFlagSet("lab run", flag.ExitOnError)
	user := f.String("u", "root", "user in the machine")
	dir := f.String("d", "", "folder in the machine, default the user's home")
	f.Parse(args)
	args = f.Args()
	if len(args) > 1 && args[1] == "--" {
		args = append(args[:1:1], args[2:]...)
	}
	if len(args) < 2 {
		return 2, errors.New("usage: lab run [-u USER] [-d DIR] MACHINES COMMAND")
	}
	ms, err := machines(args[:1])
	if err != nil {
		return 2, err
	}
	head, _ := json.Marshal(map[string]any{"Args": args[1:], "User": *user, "Dir": *dir})
	if len(ms) == 1 {
		return c.exec(ms[0], string(head), os.Stdin, os.Stdout, os.Stderr)
	}
	// On several machines at once, every line says where it is from.
	var mu sync.Mutex
	var wg sync.WaitGroup
	worst := 0
	for _, m := range ms {
		wg.Go(func() {
			out, errs := &lines{to: os.Stdout, mu: &mu, name: m}, &lines{to: os.Stderr, mu: &mu, name: m}
			code, e := c.exec(m, string(head), nil, out, errs)
			out.flush()
			errs.flush()
			mu.Lock()
			defer mu.Unlock()
			worst = max(worst, code)
			if e != nil {
				err = errors.Join(err, fmt.Errorf("%s: %w", m, e))
			}
		})
	}
	wg.Wait()
	return worst, err
}

type lines struct {
	to   io.Writer
	mu   *sync.Mutex
	name string
	rest []byte
}

func (l *lines) Write(b []byte) (int, error) {
	l.rest = append(l.rest, b...)
	for {
		i := bytes.IndexByte(l.rest, '\n')
		if i < 0 {
			return len(b), nil
		}
		l.mu.Lock()
		fmt.Fprintf(l.to, "%-6s | %s", l.name, l.rest[:i+1])
		l.mu.Unlock()
		l.rest = l.rest[i+1:]
	}
}

func (l *lines) flush() {
	if len(l.rest) > 0 {
		l.Write([]byte("\n"))
	}
}

// exec runs one command in one machine and returns its exit code.
func (c client) exec(m, command string, in io.Reader, out, errs io.Writer) (int, error) {
	if in == nil {
		in = http.NoBody
	}
	res, err := c.do("/run", url.Values{"m": {m}}, io.NopCloser(in), http.Header{"Command": {command}})
	if err != nil {
		return 1, err
	}
	defer res.Body.Close()
	return frames(res.Body, out, errs)
}

// frames reads what labd sends about a command: its output and its exit code.
func frames(body io.Reader, out, errs io.Writer) (int, error) {
	r := bufio.NewReader(body)
	for {
		var h [5]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return 1, errors.New("the machine was lost while the command ran")
		}
		b := make([]byte, binary.BigEndian.Uint32(h[1:]))
		if _, err := io.ReadFull(r, b); err != nil {
			return 1, errors.New("the machine was lost while the command ran")
		}
		var err error
		switch h[0] {
		case 1:
			_, err = out.Write(b)
		case 2:
			_, err = errs.Write(b)
		case 3:
			return strconv.Atoi(string(b))
		}
		if err != nil {
			return 1, err
		}
	}
}

// installed is what the agent apps consist of, next to each other in the image.
var installed = []string{"usr/local/bin/node", "usr/local/bin/claude", "usr/local/bin/codex", "usr/local/bin/pi", "usr/local/bin/opencode", "usr/local/bin/antigravity",
	"opt/antigravity", "usr/local/lib/node_modules/@anthropic-ai", "usr/local/lib/node_modules/@openai", "usr/local/lib/node_modules/@earendil-works", "usr/local/lib/node_modules/opencode-ai"}

// apps copies them. They need glibc, which Alpine does not have.
func (c client) apps(ms []string) error {
	if slices.Contains(ms, "alpine") {
		return errors.New("the apps need glibc, which alpine does not have")
	}
	errs := make(chan error)
	for _, m := range ms {
		go func() {
			p := exec.Command("tar", append([]string{"-C", "/", "-c"}, installed...)...)
			p.Stderr = os.Stderr
			out, err := p.StdoutPipe()
			if err == nil {
				err = p.Start()
			}
			if err != nil {
				errs <- err
				return
			}
			code, err := c.exec(m, `{"Args":["tar","-C","/","-x","--no-same-owner"]}`, out, os.Stdout, os.Stderr)
			if err == nil && code != 0 {
				err = fmt.Errorf("unpacking failed with %d", code)
			}
			if e := p.Wait(); err == nil {
				err = e
			}
			if err != nil {
				err = fmt.Errorf("%s: %w", m, err)
			}
			errs <- err
		}()
	}
	var err error
	for range ms {
		err = errors.Join(err, <-errs)
	}
	return err
}

// copy packs one side and unpacks the other.
func (c client) copy(from, to string) error {
	side := func(s string) (m, p string) {
		if m, p, ok := strings.Cut(s, ":"); ok {
			if _, err := machines([]string{m}); err == nil && m != "" {
				return m, p
			}
		}
		return "", s
	}
	fm, fp := side(from)
	tm, tp := side(to)
	if (fm == "") == (tm == "") || fp == "" || tp == "" {
		return errors.New("one side must be MACHINE:PATH and the other a path here")
	}
	// What arrives has the name given, as with cp when the target is new.
	pack := []string{"tar", "-C", path.Dir(fp), "-c", path.Base(fp)}
	unpack := []string{"sh", "-c", `set -e; t=$(mktemp -d); tar -xpf - -C "$t"; mkdir -p "$(dirname "$2")"; rm -rf "$2"; mv "$t/$1" "$2"; rmdir "$t"`, "sh", path.Base(fp), tp}
	head := func(args []string) string { b, _ := json.Marshal(map[string]any{"Args": args}); return string(b) }
	r, w := io.Pipe()
	done := make(chan error, 1)
	if fm != "" {
		go func() {
			code, err := c.exec(fm, head(pack), nil, w, os.Stderr)
			if err == nil && code != 0 {
				err = fmt.Errorf("packing failed with %d", code)
			}
			w.CloseWithError(err)
			done <- err
		}()
		u := exec.Command(unpack[0], unpack[1:]...)
		u.Stdin, u.Stderr = r, os.Stderr
		err := u.Run()
		r.Close()
		return errors.Join(<-done, err)
	}
	go func() {
		p := exec.Command(pack[0], pack[1:]...)
		p.Stdout, p.Stderr = w, os.Stderr
		err := p.Run()
		w.CloseWithError(err)
		done <- err
	}()
	code, err := c.exec(tm, head(unpack), r, os.Stdout, os.Stderr)
	r.Close()
	if err == nil && code != 0 {
		err = fmt.Errorf("unpacking failed with %d", code)
	}
	return errors.Join(<-done, err)
}

func (c client) status(asJSON bool) error {
	res, err := c.do("/status", nil, nil, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var all []Status
	if err := json.NewDecoder(res.Body).Decode(&all); err != nil {
		return err
	}
	if asJSON {
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		return e.Encode(all)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "MACHINE\tADDRESS\tSTATE\tCLOCK\tCUT FROM\tSENT")
	for _, s := range all {
		state := "off"
		if s.Running {
			state = "starting"
		}
		if s.Answers {
			state = "on"
		}
		var n uint64
		for _, b := range s.Sent {
			n += b
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%.1f MB\n", s.Name, s.IP, state, s.Clock, strings.Join(s.Cut, ","), float64(n)/1e6)
	}
	return w.Flush()
}

// book is the ledger as the process behind the commands has it.
func (c client) book() ([]byte, error) {
	res, err := c.do("/ledger", nil, nil, nil)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	return io.ReadAll(res.Body)
}

func (c client) entries() (out []Entry, err error) {
	b, err := c.book()
	for l := range bytes.SplitSeq(b, []byte("\n")) {
		var e Entry
		if json.Unmarshal(l, &e) == nil && e.Event != "" {
			out = append(out, e)
		}
	}
	return out, err
}

func (c client) ledger(args []string) error {
	for _, a := range args {
		switch a {
		case "-clear":
			return c.post("/ledger", url.Values{"clear": {"yes"}})
		case "-json":
			b, err := c.book()
			if err == nil {
				_, err = os.Stdout.Write(b)
			}
			return err
		}
	}
	es, err := c.entries()
	for _, e := range es {
		fmt.Printf("%s  %-6s  %s %s  %s %d %s\n", e.At.Local().Format("15:04:05.000"), e.Machine, e.Session, e.Path, e.Event, e.Step, e.Kind)
	}
	return err
}
