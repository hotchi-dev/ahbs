package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// spec is what a machine is made of. Memory is for four machines next to an
// agent, its builds and T3 Code in one sandbox.
type spec struct {
	Name   string
	IP     string
	MAC    [6]byte
	Memory int // MiB
	Image  string
}

var specs = []spec{
	{"centos", "10.77.0.11", mac(11), 1024, "centos"},
	{"alpine", "10.77.0.12", mac(12), 384, "alpine"},
	{"ubuntu", "10.77.0.13", mac(13), 768, "ubuntu"},
	{"arch", "10.77.0.14", mac(14), 768, "arch"},
	{rented, "10.77.0.15", mac(15), 768, "ubuntu"},
}

// rented is the machine that is not there until somebody adds or rents it. When
// it is given back, its disk is gone.
const rented = "cloud"

func mac(n byte) [6]byte { return [6]byte{0x52, 0x54, 0x00, 0x77, 0x00, n} }

// names are the four machines that are always there.
func names() (out []string) {
	for _, s := range specs {
		if s.Name != rented {
			out = append(out, s.Name)
		}
	}
	return
}

// machines reads "all" or nothing, which mean the four, or names separated by
// commas or spaces.
func machines(args []string) (out []string, err error) {
	for _, a := range args {
		for _, n := range strings.Split(a, ",") {
			switch {
			case n == "all":
				return names(), nil
			case n != rented && !slices.Contains(names(), n):
				return nil, fmt.Errorf("there is no machine %q, only %s and %s", n, strings.Join(names(), ", "), rented)
			case !slices.Contains(out, n):
				out = append(out, n)
			}
		}
	}
	if len(out) == 0 {
		return names(), nil
	}
	return out, nil
}

// groups reads the two sides of a cut or a join. One side alone means that side
// against everybody else.
func groups(args []string) (a, b []string, err error) {
	if len(args) == 0 || len(args) > 2 {
		return nil, nil, fmt.Errorf("say one or two groups, such as centos or centos,alpine ubuntu,arch")
	}
	if a, err = machines(args[:1]); err != nil {
		return
	}
	if len(args) == 2 {
		if b, err = machines(args[1:]); err != nil {
			return
		}
		for _, x := range a {
			if slices.Contains(b, x) {
				return nil, nil, fmt.Errorf("%s cannot be on both sides", x)
			}
		}
		return
	}
	every := append(names(), rented)
	if len(args) == 1 && args[0] == "all" { // every link there is
		return every, every, nil
	}
	for _, n := range every {
		if !slices.Contains(a, n) {
			b = append(b, n)
		}
	}
	return
}

// shift reads how far a clock is moved: +90m, -2d, or now for the right time.
func shift(s string) (d time.Duration, exact bool, err error) {
	if s == "now" {
		return 0, true, nil
	}
	if n, ok := strings.CutSuffix(s, "d"); ok {
		s = n + "h"
		if d, err = time.ParseDuration(s); err == nil {
			return d * 24, false, nil
		}
	} else {
		d, err = time.ParseDuration(s)
	}
	if err != nil {
		return 0, false, fmt.Errorf("a clock moves by +90m, -2d or to now, not by %q", s)
	}
	return d, false, nil
}
