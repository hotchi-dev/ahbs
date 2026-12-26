package main

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"sync"
)

// network is the switch between the machines. QEMU hands it every Ethernet
// frame, so it can cut any link without a machine noticing anything but
// silence, and it counts what goes over each.
type network struct {
	mu    sync.Mutex
	ports map[string]*port
	cut   map[pair]bool
	dark  map[string]bool // not on the network yet
	sent  map[pair]uint64 // bytes from one machine to another
}

// pair is a direction. A cut link is cut in both.
type pair struct{ From, To string }

type port struct {
	name string
	mac  [6]byte
	out  chan []byte
	done chan struct{}
}

const largestFrame = 65550 + 18 // QEMU may pass on frames larger than the wire has

func newNetwork() *network {
	return &network{ports: map[string]*port{}, cut: map[pair]bool{}, dark: map[string]bool{}, sent: map[pair]uint64{}}
}

// plug serves one machine's network card until the connection ends.
func (n *network) plug(name string, mac [6]byte, c net.Conn) error {
	p := &port{name: name, mac: mac, out: make(chan []byte, 2048), done: make(chan struct{})}
	n.mu.Lock()
	n.ports[name] = p
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		if n.ports[name] == p {
			delete(n.ports, name)
		}
		n.mu.Unlock()
		close(p.done)
		c.Close()
	}()
	go func() {
		w := bufio.NewWriterSize(c, 256<<10)
		for {
			select {
			case f := <-p.out:
				var size [4]byte
				binary.BigEndian.PutUint32(size[:], uint32(len(f)))
				w.Write(size[:])
				w.Write(f)
				if len(p.out) == 0 && w.Flush() != nil {
					return
				}
			case <-p.done:
				return
			}
		}
	}()
	r := bufio.NewReaderSize(c, 256<<10)
	for {
		var size [4]byte
		if _, err := io.ReadFull(r, size[:]); err != nil {
			return err
		}
		l := binary.BigEndian.Uint32(size[:])
		if l > largestFrame {
			return io.ErrUnexpectedEOF
		}
		f := make([]byte, l)
		if _, err := io.ReadFull(r, f); err != nil {
			return err
		}
		if l >= 14 {
			n.pass(p, f)
		}
	}
}

// pass delivers a frame to the machine it is for, or to all.
func (n *network) pass(from *port, f []byte) {
	n.mu.Lock()
	defer n.mu.Unlock()
	all := f[0]&1 == 1
	for _, to := range n.ports {
		if to == from || !all && [6]byte(f[:6]) != to.mac {
			continue
		}
		way := pair{from.name, to.name}
		if n.cut[way] || n.dark[from.name] || n.dark[to.name] {
			continue
		}
		select {
		case to.out <- f:
			n.sent[way] += uint64(len(f))
		default: // a busy switch drops, and TCP slows down
		}
	}
}

// link cuts or joins the links between every machine of a and every one of b.
func (n *network) link(a, b []string, cut bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, x := range a {
		for _, y := range b {
			if x == y {
				continue
			}
			for _, w := range []pair{{x, y}, {y, x}} {
				if cut {
					n.cut[w] = true
				} else {
					delete(n.cut, w)
				}
			}
		}
	}
}

// hide keeps a machine off the network, or lets it on.
func (n *network) hide(name string, yes bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.dark[name] = yes
}

func (n *network) isCut(a, b string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.cut[pair{a, b}]
}

func (n *network) bytes(a, b string) uint64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.sent[pair{a, b}]
}
