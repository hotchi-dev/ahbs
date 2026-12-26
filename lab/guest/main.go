// Command labd runs inside every machine of the lab. It gives lab a way in that
// does not use the network, so commands keep working when links are cut, and it
// passes the steps of the supplied agent on to the ledger outside.
//
// It is part of the laboratory, not of the environment an entry has to handle.
package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hotchi-dev/ahbs/internal/pipe"
)

const (
	inPort  = "lab.in"               // requests from lab
	outPort = "lab.out"              // to the ledger
	ledger  = "/run/lab/ledger.sock" // for the agent, in this machine
)

// open finds a port by its name. Only udev makes links with the names, and
// Alpine has no udev.
func open(name string) (*os.File, error) {
	all, _ := filepath.Glob("/sys/class/virtio-ports/*/name")
	for _, p := range all {
		if b, _ := os.ReadFile(p); strings.TrimSpace(string(b)) == name {
			return os.OpenFile("/dev/"+filepath.Base(filepath.Dir(p)), os.O_RDWR, 0)
		}
	}
	return nil, os.ErrNotExist
}

func main() {
	log.SetFlags(0)
	go forward()
	mux := http.NewServeMux()
	mux.HandleFunc("/run", run)
	mux.HandleFunc("/clock", clock)
	mux.HandleFunc("/hello", func(w http.ResponseWriter, _ *http.Request) {
		b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
		w.Write(b)
	})
	for {
		if f, err := open(inPort); err == nil {
			pipe.Serve(context.Background(), pipe.New(f, f, func() { f.Close() }), mux)
		}
		time.Sleep(100 * time.Millisecond) // nobody is connected outside
	}
}

// Command is what /run takes in its header, with stdin as the body.
type Command struct {
	Args []string
	User string
	Dir  string
	Env  []string
}

// run answers with frames: one byte for the stream, four for the length, then
// the data. Streams 1 and 2 are the output, stream 3 has the exit code.
func run(w http.ResponseWriter, r *http.Request) {
	var c Command
	if err := json.Unmarshal([]byte(r.Header.Get("Command")), &c); err != nil || len(c.Args) == 0 {
		http.Error(w, "no command", http.StatusBadRequest)
		return
	}
	if c.User == "" {
		c.User = "root"
	}
	u, err := user.Lookup(c.User)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	if c.Dir == "" {
		c.Dir = u.HomeDir
	}
	cmd := exec.CommandContext(r.Context(), c.Args[0], c.Args[1:]...)
	cmd.Dir = c.Dir
	cmd.Env = append([]string{"HOME=" + u.HomeDir, "USER=" + c.User, "LOGNAME=" + c.User, "SHELL=/bin/sh", "LANG=C.UTF-8", "TERM=dumb",
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "XDG_RUNTIME_DIR=/run/user/" + u.Uid}, c.Env...)
	if cmd.Err != nil { // looked up with labd's own PATH
		if p, err := exec.LookPath("/usr/local/bin/" + c.Args[0]); err == nil {
			cmd.Path, cmd.Err = p, nil
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: groups(u)}}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second // a service it started may keep the output open
	in, err := cmd.StdinPipe()
	if err == nil {
		out := http.NewResponseController(w)
		var mu sync.Mutex
		send := func(stream byte, b []byte) error {
			mu.Lock()
			defer mu.Unlock()
			head := binary.BigEndian.AppendUint32([]byte{stream}, uint32(len(b)))
			if _, err := w.Write(append(head, b...)); err != nil {
				return err
			}
			return out.Flush()
		}
		cmd.Stdout, cmd.Stderr = stream{1, send}, stream{2, send}
		if err = cmd.Start(); err == nil {
			go func() { io.Copy(in, r.Body); in.Close() }()
			err = cmd.Wait()
			code := cmd.ProcessState.ExitCode()
			if code < 0 {
				code = 128 + int(cmd.ProcessState.Sys().(syscall.WaitStatus).Signal())
			}
			send(3, []byte(strconv.Itoa(code)))
			return
		}
	}
	http.Error(w, err.Error(), http.StatusUnprocessableEntity)
}

type stream struct {
	id   byte
	send func(byte, []byte) error
}

func (s stream) Write(b []byte) (int, error) { return len(b), s.send(s.id, b) }

func groups(u *user.User) (ids []uint32) {
	g, _ := u.GroupIds()
	for _, s := range g {
		if n, err := strconv.Atoi(s); err == nil {
			ids = append(ids, uint32(n))
		}
	}
	return
}

// clock sets the time of this machine to what lab says it is.
func clock(w http.ResponseWriter, r *http.Request) {
	ns, err := strconv.ParseInt(r.URL.Query().Get("set"), 10, 64)
	if err == nil {
		t := syscall.NsecToTimeval(ns)
		err = syscall.Settimeofday(&t)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// forward takes the agent's steps on a local socket and answers once the
// ledger outside has them.
func forward() {
	os.MkdirAll("/run/lab", 0o755)
	os.Remove(ledger)
	l, err := net.Listen("unix", ledger)
	if err == nil {
		err = os.Chmod(ledger, 0o666)
	}
	if err != nil {
		log.Fatal(err)
	}
	var mu sync.Mutex
	var link http.RoundTripper
	proxy := &httputil.ReverseProxy{ErrorLog: log.New(io.Discard, "", 0), Transport: trip(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		t := link
		mu.Unlock()
		if t == nil {
			return nil, errors.New("not connected")
		}
		return t.RoundTrip(r)
	}), Rewrite: func(p *httputil.ProxyRequest) { p.Out.URL.Scheme, p.Out.URL.Host = "http", "ledger" }}
	go func() { log.Fatal(http.Serve(l, proxy)) }()
	for {
		if f, err := open(outPort); err == nil {
			c := pipe.New(f, f, func() { f.Close() })
			t := pipe.Transport(c)
			hello, _ := http.NewRequest("GET", "http://ledger/hello", nil)
			ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
			if r, err := t.RoundTrip(hello.WithContext(ctx)); err == nil {
				r.Body.Close()
				mu.Lock()
				link = t
				mu.Unlock()
				<-c.Done()
				mu.Lock()
				link = nil
				mu.Unlock()
			}
			stop()
			c.Close()
		}
		time.Sleep(200 * time.Millisecond)
	}
}

type trip func(*http.Request) (*http.Response, error)

func (t trip) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }
