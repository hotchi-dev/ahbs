package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hotchi-dev/ahbs/internal/pipe"
)

type card struct {
	t *testing.T
	c net.Conn
	m [6]byte
}

func (c card) send(to [6]byte, text string) {
	f := append(append(append([]byte{}, to[:]...), c.m[:]...), 0x08, 0x00)
	f = append(f, text...)
	c.c.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(f))), f...))
}

// got returns the text of the next frame, or "" when none comes.
func (c card) got() string {
	c.t.Helper()
	c.c.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	var h [4]byte
	if _, err := io.ReadFull(c.c, h[:]); err != nil {
		return ""
	}
	f := make([]byte, binary.BigEndian.Uint32(h[:]))
	io.ReadFull(c.c, f)
	return string(f[14:])
}

func TestSwitch(t *testing.T) {
	n := newNetwork()
	cards := map[string]card{}
	for i, name := range []string{"a", "b", "c"} {
		x, y := net.Pipe()
		m := mac(byte(i + 1))
		go n.plug(name, m, y)
		cards[name] = card{t, x, m}
	}
	plugged := func() int { n.mu.Lock(); defer n.mu.Unlock(); return len(n.ports) }
	for plugged() < 3 {
		time.Sleep(time.Millisecond)
	}
	a, b, c := cards["a"], cards["b"], cards["c"]
	all := [6]byte{255, 255, 255, 255, 255, 255}
	a.send(b.m, "to b")
	if g := b.got(); g != "to b" {
		t.Errorf("b got %q", g)
	}
	if g := c.got(); g != "" {
		t.Errorf("c got %q, which was for b", g)
	}
	a.send(all, "to all")
	if b.got() != "to all" || c.got() != "to all" {
		t.Error("a broadcast was lost")
	}
	n.link([]string{"a"}, []string{"b"}, true)
	a.send(all, "cut")
	if g := b.got(); g != "" || c.got() != "cut" {
		t.Errorf("over a cut link: %q", g)
	}
	b.send(a.m, "back")
	if g := a.got(); g != "" {
		t.Errorf("over a cut link, the other way: %q", g)
	}
	n.link([]string{"a"}, []string{"b"}, false)
	b.send(a.m, "again")
	if a.got() != "again" {
		t.Error("a restored link does not work")
	}
	if n.bytes("a", "b") != 14*2+4+6 || n.bytes("b", "a") != 14+5 {
		t.Errorf("counted %d and %d bytes", n.bytes("a", "b"), n.bytes("b", "a"))
	}
}

func TestGroups(t *testing.T) {
	for in, want := range map[string]string{
		"centos":                    "centos|alpine,ubuntu,arch,cloud",
		"cloud":                     "cloud|centos,alpine,ubuntu,arch",
		"centos,alpine ubuntu,arch": "centos,alpine|ubuntu,arch",
		"all":                       "centos,alpine,ubuntu,arch,cloud|centos,alpine,ubuntu,arch,cloud",
		"centos centos":             "", "debian": "", "a b c": "", "": "",
	} {
		a, b, err := groups(strings.Fields(in))
		if got := strings.Join(a, ",") + "|" + strings.Join(b, ","); want == "" != (err != nil) || err == nil && got != want {
			t.Errorf("%q: %s, %v", in, got, err)
		}
	}
}

func TestShift(t *testing.T) {
	for in, want := range map[string]time.Duration{"+90m": 90 * time.Minute, "-2d": -48 * time.Hour, "1h30m": 90 * time.Minute, "now": 0} {
		if d, exact, err := shift(in); err != nil || d != want || exact != (in == "now") {
			t.Errorf("%s: %v %t %v", in, d, exact, err)
		}
	}
	for _, in := range []string{"", "tomorrow", "5", "d"} {
		if _, _, err := shift(in); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}

// ledger builds entries from "machine/process event step", one second apart.
func ledger(lines ...string) (out []Entry) {
	at := time.Unix(1000, 0)
	for _, l := range lines {
		f := strings.Fields(l)
		m, p, _ := strings.Cut(f[0], "/")
		e := Entry{At: at, Machine: m, Process: p, Session: "s", Path: "lead", Event: f[1]}
		if len(f) > 2 {
			e.Step = int(f[2][0] - '0')
		}
		if len(f) > 3 {
			e.Path = f[3]
		}
		out = append(out, e)
		at = at.Add(time.Second)
	}
	return
}

func TestVerify(t *testing.T) {
	for name, c := range map[string]struct {
		entries []Entry
		agents  int
		done    int
		moves   int
		problem string // "" for none
	}{
		"undisturbed":     {ledger("a/1 start 2", "a/1 begin 0", "a/1 end 0", "a/1 begin 1", "a/1 end 1", "a/1 done 2"), 1, 1, 0, ""},
		"moved":           {ledger("a/1 start 2", "a/1 begin 0", "a/1 end 0", "b/2 begin 1", "b/2 end 1", "b/2 done 2"), 1, 1, 1, ""},
		"cut in a step":   {ledger("a/1 start 1", "a/1 begin 0", "b/2 begin 0", "b/2 end 0", "b/2 done 1"), 1, 1, 1, ""},
		"it had happened": {ledger("a/1 start 1", "a/1 begin 0", "b/2 end 0", "b/2 done 1"), 1, 1, 1, ""},
		"a result lost":   {ledger("a/1 start 2", "a/1 begin 0", "a/1 end 0", "b/2 begin 0"), 1, 0, 1, "step 0 ran again on b"},
		"two at once":     {ledger("a/1 start 2", "a/1 begin 0", "b/2 begin 0", "a/1 end 0"), 1, 0, 1, "end step 0 on a, after b had taken over"},
		"a step left out": {ledger("a/1 start 3", "a/1 begin 0", "a/1 end 0", "a/1 begin 2"), 1, 0, 0, "step 1 never ended"},
		"begun anew":      {ledger("a/1 start 2", "a/1 begin 0", "a/1 end 0", "b/2 start 2"), 1, 0, 1, "from the beginning"},
		"both there":      {ledger("a/1 here", "a/1 begin 0", "b/2 here", "b/2 begin 0", "a/1 gone"), 1, 0, 1, "started on b while it was still running on a"},
		"one after other": {ledger("a/1 here", "a/1 begin 0", "a/1 gone", "b/2 here", "b/2 begin 0", "b/2 gone"), 1, 0, 1, ""},
		"never gone":      {ledger("a/1 here", "b/2 here"), 1, 0, 0, "while it was still running on a"},
		"said again":      {ledger("a/1 start 1", "a/1 begin 0", "a/1 end 0", "b/2 end 0", "b/2 done 1"), 1, 1, 1, ""},
		"with a subagent": {ledger("a/1 start 1", "a/3 start 1 lead/x", "a/1 begin 0", "a/3 begin 0 lead/x", "a/1 end 0"), 2, 0, 0, ""},
	} {
		f := verify(c.entries)
		if f.Agents != c.agents || f.Done != c.done || f.Moves != c.moves {
			t.Errorf("%s: %+v", name, f)
		}
		if (len(f.Problems) == 0) != (c.problem == "") || c.problem != "" && !strings.Contains(f.String(), c.problem) {
			t.Errorf("%s: %s", name, f)
		}
	}
	// The end of a process may be noticed a moment after its successor came.
	close := ledger("a/1 here", "b/2 here", "a/1 gone")
	close[2].At = close[1].At.Add(100 * time.Millisecond)
	if f := verify(close); len(f.Problems) > 0 {
		t.Error(f)
	}
	// An agent that got no answer says the same thing again.
	twice := ledger("a/1 start 0", "a/1 done 0", "a/1 done 0")
	if f := verify(twice); len(f.Problems) != 1 {
		t.Error("one process finished twice:", f)
	}
	twice[1].ID, twice[2].ID = "x", "x"
	if f := verify(twice); len(f.Problems) > 0 || f.Done != 1 {
		t.Error(f)
	}
	if f := verify(ledger("a/1 start 2", "a/1 begin 0", "b/2 begin 0")); f.LongestMove != time.Second {
		t.Errorf("the move took %v", f.LongestMove)
	}
	if o := open(ledger("a/1 start 2", "a/2 start 1 lead/x", "a/1 done 2")); len(o) != 0 {
		t.Errorf("open, although the lead is done: %q", o)
	}
	if o := open(ledger("a/1 start 2", "a/2 start 1 lead/x")); !slices.Equal(o, []string{"s lead/x: start step 1 on a", "s lead: start step 2 on a"}) {
		t.Errorf("open: %q", o)
	}
}

// An agent's tools give a command an input that stays open and silent. The
// command must end all the same.
func TestRunWithASilentInput(t *testing.T) {
	a, b := net.Pipe()
	labd := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("\x01\x00\x00\x00\x03hi\n"))
		w.Write([]byte("\x03\x00\x00\x00\x017"))
	})
	go pipe.Serve(context.Background(), pipe.New(a, a, func() { a.Close() }), labd)
	l := &laboratory{machines: map[string]*machine{"arch": {link: pipe.Transport(pipe.New(b, b, func() { b.Close() }))}}}
	c := client{dir: t.TempDir()}
	ln, err := net.Listen("unix", filepath.Join(c.dir, "lab.sock"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/run", l.run)
	go http.Serve(ln, mux)
	silent, _ := io.Pipe()
	var out bytes.Buffer
	done := make(chan bool)
	go func() {
		defer close(done)
		if code, err := c.exec("arch", `{"Args": ["true"]}`, silent, &out, io.Discard); code != 7 || err != nil || out.String() != "hi\n" {
			t.Errorf("exit %d, %v, output %q", code, err, out.String())
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the command ended, but lab run waits for its input")
	}
}
