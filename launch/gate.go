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
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
	"github.com/hotchi-dev/ahbs/usage"
)

// gate answers everything one sandbox asks of the outside. It adds the key to
// model requests, so the sandbox never has one, and only passes the models the
// session may use. Web traffic may only go to public addresses.
type gate struct {
	judges  *gate          // with their own models and record
	open    atomic.Int64   // requests to models under way
	allowed []string       // models
	deny    []string       // web hosts
	denyNet []netip.Prefix // web addresses
	models  http.Handler
	dial    func(ctx context.Context, address string) (net.Conn, error)
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	log     func(kind string, line any) error // a nil line only writes what is waiting
	room    *room                             // memory for requests
	busy    *room                             // answers under way

	mu   sync.Mutex
	last time.Time // when a model last finished an answer
}

// room limits what one session's requests may hold in the launcher's memory,
// which all sessions share. Requests that do not fit wait.
type room struct {
	mu   sync.Mutex
	free int64
	wake chan struct{}
}

const (
	largest     = 48 << 20 // one request
	perSession  = 64 << 20 // all requests of a session together
	mostAnswers = 32       // at the same time
	mostRefused = 1000     // refusals and visits worth a line in the log
	mostVisits  = 50000
	longestName = 200 // in a log
)

func newRoom(n int64) *room { return &room{free: n, wake: make(chan struct{})} }

func (r *room) take(ctx context.Context, n int64) error {
	for {
		r.mu.Lock()
		if r.free >= n {
			r.free -= n
			r.mu.Unlock()
			return nil
		}
		wake := r.wake
		r.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (r *room) give(n int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.free += n
	close(r.wake)
	r.wake = make(chan struct{})
}

// readKey takes a file with just the key, or JSON with an apiKey field.
func readKey(e round.Endpoint) (string, error) {
	if e.URL == "" || e.KeyFile == "" {
		return "", errors.New("the config needs models.url and models.key_file")
	}
	b, err := os.ReadFile(expand(e.KeyFile))
	if err != nil {
		return "", err
	}
	var v struct{ APIKey string }
	if json.Unmarshal(b, &v) == nil && v.APIKey != "" {
		return v.APIKey, nil
	}
	key := strings.TrimSpace(string(b))
	if key == "" || strings.ContainsAny(key, " \n{") {
		return "", fmt.Errorf("%s holds neither a key nor JSON with apiKey", e.KeyFile)
	}
	return key, nil
}

func newGate(e round.Endpoint, key string, allowed, deny []string, dir string) (*gate, error) {
	u, err := url.Parse(strings.TrimSuffix(strings.TrimSuffix(e.URL, "/"), "/v1"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("models.url %q is not an address", e.URL)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy, tr.DisableCompression = nil, true // so the meter can read the answers
	g := &gate{allowed: allowed, room: newRoom(perSession), busy: newRoom(mostAnswers), dial: func(ctx context.Context, a string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", a)
	}, resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}}
	for _, d := range deny {
		if a, err := netip.ParseAddr(d); err == nil {
			g.denyNet = append(g.denyNet, netip.PrefixFrom(a, a.BitLen()))
		} else if p, err := netip.ParsePrefix(d); err == nil {
			g.denyNet = append(g.denyNet, p)
		} else {
			g.deny = append(g.deny, strings.ToLower(d))
		}
	}
	before, err := calls(filepath.Join(dir, "models.jsonl")) // of an earlier launcher
	if err != nil {
		return nil, err
	}
	for _, c := range before {
		g.answered(c)
	}
	g.models = &httputil.ReverseProxy{Transport: tr, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(u)
			p.Out.Host = u.Host
			for _, h := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Cookie", "Proxy-Authorization", "Accept-Encoding"} {
				p.Out.Header.Del(h)
			}
			q := p.Out.URL.Query()
			for _, k := range []string{"key", "auth_token", "api_key", "access_token"} {
				q.Del(k)
			}
			p.Out.URL.RawQuery = q.Encode()
			p.Out.Header.Set("Authorization", "Bearer "+key)
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "the model service is unavailable, try again", http.StatusServiceUnavailable)
		}}
	var mu sync.Mutex
	lines, waiting := map[string]int{}, map[string][]byte{}
	g.log = func(kind string, line any) error {
		mu.Lock()
		defer mu.Unlock()
		// A session could fill this computer's disk with requests that cost
		// it nothing. Real model calls always count.
		if c, ok := line.(call); !ok || c.Status >= 400 {
			if lines[kind]++; lines[kind] > map[string]int{"models": mostRefused, "web": mostVisits}[kind] {
				return nil
			}
		}
		if line != nil {
			b, _ := json.Marshal(line)
			waiting[kind] = append(append(waiting[kind], b...), '\n')
		}
		left, err := appendTo(filepath.Join(dir, kind+".jsonl"), waiting[kind])
		waiting[kind] = append([]byte(nil), left...) // tried again with the next line
		return err
	}
	return g, nil
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Host {
	case "hello":
	case "models":
		g.model(w, r)
	case "judge": // counted on their own, not as the lead's
		if g.judges == nil {
			http.Error(w, "there are no judges", http.StatusForbidden)
			return
		}
		g.judges.model(w, r)
	case "web":
		g.web(w, r)
	default:
		http.Error(w, "unknown service", http.StatusNotFound)
	}
}

var gemini = regexp.MustCompile(`^/v1beta/models/([a-z0-9.\-]+):(generateContent|streamGenerateContent|countTokens)$`)

// searcher is the small model behind Antigravity's own web search. The other
// harnesses search within their lead's requests, so without it only Gemini
// leads could not search. It may search for them, and nothing else.
const searcher = "gemini-3.1-flash-lite"

// Its price is not in usage/rates.json, which is part of the sandbox image: a
// round's images must not change while it runs. Same source, 2026-12-26.
func init() {
	usage.Pinned.Models[searcher] = usage.Rate{Input: 0.25, CacheRead: 0.025, CacheWrite: 0.25, CacheWriteLong: 0.25, Output: 1.5}
}

// searches says whether a Gemini request has web search as its only tool.
func searches(body []byte) bool {
	var v struct{ Tools []map[string]json.RawMessage }
	return json.Unmarshal(body, &v) == nil && len(v.Tools) == 1 && len(v.Tools[0]) == 1 && v.Tools[0]["googleSearch"] != nil
}

// call is one line of models.jsonl.
type call struct {
	At      time.Time
	Path    string
	Model   string `json:",omitempty"`
	Status  int
	Seconds float64
	Bytes   int64
	Tokens  *usage.Tokens `json:",omitempty"`
	Cut     bool          `json:",omitempty"` // it ended before the model was done
}

// answer says whether this was a model at work, not a list or an estimate.
func (c call) answer() bool {
	return c.Model != "" && c.Status == http.StatusOK && !strings.Contains(strings.ToLower(c.Path), "count")
}

// answered notes when a model was last at work for the session.
func (g *gate) answered(c call) {
	if end := c.At.Add(time.Duration(c.Seconds * float64(time.Second))); c.answer() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if end.After(g.last) {
			g.last = end
		}
	}
}

// asked is how many requests to models are under way.
func (g *gate) asked() int64 { return g.open.Load() }

func (g *gate) lastAnswer() time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.last
}

func short(s string) string { return s[:min(len(s), longestName)] }

type counter struct {
	http.ResponseWriter
	status int
	n      int64
	meter  meter
}

func (c *counter) WriteHeader(s int) { c.status = s; c.ResponseWriter.WriteHeader(s) }
func (c *counter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	c.meter.Write(b[:n])
	return n, err
}
func (c *counter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

func (g *gate) model(w http.ResponseWriter, r *http.Request) {
	g.open.Add(1)
	defer g.open.Add(-1)
	c := &counter{ResponseWriter: w, status: http.StatusOK}
	l := call{At: time.Now().UTC(), Path: short(r.URL.Path)}
	defer func() {
		l.Status, l.Bytes, l.Seconds = c.status, c.n, time.Since(l.At).Seconds()
		if l.answer() {
			t, whole := c.meter.total()
			if t != (usage.Tokens{}) {
				l.Tokens = &t
			}
			l.Cut = !whole
			g.answered(l)
		}
		l.Model = short(l.Model)
		g.log("models", l)
	}()
	if r.Method == http.MethodGet && (r.URL.Path == "/v1/models" || r.URL.Path == "/v1beta/models") {
		c.meter.off = true
		g.models.ServeHTTP(c, r)
		return
	}
	m := gemini.FindStringSubmatch(r.URL.Path)
	known := slices.Contains([]string{"/v1/messages", "/v1/messages/count_tokens", "/v1/responses", "/v1/responses/compact"}, r.URL.Path)
	if r.Method != http.MethodPost || !known && m == nil {
		http.Error(c, "not available in this event", http.StatusNotFound)
		return
	}
	if m != nil {
		l.Model = m[1]
	}
	search := l.Model == searcher && m[2] == "generateContent" && slices.ContainsFunc(g.allowed, func(a string) bool { return strings.HasPrefix(a, "gemini-") })
	if m == nil || search {
		size := r.ContentLength
		if size < 0 {
			size = largest
		}
		if size > largest {
			http.Error(c, "the request is too large", http.StatusRequestEntityTooLarge)
			return
		}
		if g.room.take(r.Context(), size) != nil {
			return
		}
		give := sync.OnceFunc(func() { g.room.give(size) })
		defer give()
		body, err := io.ReadAll(io.LimitReader(r.Body, size+1))
		if err != nil || int64(len(body)) > size {
			http.Error(c, "could not read the request", http.StatusBadRequest)
			return
		}
		if search {
			search = searches(body)
		} else if l.Model, err = modelIn(body); err != nil {
			http.Error(c, err.Error(), http.StatusBadRequest)
			return
		}
		// Sending closes the body. An answer can take minutes, and needs no room.
		r.Body, r.ContentLength = &sent{from: bytes.NewReader(body), done: give}, int64(len(body))
	}
	if !search && !slices.Contains(g.allowed, l.Model) {
		http.Error(c, "this session may only use "+strings.Join(g.allowed, ", "), http.StatusForbidden)
		return
	}
	if g.busy.take(r.Context(), 1) != nil {
		return
	}
	defer g.busy.give(1)
	g.models.ServeHTTP(c, r)
}

// sent is a request body that lets go of its memory, and only then of the room
// for it, as soon as it is on its way.
type sent struct {
	mu   sync.Mutex
	from *bytes.Reader
	done func()
}

func (s *sent) Read(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.from == nil {
		return 0, http.ErrBodyReadAfterClose
	}
	return s.from.Read(b)
}

func (s *sent) Close() error {
	s.mu.Lock()
	s.from = nil
	s.mu.Unlock()
	s.done()
	return nil
}

// modelIn reads the top-level model field. A request that names two, in
// whatever case, is refused: the service might not pick the one that was
// checked.
func modelIn(body []byte) (name string, err error) {
	d := json.NewDecoder(bytes.NewReader(body))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return "", errors.New("the request is not a JSON object")
	}
	n := 0
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return "", errors.New("the request is not valid JSON")
		}
		if field, ok := k.(string); ok && strings.EqualFold(field, "model") {
			if n++; field != "model" {
				return "", errors.New("the request must name one model")
			}
			if err := d.Decode(&name); err != nil {
				return "", errors.New("model is not a name")
			}
			continue
		}
		var skip json.RawMessage
		if err := d.Decode(&skip); err != nil {
			return "", errors.New("the request is not valid JSON")
		}
	}
	if n != 1 {
		return "", errors.New("the request must name one model")
	}
	return name, nil
}

var private = func() (p []netip.Prefix) {
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "fec0::/10"} {
		p = append(p, netip.MustParsePrefix(s))
	}
	return
}()

func public(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !slices.ContainsFunc(private, func(p netip.Prefix) bool { return p.Contains(a) })
}

// reach resolves a host once and returns addresses that are all public, so a
// name cannot point somewhere else between the check and the connection.
func (g *gate) reach(ctx context.Context, hostport string) ([]string, error) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil || port != "443" {
		return nil, errors.New("only port 443 is available")
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return nil, errors.New("use a host name")
	}
	for _, d := range g.deny {
		if host == d || strings.HasSuffix(host, "."+d) {
			return nil, errors.New("this host is not available in this event")
		}
	}
	addrs, err := g.resolve(ctx, host)
	if err != nil {
		return nil, errors.New("no such host")
	}
	var out []string
	for _, a := range addrs {
		if !public(a) {
			return nil, errors.New("only public addresses are available")
		}
		if slices.ContainsFunc(g.denyNet, func(p netip.Prefix) bool { return p.Contains(a.Unmap()) }) {
			return nil, errors.New("this host is not available in this event")
		}
		out = append(out, net.JoinHostPort(a.Unmap().String(), port))
	}
	return out, nil
}

func (g *gate) web(w http.ResponseWriter, r *http.Request) {
	type visit struct {
		At      time.Time
		Host    string
		Problem string `json:",omitempty"`
		In, Out int64
		Seconds float64
	}
	v := visit{At: time.Now().UTC(), Host: short(strings.TrimPrefix(r.URL.Path, "/"))}
	defer func() { v.Seconds = time.Since(v.At).Seconds(); g.log("web", v) }()
	addrs, err := g.reach(r.Context(), strings.TrimPrefix(r.URL.Path, "/"))
	if err != nil {
		v.Problem = err.Error()
		http.Error(w, v.Problem, http.StatusForbidden)
		return
	}
	var c net.Conn
	for _, a := range addrs {
		if c, err = g.dial(r.Context(), a); err == nil {
			break
		}
	}
	if c == nil {
		v.Problem = "no connection"
		http.Error(w, v.Problem, http.StatusBadGateway)
		return
	}
	defer c.Close()
	defer context.AfterFunc(r.Context(), func() { c.Close() })()
	out := http.NewResponseController(w)
	w.WriteHeader(http.StatusOK)
	out.Flush()
	sent := make(chan int64, 1)
	go func() {
		n, _ := io.Copy(c, r.Body)
		if t, ok := c.(*net.TCPConn); ok {
			t.CloseWrite()
		}
		sent <- n
	}()
	buf := make([]byte, 64<<10)
	for {
		n, err := c.Read(buf)
		if n > 0 {
			if _, e := w.Write(buf[:n]); e != nil {
				break
			}
			v.In += int64(n)
			out.Flush()
		}
		if err != nil {
			break
		}
	}
	c.Close()
	select {
	case v.Out = <-sent:
	case <-time.After(time.Second): // the other side has not closed yet
	}
}

// appendTo returns what it could not write.
func appendTo(path string, b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return b, err
	}
	n, err := f.Write(b)
	return b[n:], errors.Join(err, f.Close())
}
