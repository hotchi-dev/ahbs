package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

type (
	position struct {
		Line      int `json:"line"`
		Character int `json:"character"`
	}
	span struct {
		Start position `json:"start"`
		End   position `json:"end"`
	}
	location struct {
		URI         string
		Range       span
		TargetURI   string // of a link
		TargetRange span   `json:"targetSelectionRange"`
	}
	symbol struct {
		Name, Detail   string
		Kind           int
		SelectionRange *span
		Range          span
		Location       *location
		Children       []symbol
		ContainerName  string
	}
	diagnostic struct {
		Range    span
		Severity int
		Message  string
		Source   string
	}
	failure struct {
		Code    int
		Message string
	}
	message struct {
		ID     json.RawMessage
		Method string
		Params json.RawMessage
		Result json.RawMessage
		Error  *failure
	}
	document struct {
		version int
		text    string
	}
)

func (f *failure) Error() string { return f.Message }

// lsp is a running language server.
type lsp struct {
	language
	root string
	cmd  *exec.Cmd
	in   io.WriteCloser
	ask  sync.Mutex // one question at a time
	used time.Time  // guarded by the pool
	pull bool       // it is asked for diagnostics, or else it sends them
	open map[string]*document
	seen map[string]time.Time // files on the disk

	mu     sync.Mutex
	next   int
	wait   map[int]chan message
	found  map[string][]diagnostic
	when   map[string]time.Time // the diagnostics came
	tasks  map[string]bool      // it reports progress on these
	calm   time.Time            // since when it has nothing to do
	status *bool                // rust-analyzer says itself when it is ready
	errs   []byte
	done   chan struct{}
}

type object = map[string]any

func start(root string, l language) (*lsp, error) {
	bin, err := exec.LookPath(l.argv[0])
	if err != nil {
		return nil, fmt.Errorf("there is no %s here", l.argv[0])
	}
	s := &lsp{language: l, root: root, used: time.Now(), open: map[string]*document{}, seen: map[string]time.Time{}, wait: map[int]chan message{},
		found: map[string][]diagnostic{}, when: map[string]time.Time{}, tasks: map[string]bool{}, calm: time.Now(), done: make(chan struct{})}
	s.cmd = exec.Command(bin, l.argv[1:]...)
	s.cmd.Dir = root
	s.cmd.Stderr = s
	if s.in, err = s.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	out, err := s.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := s.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		s.read(bufio.NewReader(out))
		s.cmd.Process.Kill()
		s.cmd.Wait()
		close(s.done)
	}()
	ctx, stop := context.WithTimeout(context.Background(), patience)
	defer stop()
	var got struct {
		Capabilities struct{ DiagnosticProvider any }
	}
	var folders []object
	options := object{}
	for k, v := range l.options {
		options[k] = v
	}
	projects := s.projects()
	for _, p := range projects {
		folders = append(folders, object{"uri": uri(p), "name": filepath.Base(p)})
	}
	if l.name == "Rust" {
		var manifests []string
		for _, p := range projects {
			manifests = append(manifests, p+"/Cargo.toml")
		}
		options["linkedProjects"] = manifests
	}
	s.options = options
	err = s.call(ctx, "initialize", object{"processId": os.Getpid(), "rootUri": uri(root), "workspaceFolders": folders, "initializationOptions": options, "capabilities": object{
		"general":      object{"positionEncodings": []string{"utf-16"}},
		"window":       object{"workDoneProgress": true},
		"experimental": object{"serverStatusNotification": true},
		"workspace":    object{"configuration": true, "workspaceFolders": true, "didChangeWatchedFiles": object{"dynamicRegistration": true}, "symbol": object{}},
		"textDocument": object{"documentSymbol": object{"hierarchicalDocumentSymbolSupport": true}, "hover": object{"contentFormat": []string{"markdown", "plaintext"}},
			"definition": object{"linkSupport": true}, "publishDiagnostics": object{}, "diagnostic": object{}, "synchronization": object{}}}}, &got)
	if err != nil {
		s.stop()
		return nil, fmt.Errorf("start %s: %w", l.argv[0], err)
	}
	s.pull = got.Capabilities.DiagnosticProvider != nil
	s.changed() // what is there now is not news
	return s, s.tell("initialized", object{})
}

// Write keeps the end of what the server says about itself.
func (s *lsp) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errs = append(s.errs, b...)
	s.errs = s.errs[max(0, len(s.errs)-600):]
	return len(b), nil
}

func (s *lsp) last() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.TrimSpace(string(s.errs))
}

func (s *lsp) over() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *lsp) stop() { s.cmd.Process.Kill() }

func (s *lsp) send(v object) error {
	v["jsonrpc"] = "2.0"
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err = fmt.Fprintf(s.in, "Content-Length: %d\r\n\r\n%s", len(b), b)
	return err
}

func (s *lsp) tell(method string, params any) error {
	return s.send(object{"method": method, "params": params})
}

// call asks until the server has an answer. While it reads a change it may refuse.
func (s *lsp) call(ctx context.Context, method string, params, into any) error {
	for {
		c := make(chan message, 1)
		s.mu.Lock()
		s.next++
		id := s.next
		s.wait[id] = c
		s.mu.Unlock()
		if err := s.send(object{"id": id, "method": method, "params": params}); err != nil {
			return err
		}
		var m message
		select {
		case m = <-c:
		case <-s.done:
			return errors.New("it ended")
		case <-ctx.Done():
			s.mu.Lock()
			delete(s.wait, id)
			s.mu.Unlock()
			s.tell("$/cancelRequest", object{"id": id})
			return ctx.Err()
		}
		if m.Error == nil {
			return json.Unmarshal(m.Result, into)
		}
		if m.Error.Code != -32801 && m.Error.Code != -32802 { // changed meanwhile, cancelled by the server
			return m.Error
		}
		select {
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *lsp) read(r *bufio.Reader) {
	for {
		n := -1
		for {
			l, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if l = strings.TrimSpace(l); l == "" {
				break
			}
			if k, v, _ := strings.Cut(l, ":"); strings.EqualFold(k, "content-length") {
				n, _ = strconv.Atoi(strings.TrimSpace(v))
			}
		}
		if n < 0 || n > 256<<20 {
			return
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(r, b); err != nil {
			return
		}
		var m message
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			s.send(object{"id": m.ID, "result": s.reply(m)})
		case m.Method != "":
			s.note(m)
		default:
			id, _ := strconv.Atoi(string(m.ID))
			s.mu.Lock()
			c := s.wait[id]
			delete(s.wait, id)
			s.mu.Unlock()
			if c != nil {
				c <- m
			}
		}
	}
}

// reply answers a question of the server.
func (s *lsp) reply(m message) any {
	switch m.Method {
	case "workspace/configuration":
		var p struct{ Items []struct{ Section string } }
		json.Unmarshal(m.Params, &p)
		out := make([]any, len(p.Items))
		for i, x := range p.Items {
			if x.Section == "rust-analyzer" {
				out[i] = s.options
			}
		}
		return out
	case "workspace/applyEdit":
		return object{"applied": false}
	}
	return nil
}

func (s *lsp) note(m message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch m.Method {
	case "textDocument/publishDiagnostics":
		var p struct {
			URI         string
			Diagnostics []diagnostic
		}
		if json.Unmarshal(m.Params, &p) == nil {
			s.found[path(p.URI)], s.when[path(p.URI)] = p.Diagnostics, time.Now()
		}
	case "$/progress":
		var p struct {
			Token json.RawMessage
			Value struct{ Kind string }
		}
		json.Unmarshal(m.Params, &p)
		switch k := string(p.Token); p.Value.Kind {
		case "begin":
			s.tasks[k] = true
		case "end":
			if delete(s.tasks, k); len(s.tasks) == 0 {
				s.calm = time.Now()
			}
		}
	case "experimental/serverStatus":
		var p struct{ Quiescent bool }
		json.Unmarshal(m.Params, &p)
		s.status = &p.Quiescent
	}
}

// ready waits until the server has read the project.
func (s *lsp) ready(ctx context.Context) error {
	for {
		s.mu.Lock()
		ok := len(s.tasks) == 0 && time.Since(s.calm) > 300*time.Millisecond
		if s.name == "Rust" {
			ok = s.status != nil && *s.status
		}
		s.mu.Unlock()
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.done:
			return errors.New("it ended")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// aside are folders with code that is not the project's own.
var aside = []string{".git", "target", "node_modules", "vendor", "dist", ".venv", "venv", "__pycache__", "skills", "care"}

func (s *lsp) walk(each func(p string, d fs.DirEntry)) {
	filepath.WalkDir(s.root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil
		case d.IsDir() && p != s.root && slices.Contains(aside, d.Name()):
			return filepath.SkipDir
		case d.Type().IsRegular():
			each(p, d)
		}
		return nil
	})
}

// projects are the folders with a project file that are not inside another one.
func (s *lsp) projects() (out []string) {
	s.walk(func(p string, d fs.DirEntry) {
		if d.Name() != s.project[0] {
			return
		}
		dir := filepath.Dir(p)
		if !slices.ContainsFunc(out, func(o string) bool { return strings.HasPrefix(dir+"/", o+"/") }) {
			out = slices.DeleteFunc(out, func(o string) bool { return strings.HasPrefix(o+"/", dir+"/") })
			out = append(out, dir)
		}
	})
	if len(out) == 0 {
		return []string{s.root}
	}
	return out
}

// changed lists what is new, different or gone on the disk since the last time.
func (s *lsp) changed() (out []object) {
	now := map[string]time.Time{}
	s.walk(func(p string, d fs.DirEntry) {
		if !slices.Contains(s.files, filepath.Ext(p)) && !slices.Contains(s.language.project, d.Name()) {
			return
		}
		if i, err := d.Info(); err == nil {
			now[p] = i.ModTime()
		}
	})
	for p, t := range now {
		if old, ok := s.seen[p]; !ok {
			out = append(out, object{"uri": uri(p), "type": 1})
		} else if !old.Equal(t) {
			out = append(out, object{"uri": uri(p), "type": 2})
		}
	}
	for p := range s.seen {
		if _, ok := now[p]; !ok {
			out = append(out, object{"uri": uri(p), "type": 3})
		}
	}
	s.seen = now
	return out
}

// follow brings the server up to date with the disk and opens the file in question.
func (s *lsp) follow(ctx context.Context, file string) error {
	if c := s.changed(); len(c) > 0 {
		if err := s.tell("workspace/didChangeWatchedFiles", object{"changes": c}); err != nil {
			return err
		}
	}
	if s.open[file] == nil {
		s.open[file] = &document{}
	}
	for p, d := range s.open {
		b, err := os.ReadFile(p)
		id := object{"uri": uri(p)}
		switch {
		case err != nil:
			delete(s.open, p)
			if d.version > 0 {
				err = s.tell("textDocument/didClose", object{"textDocument": id})
			}
		case d.version == 0:
			id["languageId"], id["version"], id["text"] = s.id(p), 1, string(b)
			d.version, d.text = 1, string(b)
			err = s.tell("textDocument/didOpen", object{"textDocument": id})
		case d.text != string(b):
			d.version++
			d.text = string(b)
			id["version"] = d.version
			s.mu.Lock()
			delete(s.when, p) // what it said is about the old text
			s.mu.Unlock()
			err = s.tell("textDocument/didChange", object{"textDocument": id, "contentChanges": []object{{"text": d.text}}})
		}
		if err != nil {
			return err
		}
	}
	return s.ready(ctx)
}

func (s *lsp) id(file string) string {
	switch filepath.Ext(file) {
	case ".tsx":
		return "typescriptreact"
	case ".jsx":
		return "javascriptreact"
	case ".js", ".mjs", ".cjs":
		return "javascript"
	}
	return strings.ToLower(s.name)
}

func (s *lsp) answer(ctx context.Context, tool, file string, a args) (string, error) {
	s.ask.Lock()
	defer s.ask.Unlock()
	if err := s.follow(ctx, file); err != nil {
		return "", err
	}
	doc := object{"uri": uri(file)}
	switch tool {
	case "symbols":
		if a.Query != "" {
			return s.search(ctx, a.Query)
		}
		var l []symbol
		if err := s.call(ctx, "textDocument/documentSymbol", object{"textDocument": doc}, &l); err != nil {
			return "", err
		}
		var out []string
		outline(l, "", &out)
		return list(out, "No symbols."), nil
	case "diagnostics":
		l, err := s.diagnostics(ctx, file)
		if err != nil {
			return "", err
		}
		var out []string
		for _, d := range l {
			word := map[int]string{1: "error", 2: "warning", 3: "note", 4: "hint"}[max(d.Severity, 1)]
			out = append(out, fmt.Sprintf("%s:%d: %s: %s", s.rel(file), d.Range.Start.Line+1, word, strings.TrimSpace(d.Message)))
		}
		return list(out, "No errors or warnings."), nil
	case "definition", "references", "hover":
	default:
		return "", fmt.Errorf("there is no tool %q", tool)
	}
	if a.Symbol == "" {
		return "", errors.New("name a symbol")
	}
	at, err := s.find(ctx, file, a)
	if err != nil {
		return "", err
	}
	q := object{"textDocument": doc, "position": at}
	if tool == "hover" {
		var h *struct{ Contents json.RawMessage }
		if err := s.call(ctx, "textDocument/hover", q, &h); err != nil {
			return "", err
		}
		if h == nil {
			return "Nothing is known about it.", nil
		}
		text := words(h.Contents)
		return text[:min(len(text), 6000)], nil
	}
	if tool == "references" {
		q["context"] = object{"includeDeclaration": true}
	}
	var raw json.RawMessage
	if err := s.call(ctx, "textDocument/"+tool, q, &raw); err != nil {
		return "", err
	}
	return s.places(raw)
}

func (s *lsp) search(ctx context.Context, query string) (string, error) {
	var l []symbol
	if err := s.call(ctx, "workspace/symbol", object{"query": query}, &l); err != nil {
		return "", err
	}
	var out []string
	for _, x := range l {
		if x.Location == nil {
			continue
		}
		p := path(x.Location.URI)
		rel := s.rel(p)
		if filepath.IsAbs(rel) || slices.ContainsFunc(strings.Split(rel, "/"), func(d string) bool { return slices.Contains(aside, d) }) {
			continue
		}
		out = append(out, fmt.Sprintf("%s:%d: %s %s", rel, x.Location.Range.Start.Line+1, kind(x.Kind), x.Name))
	}
	return list(out, "No symbol has this in its name."), nil
}

func (s *lsp) diagnostics(ctx context.Context, file string) ([]diagnostic, error) {
	if s.pull {
		var r struct{ Items []diagnostic }
		err := s.call(ctx, "textDocument/diagnostic", object{"textDocument": object{"uri": uri(file)}}, &r)
		return r.Items, err
	}
	for {
		s.mu.Lock()
		l, at := s.found[file], s.when[file]
		s.mu.Unlock()
		if !at.IsZero() && time.Since(at) > 300*time.Millisecond {
			return l, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.done:
			return nil, errors.New("it ended")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// find turns a line and a name into a position. Lines a model remembers are often
// a few off, so the nearest line that has the name counts.
func (s *lsp) find(ctx context.Context, file string, a args) (position, error) {
	name := a.Symbol
	if i := strings.LastIndexAny(name, ".:"); i >= 0 && i < len(name)-1 {
		name = name[i+1:]
	}
	lines := strings.Split(s.open[file].text, "\n")
	word := regexp.MustCompile(`(^|[^\pL\pN_])` + regexp.QuoteMeta(name) + `($|[^\pL\pN_])`)
	in := func(n int) (position, bool) {
		if n < 0 || n >= len(lines) {
			return position{}, false
		}
		m := word.FindStringSubmatchIndex(lines[n])
		if m == nil {
			return position{}, false
		}
		return position{n, len(utf16.Encode([]rune(lines[n][:m[3]])))}, true
	}
	if a.Line == 0 { // its definition in this file, or else the first use
		var l []symbol
		if err := s.call(ctx, "textDocument/documentSymbol", object{"textDocument": object{"uri": uri(file)}}, &l); err != nil {
			return position{}, err
		}
		if at := named(l, name); at != nil {
			if p, ok := in(at.Line); ok {
				return p, nil
			}
		}
		for n := range lines {
			if p, ok := in(n); ok {
				return p, nil
			}
		}
		return position{}, fmt.Errorf("%s does not name %s", s.rel(file), a.Symbol)
	}
	for off := range 11 {
		for _, n := range []int{a.Line - 1 - off, a.Line - 1 + off} {
			if p, ok := in(n); ok {
				return p, nil
			}
		}
	}
	return position{}, fmt.Errorf("%s is not near line %d of %s", a.Symbol, a.Line, s.rel(file))
}

func named(l []symbol, name string) *position {
	for _, x := range l {
		if x.Name == name || strings.HasSuffix(x.Name, "."+name) || strings.HasSuffix(x.Name, ")."+name) {
			if x.SelectionRange != nil {
				return &x.SelectionRange.Start
			}
			if x.Location != nil {
				return &x.Location.Range.Start
			}
		}
		if p := named(x.Children, name); p != nil {
			return p
		}
	}
	return nil
}

// places shows locations with the line that is there.
func (s *lsp) places(raw json.RawMessage) (string, error) {
	var l []location
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		raw = slices.Concat([]byte("["), raw, []byte("]"))
	}
	if err := json.Unmarshal(raw, &l); err != nil {
		return "", err
	}
	text := map[string][]string{}
	var out []string
	for _, x := range l {
		if x.TargetURI != "" {
			x.URI, x.Range = x.TargetURI, x.TargetRange
		}
		p, n := path(x.URI), x.Range.Start.Line
		if text[p] == nil {
			b, _ := os.ReadFile(p)
			text[p] = strings.Split(string(b), "\n")
		}
		line := ""
		if n < len(text[p]) {
			line = strings.TrimSpace(text[p][n])
		}
		out = append(out, fmt.Sprintf("%s:%d: %s", s.rel(p), n+1, line[:min(len(line), 200)]))
	}
	slices.Sort(out)
	return list(slices.Compact(out), "Nothing found."), nil
}

func outline(l []symbol, in string, out *[]string) {
	for _, x := range l {
		r := x.Range
		if x.Location != nil {
			r = x.Location.Range
		}
		*out = append(*out, strings.TrimRight(fmt.Sprintf("%s%d-%d %s %s %s", in, r.Start.Line+1, r.End.Line+1, kind(x.Kind), x.Name, x.Detail), " "))
		outline(x.Children, in+"  ", out)
	}
}

func kind(k int) string {
	names := []string{"", "file", "module", "namespace", "package", "class", "method", "property", "field", "constructor", "enum", "interface", "function", "variable",
		"constant", "string", "number", "boolean", "array", "object", "key", "null", "enum member", "struct", "event", "operator", "type parameter"}
	if k < 1 || k >= len(names) {
		return "symbol"
	}
	return names[k]
}

const most = 200

func list(l []string, none string) string {
	if len(l) == 0 {
		return none
	}
	if n := len(l); n > most {
		l = append(l[:most:most], fmt.Sprintf("and %d more", n-most))
	}
	return strings.Join(l, "\n")
}

// words takes the text out of the three forms that hover may have.
func words(raw json.RawMessage) string {
	var one struct{ Value string }
	var many []json.RawMessage
	var text string
	switch {
	case json.Unmarshal(raw, &text) == nil:
		return text
	case json.Unmarshal(raw, &many) == nil:
		var out []string
		for _, x := range many {
			out = append(out, words(x))
		}
		return strings.Join(out, "\n\n")
	}
	json.Unmarshal(raw, &one)
	return one.Value
}

func (s *lsp) rel(p string) string {
	if r, err := filepath.Rel(s.root, p); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return p
}

func uri(p string) string { return (&url.URL{Scheme: "file", Path: p}).String() }

func path(u string) string {
	if x, err := url.Parse(u); err == nil && x.Scheme == "file" {
		return x.Path
	}
	return u
}
