package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hotchi-dev/ahbs/internal/round"
)

// buildContext packs the image folder with box and clock for one architecture.
// Its digest names the image, so every node of an architecture runs the same.
func (l *launcher) buildContext(ctx context.Context, arch string) (context []byte, tag string, args []string, err error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name string, b []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}
	dir := filepath.Join(l.root, "image")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, "", nil, err
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, "", nil, err
		}
		if e.Name() == "versions.json" {
			var v map[string]string
			if err := json.Unmarshal(b, &v); err != nil {
				return nil, "", nil, fmt.Errorf("versions.json: %w", err)
			}
			for k, x := range v {
				args = append(args, "--build-arg="+k+"="+x)
			}
			slices.Sort(args)
		}
		if err := add(e.Name(), b); err != nil {
			return nil, "", nil, err
		}
	}
	tmp, err := os.MkdirTemp("", "ahbs-build-")
	if err != nil {
		return nil, "", nil, err
	}
	defer os.RemoveAll(tmp)
	for _, name := range []string{"box", "clock"} {
		out := filepath.Join(tmp, name)
		c := exec.CommandContext(ctx, "go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=", "-o", out, "./"+name)
		c.Dir, c.Env, c.Stderr = l.root, append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch), os.Stderr
		if err := c.Run(); err != nil {
			return nil, "", nil, fmt.Errorf("build %s: %w", name, err)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			return nil, "", nil, err
		}
		if err := add(name, b); err != nil {
			return nil, "", nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, "", nil, err
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:6]), args, nil
}

// image makes sure every node has the current image. Each architecture is
// built once, on this computer if it can or else on the first node that has it.
func (l *launcher) image(ctx context.Context) error {
	return each(l.nodes(), func(n round.Node) string { return n.Name }, func(n round.Node) error {
		h := host{n, l}
		tag, err := h.tag(ctx)
		if err != nil {
			return err
		}
		if h.hasImage(ctx, tag) {
			fmt.Printf("%-10s has %s\n", n.Name, tag)
			return nil
		}
		fmt.Printf("%-10s needs %s\n", n.Name, tag)
		if err := h.putImage(ctx, tag); err != nil {
			return err
		}
		fmt.Printf("%-10s has %s now\n", n.Name, tag)
		return nil
	})
}

const repo = "localhost/ahbs-"

// build makes one target with the engine command e. Building the same thing
// twice at once wastes a node, so image() callers share it through a lock.
func (l *launcher) build(ctx context.Context, h host, engine []string, target, tag, arch string) error {
	defer lock("build " + h.SSH)()
	if h.command(ctx, append(engine, "image", "inspect", repo+target+":"+tag)...).Run() == nil {
		return nil
	}
	pack, now, args, err := l.buildContext(ctx, arch)
	if err != nil {
		return err
	}
	if now != tag {
		return fmt.Errorf("the image folder changed during the build")
	}
	argv := append(slices.Clone(engine), "build", "--target="+target, "--platform=linux/"+arch, "-t", repo+target+":"+tag, "-f", "Containerfile")
	c := h.command(ctx, append(append(argv, args...), "-")...)
	c.Stdin = bytes.NewReader(pack)
	log, err := os.CreateTemp("", "ahbs-image-*.log")
	if err != nil {
		return err
	}
	defer log.Close()
	c.Stdout, c.Stderr = log, log
	if err := c.Run(); err != nil {
		return fmt.Errorf("build %s: %w, see %s", target, err, log.Name())
	}
	os.Remove(log.Name())
	return nil
}

// send streams the output of one command into another.
func send(from, to *exec.Cmd) error {
	var errs bytes.Buffer
	r, w := io.Pipe()
	from.Stdout, to.Stdin = w, r
	from.Stderr, to.Stderr = &errs, &errs
	if err := to.Start(); err != nil {
		return err
	}
	err := from.Run()
	w.CloseWithError(err)
	if e := to.Wait(); err == nil {
		err = e
	}
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(errs.String()))
	}
	return nil
}
