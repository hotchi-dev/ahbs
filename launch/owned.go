package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hotchi-dev/ahbs/internal/whole"
)

// Every launcher has an id of its own. It is part of the name of everything the
// launcher makes on a node, so two launchers never want the same name. And
// because a name proves little, each thing also carries the id: as a label on
// containers, volumes and pods, as a file inside folders and Colima VMs. The
// launcher only deletes what has that mark.

// ownerIn returns the id that belongs to a folder of results, and makes one for
// a new folder. A copy of the repository with other results is somebody else.
func ownerIn(results string) (string, error) {
	p := filepath.Join(results, "owner")
	b, err := os.ReadFile(p)
	if err == nil {
		if id := strings.ToLower(strings.TrimSpace(string(b))); len(id) >= 20 {
			return id, nil
		}
		return "", fmt.Errorf("%s is damaged. Without it, nobody can tell which sandboxes are this launcher's", p)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(results, 0o755); err != nil {
		return "", err
	}
	id := strings.ToLower(rand.Text()) // Kubernetes labels allow it
	if err := whole.Write(p, []byte(id+"\n"), 0o600); err != nil {
		return "", err
	}
	return id, nil
}

// named is what this launcher calls something on a node.
func (l *launcher) named(what string) string { return "ahbs-" + what + "-" + l.owner[:5] }

// part is one thing on a node that belongs to a sandbox.
type part struct {
	what string
	// look returns what to call the thing when dropping it, or "" when it is
	// not there, and the id it is marked with.
	look func(context.Context) (handle, owner string, err error)
	drop func(ctx context.Context, handle string) error
}

// row finds the line of a listing that has just this name.
func row(out, name string) bool {
	return slices.ContainsFunc(strings.Split(out, "\n"), func(l string) bool { return strings.TrimSpace(l) == name })
}

func mark(s string) string {
	if s = strings.TrimSpace(s); s == "<no value>" {
		return ""
	}
	return s
}

func (h host) sh(ctx context.Context, script string, args ...string) (string, error) {
	return output(h.command(ctx, append([]string{"sh", "-c", script, "sh"}, args...)...))
}

// colimaPart is a Colima VM with a file next to its disk.
func (h host) colimaPart(profile string) part {
	return part{"Colima VM " + profile, func(ctx context.Context) (string, string, error) {
		out, err := output(h.command(ctx, "colima", "list", "--json"))
		if err != nil || !strings.Contains(strings.ReplaceAll(out, " ", ""), `"name":"`+profile+`"`) {
			return "", "", err
		}
		owner, err := h.sh(ctx, `cat "$HOME/.colima/_lima/colima-$1/ahbs-owner" 2>/dev/null; true`, profile)
		return profile, owner, err
	}, func(ctx context.Context, p string) error {
		_, err := output(h.command(ctx, "colima", "delete", "-f", "--data", p))
		return err
	}}
}

// parts lists what a sandbox consists of, in the order to drop it.
func (s sandbox) parts() []part {
	n := s.name()
	if s.Sandbox == "pod" {
		return []part{{"pod " + n, func(ctx context.Context) (string, string, error) {
			out, err := output(s.kubectl(ctx, "get", "pod", n, "--ignore-not-found", "-o", `jsonpath={.metadata.name} {.metadata.labels.ahbs-owner}`))
			name, owner, _ := strings.Cut(out, " ")
			return name, owner, err
		}, func(ctx context.Context, p string) error {
			_, err := output(s.kubectl(ctx, "delete", "pod", p, "--ignore-not-found"))
			return err
		}}}
	}
	if s.colima() {
		return []part{s.colimaPart(s.name())}
	}
	e := s.engine()
	all := []part{{"container " + n, func(ctx context.Context) (string, string, error) {
		out, err := output(s.command(ctx, e, "ps", "-a", "--format", "{{.Names}}"))
		if err != nil || !row(out, n) {
			return "", "", err
		}
		out, err = output(s.command(ctx, e, "container", "inspect", "--format", `{{.Id}} {{index .Config.Labels "ahbs.owner"}}`, n))
		id, owner, _ := strings.Cut(out, " ")
		return id, mark(owner), err
	}, func(ctx context.Context, id string) error {
		_, err := output(s.command(ctx, e, "rm", "-f", "-v", id))
		return err
	}}}
	switch {
	case s.Disk != "":
		d := s.place(s.name())
		all = append(all, part{"folder " + d, func(ctx context.Context) (string, string, error) {
			out, err := s.sh(ctx, `[ -e "$1" ] || exit 0; echo there; cat "$1/owner" 2>/dev/null; true`, d)
			there, owner, _ := strings.Cut(out, "\n")
			if there != "" {
				there = d
			}
			return there, mark(owner), err
		}, func(ctx context.Context, _ string) error { return s.dropPlace(ctx, s.name(), s.tag) }})
	case s.vm():
		v := s.place(s.name())
		all = append(all, part{"volume " + v, func(ctx context.Context) (string, string, error) {
			out, err := output(s.command(ctx, e, "volume", "ls", "-q"))
			if err != nil || !row(out, v) {
				return "", "", err
			}
			owner, err := output(s.command(ctx, e, "volume", "inspect", "--format", `{{index .Labels "ahbs.owner"}}`, v))
			return v, mark(owner), err
		}, func(ctx context.Context, v string) error {
			_, err := output(s.command(ctx, e, "volume", "rm", v))
			return err
		}})
	}
	return all
}

// exists says whether the container, pod or VM is there. Its disk alone cannot
// be asked anything.
func (s sandbox) exists(ctx context.Context) (bool, error) {
	ctx, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	handle, _, err := s.parts()[0].look(ctx)
	return handle != "", err
}

// free makes sure that nothing has the names a new sandbox needs.
func free(ctx context.Context, node string, parts []part) error {
	for _, p := range parts {
		if handle, _, err := p.look(ctx); err != nil {
			return err
		} else if handle != "" {
			return fmt.Errorf("%s already has a %s", node, p.what)
		}
	}
	return nil
}

// drop deletes the parts that are there. If any is not this launcher's, it
// deletes nothing.
func (h host) drop(ctx context.Context, parts []part) error {
	me := h.l.owner
	var handles []string
	for _, p := range parts {
		handle, owner, err := p.look(ctx)
		if err != nil {
			return err
		}
		if handle != "" && owner != me {
			return fmt.Errorf("%s has a %s that this launcher did not make", h.Name, p.what)
		}
		handles = append(handles, handle)
	}
	for i, p := range parts {
		if handles[i] != "" {
			if err := p.drop(ctx, handles[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// remove deletes the sandbox and its disk. Only call it once what matters is
// saved.
func (s sandbox) remove(ctx context.Context) error {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer stop()
	return s.drop(ctx, s.parts())
}

// halt stops the sandbox but keeps its disk, for when something could not be
// saved. A pod has no disk without running, so it stays as it is.
func (s sandbox) halt(ctx context.Context) error {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer stop()
	var err error
	switch {
	case s.Sandbox == "pod":
	case s.colima():
		_, err = output(s.command(ctx, "colima", "stop", s.name()))
	default:
		_, err = output(s.command(ctx, s.docker("stop", s.name())...))
	}
	return err
}
