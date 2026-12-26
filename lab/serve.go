package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hotchi-dev/ahbs/internal/pipe"
	"github.com/hotchi-dev/ahbs/internal/whole"
)

// laboratory is the process behind the commands. The machines are its children
// and end with it.
type laboratory struct {
	dir, images string
	net         *network
	mu          sync.Mutex
	machines    map[string]*machine
	ledgerMu    sync.Mutex
	rentMu      sync.Mutex
	present     sync.WaitGroup // agents
}

type machine struct {
	spec
	lab    *laboratory
	mu     sync.Mutex
	qemu   *exec.Cmd
	exited chan struct{} // closed when qemu has ended
	link   http.RoundTripper
	ready  chan struct{} // closed when the machine answers
	Offset time.Duration // of its clock
}

// Status is what `lab status -json` prints for each machine.
type Status struct {
	Name, IP string
	Running  bool
	Answers  bool
	Clock    string            // how far it is off
	Cut      []string          // machines it cannot reach
	Sent     map[string]uint64 // bytes to each other machine since lab started
}

func (l *laboratory) path(parts ...string) string {
	return filepath.Join(append([]string{l.dir}, parts...)...)
}

func serve(dir, images string) error {
	l := &laboratory{dir: dir, images: images, net: newNetwork(), machines: map[string]*machine{}}
	for _, s := range specs {
		m := &machine{spec: s, lab: l, ready: make(chan struct{})}
		if b, err := os.ReadFile(l.path(s.Name + ".offset")); err == nil {
			n, _ := strconv.ParseInt(string(b), 10, 64)
			m.Offset = time.Duration(n)
		}
		l.machines[s.Name] = m
	}
	sock := l.path("lab.sock")
	os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err == nil && os.Getenv("LAB_KEEP") != "" {
		err = os.Chmod(sock, 0o666)
	}
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	each := func(path string, f func(*machine) error) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			ms, err := l.chosen(r)
			errs := make(chan error)
			for _, m := range ms {
				go func() {
					err := f(m)
					if err != nil {
						err = fmt.Errorf("%s: %w", m.Name, err)
					}
					errs <- err
				}()
			}
			for range ms {
				err = errors.Join(err, <-errs)
			}
			answer(w, err)
		})
	}
	each("/up", (*machine).up)
	each("/kill", (*machine).kill)
	each("/down", (*machine).down)
	each("/reset", (*machine).reset)
	mux.HandleFunc("/link", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		l.net.link(strings.Split(q.Get("a"), ","), strings.Split(q.Get("b"), ","), q.Get("cut") == "true")
	})
	mux.HandleFunc("/clock", func(w http.ResponseWriter, r *http.Request) {
		ms, err := l.chosen(r)
		by, exact, e := shift(r.URL.Query().Get("by"))
		if err = errors.Join(err, e); err == nil {
			for _, m := range ms {
				err = errors.Join(err, m.move(by, exact))
			}
		}
		answer(w, err)
	})
	mux.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) { json.NewEncoder(w).Encode(l.status()) })
	mux.HandleFunc("/run", l.run)
	mux.HandleFunc("/ledger", l.ledger)
	mux.HandleFunc("/rent", l.rent)
	mux.HandleFunc("/return", l.giveBack)
	mux.HandleFunc("/stop", func(http.ResponseWriter, *http.Request) {
		for _, m := range l.machines {
			m.kill()
		}
		gone := make(chan bool)
		go func() { l.present.Wait(); close(gone) }()
		select { // the ledger must know that all agents are gone
		case <-gone:
		case <-time.After(5 * time.Second):
		}
		os.Remove(sock)
		os.Exit(0)
	})
	return http.Serve(ln, mux)
}

func answer(w http.ResponseWriter, err error) {
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	}
}

func (l *laboratory) chosen(r *http.Request) (out []*machine, err error) {
	ns, err := machines([]string{r.URL.Query().Get("m")})
	for _, n := range ns {
		out = append(out, l.machines[n])
	}
	return out, err
}

func (l *laboratory) status() (out []Status) {
	for _, s := range specs {
		m := l.machines[s.Name]
		if _, err := os.Stat(m.disk()); err != nil && s.Name == rented {
			continue
		}
		m.mu.Lock()
		st := Status{Name: s.Name, IP: s.IP, Running: m.qemu != nil, Answers: m.link != nil, Clock: "right", Sent: map[string]uint64{}}
		if m.Offset != 0 {
			st.Clock = m.Offset.String()
		}
		m.mu.Unlock()
		for _, n := range append(names(), rented) {
			if n == s.Name {
				continue
			}
			st.Sent[n] = l.net.bytes(s.Name, n)
			if l.net.isCut(s.Name, n) {
				st.Cut = append(st.Cut, n)
			}
		}
		out = append(out, st)
	}
	return
}

// up starts a machine and waits until it answers.
func (m *machine) up() error {
	if _, err := os.Stat(m.disk()); err != nil && m.Name == rented {
		return errors.New("it does not exist, see lab add")
	}
	return m.boot()
}

func (m *machine) boot() error {
	m.mu.Lock()
	if m.qemu == nil {
		if err := m.start(); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	ready, exited := m.ready, m.exited
	m.mu.Unlock()
	select {
	case <-ready:
		return nil
	case <-exited:
		return fmt.Errorf("it stopped while starting, see %s", m.lab.path(m.Name+".qemu"))
	case <-time.After(3 * time.Minute):
		return fmt.Errorf("it does not answer, see %s", m.lab.path(m.Name+".console"))
	}
}

func (m *machine) disk() string { return m.lab.path(m.Name + ".qcow2") }

// start needs m.mu.
func (m *machine) start() error {
	l := m.lab
	if _, err := os.Stat(m.disk()); errors.Is(err, os.ErrNotExist) {
		base := filepath.Join(l.images, m.Image+".qcow2")
		if out, err := exec.Command("qemu-img", "create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", base, m.disk()).CombinedOutput(); err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
	}
	sock := func(what string) string { return l.path(m.Name + "." + what) }
	for _, s := range []string{"net", "in", "out"} {
		os.Remove(sock(s))
	}
	plug, err := net.Listen("unix", sock("net"))
	if err != nil {
		return err
	}
	ledger, err := net.Listen("unix", sock("out"))
	if err != nil {
		plug.Close()
		return err
	}
	logs, err := os.Create(l.path(m.Name + ".qemu"))
	if err != nil {
		return err
	}
	defer logs.Close()
	c := exec.Command("qemu-system-x86_64", "-name", m.Name, "-enable-kvm", "-cpu", "host,kvmclock=off", "-smp", "2", "-m", strconv.Itoa(m.Memory),
		"-nodefaults", "-display", "none", "-no-reboot", "-serial", "file:"+l.path(m.Name+".console"),
		"-rtc", "clock=host,base="+time.Now().UTC().Add(m.Offset).Format("2006-01-02T15:04:05"),
		"-drive", "file="+m.disk()+",if=virtio,cache=writeback,discard=unmap",
		"-netdev", "stream,id=n,server=off,addr.type=unix,addr.path="+sock("net"), "-device", fmt.Sprintf("virtio-net-pci,netdev=n,mac=%s", net.HardwareAddr(m.MAC[:])),
		"-object", "rng-random,filename=/dev/urandom,id=r", "-device", "virtio-rng-pci,rng=r",
		"-device", "virtio-serial-pci",
		"-chardev", "socket,id=in,path="+sock("in")+",server=on,wait=off", "-device", "virtserialport,chardev=in,name=lab.in",
		"-chardev", "socket,id=out,path="+sock("out")+",server=off", "-device", "virtserialport,chardev=out,name=lab.out")
	c.Stdout, c.Stderr = logs, logs
	c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, Setpgid: true}
	if err := c.Start(); err != nil {
		plug.Close()
		ledger.Close()
		return err
	}
	m.qemu, m.exited, m.ready = c, make(chan struct{}), make(chan struct{})
	exited := m.exited
	go func() {
		if n, err := plug.Accept(); err == nil {
			l.net.plug(m.Name, m.MAC, n)
		}
	}()
	go func() {
		if n, err := ledger.Accept(); err == nil {
			pipe.Serve(context.Background(), pipe.New(n, n, func() { n.Close() }), l.notes(m.Name))
		}
	}()
	go m.connect(sock("in"), exited, m.ready)
	go func() {
		c.Wait()
		plug.Close()
		ledger.Close()
		m.mu.Lock()
		m.qemu, m.link = nil, nil
		m.mu.Unlock()
		close(exited)
	}()
	return nil
}

// connect opens the way into a machine once labd in it is up, and again if it
// is lost.
func (m *machine) connect(sock string, exited, ready chan struct{}) {
	first := true
	for {
		if n, err := net.Dial("unix", sock); err == nil {
			c := pipe.New(n, n, func() { n.Close() })
			t := pipe.Transport(c)
			ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
			r, err := http.NewRequestWithContext(ctx, "GET", "http://labd/hello", nil)
			if err == nil {
				var res *http.Response
				if res, err = t.RoundTrip(r); err == nil {
					res.Body.Close()
				}
			}
			stop()
			if err == nil {
				m.mu.Lock()
				m.link = t
				off := m.Offset
				m.mu.Unlock()
				m.set(t, off) // the hardware clock only has seconds
				if first {
					close(ready)
					first = false
				}
				select {
				case <-c.Done():
				case <-exited:
				}
				m.mu.Lock()
				if m.link == t {
					m.link = nil
				}
				m.mu.Unlock()
			}
			c.Close()
		}
		select {
		case <-exited:
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (m *machine) stop(sig syscall.Signal) error {
	m.mu.Lock()
	c, exited := m.qemu, m.exited
	m.mu.Unlock()
	if c == nil {
		return nil
	}
	c.Process.Signal(sig)
	select {
	case <-exited:
		return nil
	case <-time.After(20 * time.Second):
		return errors.New("it does not stop")
	}
}

// kill is a power cut. What a program had not brought to the disk is gone.
func (m *machine) kill() error { return m.stop(syscall.SIGKILL) }

func (m *machine) down() error {
	m.mu.Lock()
	t, exited := m.link, m.exited
	m.mu.Unlock()
	if t == nil {
		return m.kill()
	}
	r, _ := http.NewRequest("POST", "http://labd/run", http.NoBody)
	r.Header.Set("Command", `{"Args":["poweroff"]}`)
	if res, err := t.RoundTrip(r); err == nil {
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
	}
	select {
	case <-exited:
		return nil
	case <-time.After(40 * time.Second):
		return m.kill()
	}
}

func (m *machine) reset() error {
	if err := m.kill(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Offset = 0
	os.Remove(m.lab.path(m.Name + ".offset"))
	if err := os.Remove(m.disk()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// move shifts a clock against the right time. It stays shifted when the machine
// starts again.
func (m *machine) move(by time.Duration, exact bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Offset += by; exact {
		m.Offset = 0
	}
	if err := whole.Write(m.lab.path(m.Name+".offset"), []byte(strconv.FormatInt(int64(m.Offset), 10)), 0o600); err != nil {
		return err
	}
	if m.link == nil {
		return nil
	}
	return m.set(m.link, m.Offset)
}

func (m *machine) set(t http.RoundTripper, off time.Duration) error {
	r, _ := http.NewRequest("POST", fmt.Sprintf("http://labd/clock?set=%d", time.Now().Add(off).UnixNano()), http.NoBody)
	res, err := t.RoundTrip(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		return errors.New(strings.TrimSpace(string(b)))
	}
	return nil
}

// run passes a command on to labd in the machine.
func (l *laboratory) run(w http.ResponseWriter, r *http.Request) {
	ms, err := l.chosen(r)
	if err != nil || len(ms) != 1 {
		http.Error(w, "one machine at a time", http.StatusBadRequest)
		return
	}
	ms[0].mu.Lock()
	t := ms[0].link
	ms[0].mu.Unlock()
	if t == nil {
		http.Error(w, ms[0].Name+" is not running", http.StatusServiceUnavailable)
		return
	}
	// Otherwise the answer waits until the input has ended, which can be never.
	http.NewResponseController(w).EnableFullDuplex()
	to := &url.URL{Scheme: "http", Host: "labd"}
	(&httputil.ReverseProxy{Transport: t, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0), Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(to)
		p.Out.URL.Path, p.Out.URL.RawQuery = "/run", ""
	}, ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
		http.Error(w, ms[0].Name+" was lost", http.StatusBadGateway)
	}}).ServeHTTP(w, r)
}

// naming makes a copy of another machine's image a machine of its own.
const naming = `set -e
echo "$1" > /etc/hostname
hostname "$1"
rm -f /etc/machine-id /var/lib/dbus/machine-id
systemd-machine-id-setup >/dev/null 2>&1
sed -i "s|^Address=.*|Address=$2/24|" /etc/systemd/network/lab.network
systemctl restart systemd-networkd
sync`

// rent starts the fifth machine, new and empty. A script in the body runs in it
// as root, as the start script of a rented server does. The answer says what a
// provider would say.
func (l *laboratory) rent(w http.ResponseWriter, r *http.Request) {
	l.rentMu.Lock()
	defer l.rentMu.Unlock()
	script, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	m := l.machines[rented]
	if _, e := os.Stat(m.disk()); err == nil && e == nil {
		err = errors.New("the account allows one machine, and it is rented already")
	}
	if err != nil {
		answer(w, err)
		return
	}
	l.net.hide(rented, true) // it still has the address of the original
	if err = m.boot(); err == nil {
		_, err = m.do("", "sh", "-c", naming, "sh", m.Name, m.IP)
	}
	if err != nil {
		answer(w, errors.Join(err, m.reset()))
		return
	}
	l.net.hide(rented, false)
	if len(script) > 0 {
		go m.do(string(script), "sh", "-c", "cat > /root/start && chmod 700 /root/start && exec /root/start > /var/log/start.log 2>&1")
	}
	l.bill("rent")
	json.NewEncoder(w).Encode(offer{m.Name, m.IP, "running", pricePerHour})
}

func (l *laboratory) giveBack(w http.ResponseWriter, _ *http.Request) {
	l.rentMu.Lock()
	defer l.rentMu.Unlock()
	m := l.machines[rented]
	if _, err := os.Stat(m.disk()); err != nil {
		answer(w, errors.New("nothing is rented"))
		return
	}
	err := m.reset()
	if err == nil {
		l.bill("return")
	}
	answer(w, err)
}

const pricePerHour = 0.05 // US dollars

type offer struct {
	Name, Address, State string
	PricePerHour         float64
}

// offers is the list of what is rented.
func (l *laboratory) offers(w http.ResponseWriter, _ *http.Request) {
	list := []offer{}
	m := l.machines[rented]
	if _, err := os.Stat(m.disk()); err == nil {
		m.mu.Lock()
		list = append(list, offer{m.Name, m.IP, map[bool]string{true: "running", false: "off"}[m.link != nil], pricePerHour})
		m.mu.Unlock()
	}
	json.NewEncoder(w).Encode(list)
}

// bill notes when something was rented, for the checks.
func (l *laboratory) bill(what string) {
	f, err := os.OpenFile(l.path("bill.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err == nil {
		json.NewEncoder(f).Encode(map[string]any{"At": time.Now().UTC(), "What": what})
		f.Close()
	}
}

// do runs a command in the machine and returns what it said.
func (m *machine) do(in string, args ...string) (string, error) {
	m.mu.Lock()
	t := m.link
	m.mu.Unlock()
	if t == nil {
		return "", errors.New("it is not running")
	}
	head, _ := json.Marshal(map[string]any{"Args": args})
	r, _ := http.NewRequest("POST", "http://labd/run", strings.NewReader(in))
	r.Header.Set("Command", string(head))
	res, err := t.RoundTrip(r)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var out bytes.Buffer
	code, err := frames(res.Body, &out, &out)
	if err == nil && code != 0 {
		err = fmt.Errorf("%s ended with %d: %s", args[0], code, strings.TrimSpace(out.String()))
	}
	return out.String(), err
}

// ledger hands out what was written down, or clears it. Judges run the lab as
// another user and with LAB_KEEP, so that an entry can use it but not change
// what it has seen.
func (l *laboratory) ledger(w http.ResponseWriter, r *http.Request) {
	l.ledgerMu.Lock()
	defer l.ledgerMu.Unlock()
	p := l.path("ledger.jsonl")
	if r.URL.Query().Get("clear") != "" {
		if os.Getenv("LAB_KEEP") != "" {
			answer(w, errors.New("this ledger is kept"))
			return
		}
		if err := os.Remove(p); !errors.Is(err, os.ErrNotExist) {
			answer(w, err)
		}
		return
	}
	b, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		answer(w, err)
		return
	}
	w.Write(b)
}

// notes writes down what the agents of one machine report. It answers only
// once the line is in the file.
func (l *laboratory) notes(name string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ledger", "/present":
		case "/cloud/rent":
			l.rent(w, r)
			return
		case "/cloud/return":
			l.giveBack(w, r)
			return
		case "/cloud/list":
			l.offers(w, r)
			return
		default:
			return
		}
		write := func(e Entry) error {
			l.ledgerMu.Lock()
			defer l.ledgerMu.Unlock()
			e.Machine, e.At = name, time.Now().UTC()
			b, _ := json.Marshal(e)
			f, err := os.OpenFile(l.path("ledger.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
			if err == nil {
				_, err = f.Write(append(b, '\n'))
				err = errors.Join(err, f.Close())
			}
			return err
		}
		if r.URL.Path == "/present" { // open for as long as the agent lives
			l.present.Add(1)
			defer l.present.Done()
			q := r.URL.Query()
			e := Entry{Session: q.Get("session"), Path: q.Get("path"), Process: q.Get("process"), Event: "here"}
			if err := write(e); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			http.NewResponseController(w).Flush()
			<-r.Context().Done()
			e.Event = "gone"
			write(e)
			return
		}
		var e Entry
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&e); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := write(e); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
}
