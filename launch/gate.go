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
	"time"

	"github.com/hotchi-dev/ahbs/internal/round"
)

// gate answers everything one sandbox asks of the outside. It adds the key to
// model requests, so the sandbox never has one, and only passes the models the
// session may use. Web traffic may only go to public addresses.
type gate struct {
	allowed []string // models
	deny    []string // web hosts
	models  http.Handler
	dial    func(ctx context.Context, address string) (net.Conn, error)
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	log     func(kind string, line any)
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
	tr.Proxy = nil
	g := &gate{allowed: allowed, deny: deny, dial: func(ctx context.Context, a string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", a)
	}, resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}}
	g.models = &httputil.ReverseProxy{Transport: tr, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(u)
			p.Out.Host = u.Host
			for _, h := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Cookie", "Proxy-Authorization"} {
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
	g.log = func(kind string, line any) {
		b, _ := json.Marshal(line)
		mu.Lock()
		defer mu.Unlock()
		f, err := os.OpenFile(filepath.Join(dir, kind+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			f.Write(append(b, '\n'))
			f.Close()
		}
	}
	return g, nil
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Host {
	case "hello":
	case "models":
		g.model(w, r)
	case "web":
		g.web(w, r)
	default:
		http.Error(w, "unknown service", http.StatusNotFound)
	}
}

var gemini = regexp.MustCompile(`^/v1beta/models/([a-z0-9.\-]+):(generateContent|streamGenerateContent|countTokens)$`)

// call is one line of models.jsonl.
type call struct {
	At      time.Time
	Path    string
	Model   string `json:",omitempty"`
	Status  int
	Seconds float64
	Bytes   int64
}

type counter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (c *counter) WriteHeader(s int) { c.status = s; c.ResponseWriter.WriteHeader(s) }
func (c *counter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}
func (c *counter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

func (g *gate) model(w http.ResponseWriter, r *http.Request) {
	c := &counter{ResponseWriter: w, status: http.StatusOK}
	l := call{At: time.Now().UTC(), Path: r.URL.Path}
	defer func() {
		l.Status, l.Bytes, l.Seconds = c.status, c.n, time.Since(l.At).Seconds()
		g.log("models", l)
	}()
	if r.Method == http.MethodGet && (r.URL.Path == "/v1/models" || r.URL.Path == "/v1beta/models") {
		g.models.ServeHTTP(c, r)
		return
	}
	m := gemini.FindStringSubmatch(r.URL.Path)
	known := slices.Contains([]string{"/v1/messages", "/v1/messages/count_tokens", "/v1/responses", "/v1/responses/compact", "/v1/chat/completions"}, r.URL.Path)
	if r.Method != http.MethodPost || !known && m == nil {
		http.Error(c, "not available in this event", http.StatusNotFound)
		return
	}
	if m != nil {
		l.Model = m[1]
	} else {
		body, err := io.ReadAll(http.MaxBytesReader(c, r.Body, 128<<20))
		if err != nil {
			http.Error(c, "could not read the request", http.StatusBadRequest)
			return
		}
		if l.Model, err = modelIn(body); err != nil {
			http.Error(c, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	}
	if !slices.Contains(g.allowed, l.Model) {
		http.Error(c, "this session may only use "+strings.Join(g.allowed, ", "), http.StatusForbidden)
		return
	}
	g.models.ServeHTTP(c, r)
}

// modelIn reads the top-level model field. A request that names two is refused:
// the service might not pick the one that was checked.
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
		if k == "model" {
			n++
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
	for _, d := range g.deny {
		if d = strings.ToLower(d); host == d || strings.HasSuffix(host, "."+d) {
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
	v := visit{At: time.Now().UTC(), Host: strings.TrimPrefix(r.URL.Path, "/")}
	defer func() { v.Seconds = time.Since(v.At).Seconds(); g.log("web", v) }()
	addrs, err := g.reach(r.Context(), v.Host)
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
