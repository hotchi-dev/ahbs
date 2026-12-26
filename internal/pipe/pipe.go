// Package pipe runs HTTP/2 over a process's stdin and stdout. The launcher
// uses it to serve a sandbox that has no network and no key of its own.
package pipe

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"
)

// Conn is a connection made of two streams.
type Conn struct {
	in   io.Reader
	out  io.Writer
	stop func()
	once sync.Once
	done chan struct{}
}

// New joins two streams. stop, which may be nil, runs once when either side
// closes the connection.
func New(in io.Reader, out io.Writer, stop func()) *Conn {
	return &Conn{in: in, out: out, stop: stop, done: make(chan struct{})}
}

func (c *Conn) Read(b []byte) (int, error) {
	n, err := c.in.Read(b)
	if err != nil {
		c.Close()
	}
	return n, err
}

func (c *Conn) Write(b []byte) (int, error) {
	n, err := c.out.Write(b)
	if err != nil {
		c.Close()
	}
	return n, err
}

func (c *Conn) Close() error {
	c.once.Do(func() {
		close(c.done)
		if c.stop != nil {
			c.stop()
		}
	})
	return nil
}

// Done is closed with the connection.
func (c *Conn) Done() <-chan struct{} { return c.done }

type addr struct{}

func (addr) Network() string { return "pipe" }
func (addr) String() string  { return "pipe" }

func (*Conn) LocalAddr() net.Addr              { return addr{} }
func (*Conn) RemoteAddr() net.Addr             { return addr{} }
func (*Conn) SetDeadline(time.Time) error      { return nil }
func (*Conn) SetReadDeadline(time.Time) error  { return nil }
func (*Conn) SetWriteDeadline(time.Time) error { return nil }

func h2() *http.Protocols {
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	return p
}

// A dead link has to be noticed: neither end sees a cable being pulled.
var settings = &http.HTTP2Config{SendPingTimeout: 20 * time.Second, PingTimeout: 20 * time.Second, MaxConcurrentStreams: 1000,
	MaxReceiveBufferPerConnection: 16 << 20, MaxReceiveBufferPerStream: 4 << 20}

type listener struct {
	c    *Conn
	once sync.Once
}

func (l *listener) Accept() (c net.Conn, err error) {
	l.once.Do(func() { c = l.c })
	if c == nil {
		<-l.c.done
		return nil, net.ErrClosed
	}
	return c, nil
}
func (l *listener) Addr() net.Addr { return addr{} }
func (l *listener) Close() error   { return l.c.Close() }

// Serve answers requests from the other end until the connection closes.
func Serve(ctx context.Context, c *Conn, h http.Handler) error {
	s := &http.Server{Handler: h, Protocols: h2(), HTTP2: settings, ErrorLog: log.New(io.Discard, "", 0)}
	defer context.AfterFunc(ctx, func() { c.Close(); s.Close() })()
	if err := s.Serve(&listener{c: c}); !errors.Is(err, net.ErrClosed) && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return ctx.Err()
}

// Transport sends requests to the other end, whatever host they name. It never
// redials: once the connection closes, every request fails.
func Transport(c *Conn) http.RoundTripper {
	var once sync.Once
	return oneHost{&http.Transport{Protocols: h2(), HTTP2: settings, DisableCompression: true, MaxConnsPerHost: 1,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			var n net.Conn
			once.Do(func() { n = c })
			if n == nil {
				return nil, net.ErrClosed
			}
			return n, nil
		}}}
}

// oneHost keeps http.Transport from opening a connection per host. The name
// the request was for still arrives in its Host.
type oneHost struct{ t *http.Transport }

func (o oneHost) RoundTrip(r *http.Request) (*http.Response, error) {
	q := r.Clone(r.Context())
	if q.Host == "" {
		q.Host = r.URL.Host
	}
	q.URL.Scheme, q.URL.Host = "http", "pipe"
	return o.t.RoundTrip(q)
}
