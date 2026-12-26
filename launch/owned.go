package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Names alone do not prove who made something. Before the launcher creates a
// sandbox on a node, it leaves a note there with its own id. It only ever
// deletes what such a note names.

// me is this launcher's id. It lives with the results, so a copy of the
// repository with results of its own is somebody else.
func (l *launcher) me() (string, error) {
	defer lock("owner")()
	p := filepath.Join(l.results, "owner")
	if b, err := os.ReadFile(p); err == nil && len(b) > 10 {
		return strings.TrimSpace(string(b)), nil
	}
	if err := os.MkdirAll(l.results, 0o755); err != nil {
		return "", err
	}
	id := rand.Text()
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(id + "\n")
	return id, errors.Join(err, f.Close())
}

const (
	noteDir   = `d=$HOME/.cache/ahbs/owned; f=$d/$1; `
	readNote  = noteDir + `if [ -e "$f" ]; then cat "$f"; else echo none; fi`
	writeNote = noteDir + `mkdir -p "$d" && set -C && echo "$2" > "$f"`
	dropNote  = noteDir + `rm -f "$f"`
)

func (h host) note(ctx context.Context, script string, args ...string) (string, error) {
	return output(h.command(ctx, append([]string{"sh", "-c", script, "note"}, args...)...))
}

// mine says whether this launcher made name on the node.
func (h host) mine(ctx context.Context, name string) (bool, error) {
	id, err := h.l.me()
	if err != nil {
		return false, err
	}
	got, err := h.note(ctx, readNote, name)
	if err != nil {
		return false, err
	}
	if got != "none" && got != id {
		return false, fmt.Errorf("%s on %s belongs to another launcher", name, h.Name)
	}
	return got == id, nil
}

// claim leaves the note, unless something of that name is already there.
func (h host) claim(ctx context.Context, name string, exists func(context.Context) (bool, error)) error {
	mine, err := h.mine(ctx, name)
	if mine || err != nil {
		return err
	}
	if there, err := exists(ctx); err != nil {
		return err
	} else if there {
		return fmt.Errorf("%s has something called %s that this launcher did not make", h.Name, name)
	}
	id, err := h.l.me()
	if err != nil {
		return err
	}
	_, err = h.note(ctx, writeNote, name, id)
	return err
}

// exists looks for anything a sandbox of this name would leave: its container,
// pod or VM, or its disk.
func (s sandbox) exists(ctx context.Context) (bool, error) {
	ctx, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	list := func(argv ...string) (bool, error) {
		out, err := output(s.command(ctx, argv...))
		for _, n := range strings.Fields(out) {
			if n == s.name() {
				return true, err
			}
		}
		return false, err
	}
	switch {
	case s.Sandbox == "pod":
		out, err := output(s.kubectl(ctx, "get", "pod", s.name(), "--ignore-not-found", "-o", "name"))
		return out != "", err
	case s.colima():
		return s.profileExists(ctx, s.profile())
	}
	there, err := list(s.engine(), "ps", "-a", "--format", "{{.Names}}")
	if there || err != nil {
		return there, err
	}
	if s.Disk == "" {
		if !s.vm() {
			return false, nil
		}
		return list(s.engine(), "volume", "ls", "-q")
	}
	out, err := output(s.command(ctx, "sh", "-c", `[ -e "$1" ] && echo yes || echo no`, "exists", s.place(s.id)))
	return out == "yes", err
}

// profileExists looks for a Colima VM.
func (h host) profileExists(ctx context.Context, name string) (bool, error) {
	out, err := output(h.command(ctx, "colima", "list", "--json"))
	return strings.Contains(strings.ReplaceAll(out, " ", ""), `"name":"`+name+`"`), err
}

// remove deletes the sandbox and its disk, if this launcher made it. Only call
// it once what matters is saved.
func (s sandbox) remove(ctx context.Context) error {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer stop()
	mine, err := s.mine(ctx, s.name())
	if err != nil {
		return err
	}
	if !mine {
		if there, err := s.exists(ctx); err != nil || !there {
			return err
		}
		return fmt.Errorf("%s has something called %s that this launcher did not make", s.Name, s.name())
	}
	if err := s.destroy(ctx); err != nil {
		return err
	}
	_, err = s.note(ctx, dropNote, s.name())
	return err
}
