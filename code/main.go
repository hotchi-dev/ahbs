// Command code is the MCP server "code". It answers questions about a project from
// the language servers of Go, Rust, Python and TypeScript, the same way for every
// harness.
//
//	code -root DIR     speak MCP on stdin and stdout
//	code serve         keep the language servers, started by the first when needed
//
// Some harnesses start their MCP servers again for each subagent, and a language
// server can take a gigabyte. So all of them share one, which stops when nobody asks.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// args are the same for all tools. Each uses what it needs.
type args struct {
	File   string `json:"file"`
	Line   int    `json:"line"` // counted from 1
	Symbol string `json:"symbol"`
	Query  string `json:"query"`
}

var tools = func() []tool {
	schema := func(must []string, names ...string) map[string]any {
		all := map[string]any{
			"file":   map[string]string{"type": "string", "description": "path of a source file, from the project's root"},
			"line":   map[string]string{"type": "integer", "description": "line in the file, counted from 1. Without it the symbol is looked up by name"},
			"symbol": map[string]string{"type": "string", "description": "name as it is written in the code"},
			"query":  map[string]string{"type": "string", "description": "part of a name, to search the whole project"},
		}
		p := map[string]any{}
		for _, n := range names {
			p[n] = all[n]
		}
		return map[string]any{"type": "object", "properties": p, "required": must}
	}
	return []tool{
		{"symbols", "Outline of a file, or a search for names in the project of one language (then give a file of that language too).", schema([]string{"file"}, "file", "query")},
		{"definition", "Where a symbol is defined.", schema([]string{"file", "symbol"}, "file", "line", "symbol")},
		{"references", "Every use of a symbol in the project.", schema([]string{"file", "symbol"}, "file", "line", "symbol")},
		{"hover", "Type, signature and documentation of a symbol.", schema([]string{"file", "symbol"}, "file", "line", "symbol")},
		{"diagnostics", "Errors and warnings in a file, without a build. Quick, but the compiler has the last word.", schema([]string{"file"}, "file")},
	}
}()

func main() {
	if len(os.Args) > 1 && os.Args[1] == "serve" {
		if err := serve(); err != nil {
			fmt.Fprintln(os.Stderr, "code:", err)
			os.Exit(1)
		}
		return
	}
	root := flag.String("root", ".", "the project")
	flag.Parse()
	dir, err := filepath.Abs(*root)
	if err == nil {
		err = speak(os.Stdin, os.Stdout, func(name string, a args) (string, error) { return ask(request{dir, name, a}) })
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "code:", err)
		os.Exit(1)
	}
}

// speak is the protocol: one JSON message on each line.
func speak(in io.Reader, out io.Writer, call func(string, args) (string, error)) error {
	var mu sync.Mutex
	var open sync.WaitGroup
	defer open.Wait()
	type o = map[string]any
	r := bufio.NewReaderSize(in, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return nil
		} else if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		var m struct {
			ID     json.RawMessage
			Method string
			Params struct {
				ProtocolVersion string
				Name            string
				Arguments       args
			}
		}
		bad := json.Unmarshal(line, &m)
		if len(m.ID) == 0 { // a notification, or nothing at all
			continue
		}
		answer := func(key string, v any) {
			b, _ := json.Marshal(o{"jsonrpc": "2.0", "id": m.ID, key: v})
			mu.Lock()
			defer mu.Unlock()
			out.Write(append(b, '\n'))
		}
		switch {
		case bad != nil:
			answer("error", o{"code": -32602, "message": bad.Error()})
		case m.Method == "initialize":
			answer("result", o{"protocolVersion": m.Params.ProtocolVersion, "capabilities": o{"tools": o{}}, "serverInfo": o{"name": "code", "version": "1"}})
		case m.Method == "ping":
			answer("result", o{})
		case m.Method == "tools/list":
			answer("result", o{"tools": tools})
		case m.Method == "tools/call":
			open.Go(func() {
				text, err := call(m.Params.Name, m.Params.Arguments)
				if err != nil {
					text = err.Error()
				}
				answer("result", o{"content": []o{{"type": "text", "text": text}}, "isError": err != nil})
			})
		default:
			answer("error", o{"code": -32601, "message": "there is no " + m.Method})
		}
	}
}

// request is what goes over the socket, followed by one reply.
type request struct {
	Root, Tool string
	Args       args
}

type reply struct{ Text, Error string }

// place is the folder of the socket. It belongs to one user, because judges and
// contestants use the same sandbox.
func place() (string, error) {
	d := filepath.Join(os.TempDir(), fmt.Sprintf("ahbs-code-%d", os.Getuid()))
	if err := os.MkdirAll(d, 0o700); err != nil {
		return "", err
	}
	i, err := os.Lstat(d)
	if err != nil {
		return "", err
	}
	if s, ok := i.Sys().(*syscall.Stat_t); !ok || int(s.Uid) != os.Getuid() || !i.IsDir() || i.Mode().Perm() != 0o700 {
		return "", fmt.Errorf("%s belongs to somebody else", d)
	}
	return d, nil
}

func ask(q request) (string, error) {
	d, err := place()
	if err != nil {
		return "", err
	}
	c, err := net.Dial("unix", d+"/sock")
	if err != nil {
		if c, err = wake(d); err != nil {
			return "", err
		}
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(patience + 10*time.Second))
	if err := json.NewEncoder(c).Encode(q); err != nil {
		return "", err
	}
	var a reply
	if err := json.NewDecoder(c).Decode(&a); err != nil {
		return "", fmt.Errorf("the language servers did not answer: %w", err)
	}
	if a.Error != "" {
		return "", errors.New(a.Error)
	}
	return a.Text, nil
}

// wake starts the shared part, unless somebody else just does.
func wake(d string) (net.Conn, error) {
	f, err := os.OpenFile(d+"/lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	if c, err := net.Dial("unix", d+"/sock"); err == nil {
		return c, nil
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	c := exec.Command(self, "serve")
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return nil, err
	}
	go c.Wait()
	for range 100 {
		if c, err := net.Dial("unix", d+"/sock"); err == nil {
			return c, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil, errors.New("the language servers did not start")
}
