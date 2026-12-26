package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The test binary is also a language server, so that the tests need no real one. It
// refuses the first question after a change, as rust-analyzer does.
func TestMain(m *testing.M) {
	if os.Getenv("FAKE_LSP") != "" {
		fake(os.Getenv("FAKE_LSP"))
		return
	}
	os.Exit(m.Run())
}

func fake(mode string) {
	in := bufio.NewReader(os.Stdin)
	text, asked := map[string]string{}, 0
	send := func(v object) {
		v["jsonrpc"] = "2.0"
		b, _ := json.Marshal(v)
		fmt.Printf("Content-Length: %d\r\n\r\n%s", len(b), b)
	}
	for {
		n := 0
		for {
			l, err := in.ReadString('\n')
			if err != nil {
				return
			}
			if l = strings.TrimSpace(l); l == "" {
				break
			}
			fmt.Sscanf(l, "Content-Length: %d", &n)
		}
		b := make([]byte, n)
		io.ReadFull(in, b)
		var m struct {
			ID     json.RawMessage
			Method string
			Params struct {
				TextDocument   struct{ URI, Text string }
				ContentChanges []struct{ Text string }
				Position       position
				Changes        []struct{ URI string }
			}
		}
		json.Unmarshal(b, &m)
		u := m.Params.TextDocument.URI
		diagnose := func() {
			var d []object
			for i, l := range strings.Split(text[u], "\n") {
				if strings.Contains(l, "wrong") {
					d = append(d, object{"range": span{position{i, 0}, position{i, 1}}, "severity": 1, "message": "this is wrong"})
				}
			}
			send(object{"method": "textDocument/publishDiagnostics", "params": object{"uri": u, "diagnostics": d}})
		}
		answer := func(v any) { send(object{"id": m.ID, "result": v}) }
		switch m.Method {
		case "initialize":
			answer(object{"capabilities": object{}})
		case "initialized":
			send(object{"id": 900, "method": "workspace/configuration", "params": object{"items": []object{{"section": "x"}}}})
			send(object{"method": "$/progress", "params": object{"token": "t", "value": object{"kind": "begin"}}})
			time.Sleep(400 * time.Millisecond)
			send(object{"method": "$/progress", "params": object{"token": "t", "value": object{"kind": "end"}}})
		case "textDocument/didOpen":
			text[u] = m.Params.TextDocument.Text
			diagnose()
		case "textDocument/didChange":
			text[u] = m.Params.ContentChanges[0].Text
			asked = 0
			diagnose()
		case "textDocument/references":
			if asked++; asked == 1 {
				send(object{"id": m.ID, "error": object{"code": -32801, "message": "content modified"}})
				continue
			}
			if mode == "dies" {
				fmt.Fprintln(os.Stderr, "out of memory")
				os.Exit(1)
			}
			l := strings.Split(text[u], "\n")[m.Params.Position.Line]
			answer([]object{{"uri": u, "range": span{Start: m.Params.Position}}, {"uri": u, "range": span{Start: position{Line: 0}}}, {"uri": "file:///elsewhere/" + strconv.Itoa(len(l)), "range": span{}}})
		case "textDocument/documentSymbol":
			answer([]object{{"name": "main", "kind": 12, "range": span{position{2, 0}, position{4, 1}}, "selectionRange": span{Start: position{2, 5}}, "children": []object{{"name": "x", "kind": 13, "range": span{position{3, 0}, position{3, 1}}, "selectionRange": span{Start: position{3, 1}}}}}})
		case "textDocument/hover":
			answer(object{"contents": []any{"one", object{"language": "go", "value": "two " + strconv.Itoa(m.Params.Position.Character)}}})
		default:
			if len(m.ID) > 0 && m.Method != "" {
				answer(nil)
			}
		}
	}
}

func setup(t *testing.T, mode string) (*pool, string) {
	t.Helper()
	root, bin := t.TempDir(), t.TempDir()
	self, _ := os.Executable()
	os.WriteFile(filepath.Join(bin, "gopls"), []byte("#!/bin/sh\nFAKE_LSP="+mode+" exec "+self+"\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	os.WriteFile(root+"/go.mod", []byte("module x\n"), 0o644)
	os.WriteFile(root+"/main.go", []byte("package main\n\nfunc main() {\n\tx := \"\U0001F600\" + y\n}\n"), 0o644)
	p := &pool{all: map[string]*lsp{}, used: time.Now()}
	t.Cleanup(func() {
		for _, s := range p.all {
			s.stop()
			<-s.done
		}
	})
	return p, root
}

func TestQuestions(t *testing.T) {
	p, root := setup(t, "good")
	ask := func(tool string, a args) string {
		text, err := p.answer(request{root, tool, a})
		if err != nil {
			return "ERROR " + err.Error()
		}
		return text
	}
	for _, x := range []struct {
		tool string
		args
		want string
	}{
		{"symbols", args{File: "main.go"}, "3-5 function main\n  4-4 variable x"},
		{"references", args{File: "main.go", Symbol: "y", Line: 4}, "/elsewhere/16:1: \nmain.go:1: package main\nmain.go:4: x := \"\U0001F600\" + y"},
		{"hover", args{File: "main.go", Symbol: "y", Line: 4}, "one\n\ntwo 13"}, // an emoji is two units wide
		{"hover", args{File: "main.go", Symbol: "app.main"}, "one\n\ntwo 5"},
		{"hover", args{File: "main.go", Symbol: "y", Line: 1}, "one\n\ntwo 13"}, // the line was a few off
		{"hover", args{File: "main.go", Symbol: "z"}, "ERROR main.go does not name z"},
		{"diagnostics", args{File: "main.go"}, "No errors or warnings."},
		{"hover", args{File: "gone.go", Symbol: "x"}, "ERROR there is no gone.go"},
		{"hover", args{File: "../../etc/passwd", Symbol: "x"}, "ERROR ../../etc/passwd is not in the project"},
		{"symbols", args{File: "go.mod"}, "ERROR " + root + "/go.mod is no Go, Rust, Python or TypeScript file"},
		{"rename", args{File: "main.go", Symbol: "x"}, "ERROR there is no tool \"rename\""},
	} {
		if got := ask(x.tool, x.args); got != x.want {
			t.Errorf("%s %+v:\n%s\nwant\n%s", x.tool, x.args, got, x.want)
		}
	}
	os.WriteFile(root+"/main.go", []byte("package main\n\nfunc main() {\n\twrong x\n}\n"), 0o644)
	if got := ask("diagnostics", args{File: "main.go"}); got != "main.go:4: error: this is wrong" {
		t.Errorf("after a change: %s", got)
	}
	if len(p.all) != 1 {
		t.Errorf("%d servers for one language", len(p.all))
	}
}

func TestAServerThatEnds(t *testing.T) {
	p, root := setup(t, "dies")
	q := request{root, "references", args{File: "main.go", Symbol: "main"}}
	if _, err := p.answer(q); err == nil || !strings.Contains(err.Error(), "out of memory") {
		t.Errorf("%v", err)
	}
	q.Tool = "symbols"
	if text, err := p.answer(q); err != nil || !strings.Contains(text, "main") {
		t.Errorf("it was not started again: %v", err)
	}
}

func TestIdleServersStop(t *testing.T) {
	p, root := setup(t, "good")
	if _, err := p.answer(request{root, "symbols", args{File: "main.go"}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if p.tidy(now.Add(idle-time.Minute)) || len(p.all) != 1 {
		t.Error("stopped too early")
	}
	p.busy = 1
	if p.tidy(now.Add(2*idle)) || len(p.all) != 1 {
		t.Error("stopped while it was asked")
	}
	p.busy = 0
	if !p.tidy(now.Add(2*idle)) || len(p.all) != 0 {
		t.Error("still there")
	}
}

func TestSpeaks(t *testing.T) {
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"a","method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"hover","arguments":{"file":"a.go","line":3,"symbol":"x"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"hover","arguments":{"file":"bad"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"hover","arguments":{"line":"three"}}}`,
	}, "\n")
	var out strings.Builder
	err := speak(strings.NewReader(in), &out, func(name string, a args) (string, error) {
		if a.File == "bad" {
			return "", fmt.Errorf("no")
		}
		return fmt.Sprintf("%s %+v", name, a), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for l := range strings.Lines(out.String()) {
		var m struct{ ID, Result, Error json.RawMessage }
		if json.Unmarshal([]byte(l), &m) != nil {
			t.Fatal(l)
		}
		got[string(m.ID)] = string(m.Result) + string(m.Error)
	}
	for id, want := range map[string]string{"1": `"protocolVersion":"2025-06-18"`, `"a"`: `"diagnostics"`, "3": "-32601", "4": "hover {File:a.go Line:3 Symbol:x Query:}", "5": `"isError":true`, "6": "-32602"} {
		if !strings.Contains(got[id], want) {
			t.Errorf("%s: %s", id, got[id])
		}
	}
	if len(got) != 6 {
		t.Errorf("%d answers", len(got))
	}
}
