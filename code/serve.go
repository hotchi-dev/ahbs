package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	patience = 50 * time.Second // for one answer. Harnesses give up after a minute
	idle     = 5 * time.Minute  // then a language server is stopped
)

// language says how to start a server and what belongs to it.
type language struct {
	name    string
	argv    []string
	files   []string // endings of its files
	project []string // files that describe a project
	options map[string]any
}

var languages = []language{
	{"Go", []string{"gopls"}, []string{".go"}, []string{"go.mod", "go.work"}, nil},
	// Without checkOnSave it does not run cargo in the background, which would take
	// cores and the lock of the target folder from the lead's own builds.
	{"Rust", []string{"rust-analyzer"}, []string{".rs"}, []string{"Cargo.toml", "Cargo.lock"}, map[string]any{"checkOnSave": false, "cachePriming": map[string]any{"enable": false},
		"cargo": map[string]any{"targetDir": true}, "files": map[string]any{"exclude": []string{"vendor", "target"}}}},
	{"Python", []string{"ty", "server"}, []string{".py", ".pyi"}, []string{"pyproject.toml", "ty.toml"}, nil},
	{"TypeScript", []string{"tsc", "--lsp", "--stdio"}, []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}, []string{"tsconfig.json", "package.json"}, nil},
}

func languageOf(file string) (language, error) {
	for _, l := range languages {
		if slices.Contains(l.files, filepath.Ext(file)) {
			return l, nil
		}
	}
	return language{}, fmt.Errorf("%s is no Go, Rust, Python or TypeScript file", file)
}

type pool struct {
	mu   sync.Mutex
	all  map[string]*lsp
	used time.Time
	busy int
}

func serve() error {
	d, err := place()
	if err != nil {
		return err
	}
	os.Remove(d + "/sock")
	l, err := net.Listen("unix", d+"/sock")
	if err != nil {
		return err
	}
	// When memory runs out, this goes before the lead's own work.
	os.WriteFile("/proc/self/oom_score_adj", []byte("800"), 0)
	p := &pool{all: map[string]*lsp{}, used: time.Now()}
	go func() {
		for range time.Tick(10 * time.Second) {
			if p.tidy(time.Now()) {
				l.Close()
				return
			}
		}
	}()
	for {
		c, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return nil
		} else if err != nil {
			return err
		}
		go func() {
			defer c.Close()
			var q request
			if json.NewDecoder(c).Decode(&q) != nil {
				return
			}
			var a reply
			text, err := p.answer(q)
			if a.Text = text; err != nil {
				a.Error = err.Error()
			}
			json.NewEncoder(c).Encode(a)
		}()
	}
}

// tidy stops servers nobody has asked for a while. It says when none is left and
// this process may end too.
func (p *pool) tidy(now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, s := range p.all {
		if s.over() || p.busy == 0 && now.Sub(s.used) > idle {
			s.stop()
			delete(p.all, k)
		}
	}
	return p.busy == 0 && len(p.all) == 0 && now.Sub(p.used) > idle
}

func (p *pool) get(root string, l language) (*lsp, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	k := l.name + " " + root
	if s := p.all[k]; s != nil && !s.over() {
		s.used = time.Now()
		return s, nil
	}
	s, err := start(root, l)
	if err == nil {
		p.all[k] = s
	}
	return s, err
}

func (p *pool) answer(q request) (string, error) {
	p.mu.Lock()
	p.busy++
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.busy--
		p.used = time.Now()
		p.mu.Unlock()
	}()
	if q.Args.File == "" {
		return "", errors.New("name a file")
	}
	file := q.Args.File
	if !filepath.IsAbs(file) {
		file = filepath.Join(q.Root, file)
	}
	if rel, err := filepath.Rel(q.Root, file); err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("%s is not in the project", q.Args.File)
	}
	if _, err := os.Stat(file); err != nil {
		return "", fmt.Errorf("there is no %s", q.Args.File)
	}
	l, err := languageOf(file)
	if err != nil {
		return "", err
	}
	s, err := p.get(q.Root, l)
	if err != nil {
		return "", err
	}
	ctx, stop := context.WithTimeout(context.Background(), patience)
	defer stop()
	text, err := s.answer(ctx, q.Tool, file, q.Args)
	if ctx.Err() != nil {
		return "", fmt.Errorf("the %s server is still reading the project. Ask again in a moment", l.name)
	}
	if err != nil && s.over() {
		err = fmt.Errorf("the %s server ended: %s", l.name, s.last())
	}
	return text, err
}
