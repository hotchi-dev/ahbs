package study

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const example = "../../references/example"

// Fixed numbers for the sample study. If one moves, the maths changed.
func TestSample(t *testing.T) {
	s, err := Load(example)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Runs) != 72 || s.CompleteSets != 18 {
		t.Fatalf("%d runs in %d sets", len(s.Runs), s.CompleteSets)
	}
	for _, w := range []struct {
		word        string
		ratio, band float64
		low, high   string
		clear       bool
	}{{"cost", 2.60, 1.59, "Gamma", "Beta", true}, {"ratings", 1.29, 1.15, "Delta", "Alpha", true}, {"app memory", 1.16, 1.29, "Gamma", "Beta", false}} {
		m := s.find(w.word)
		if math.Abs(m.Ratio-w.ratio) > .005 || math.Abs(m.Band-w.band) > .005 || m.Low.Short != w.low || m.High.Short != w.high || m.Clear() != w.clear {
			t.Errorf("%s: %.3f against %.3f, %s to %s", w.word, m.Ratio, m.Band, m.Low.Short, m.High.Short)
		}
	}
}

// Without labels that matter, the band should hold about 95% of the time, and
// a real gap should stand out.
func TestBandSeparatesSignalFromNoise(t *testing.T) {
	groups := Config{Languages: []string{"go", "rust", "python"}}.Groups()
	noise := [][]float64{{.1, -.2, .1}, {-.1, .2, 0}, {.3, 0, -.2}, {-.3, .1, .2}, {.05, -.1, -.1}, {0, .1, .05}}
	m := Measure{}
	m.shuffle(groups, noise)
	if m.Ratio > m.Band {
		t.Errorf("noise reads as a difference: %.2f against %.2f", m.Ratio, m.Band)
	}
	for _, v := range noise {
		v[1]++
	}
	m.shuffle(groups, noise)
	if !m.Clear() || m.High.Name != "Rust" {
		t.Errorf("a 2.7x gap reads as noise: %.2f against %.2f, highest %s", m.Ratio, m.Band, m.High.Name)
	}
}

func TestBadRowsAreRefused(t *testing.T) {
	config, err := os.ReadFile(filepath.Join(example, "study.json"))
	if err != nil {
		t.Fatal(err)
	}
	runs, err := os.ReadFile(filepath.Join(example, "runs.csv"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(runs), "\n")
	for name, c := range map[string]struct{ from, to, want string }{
		"empty rating":     {",76.51,", ",,", "not a measurement"},
		"rating over 100":  {",76.51,", ",176,", "run from 0 to 100"},
		"unknown language": {",go,", ",zig,", "unknown language"},
		"unknown model":    {"model-a", "model-z", "unknown model"},
		"over the cap":     {",3015.6,", ",9000,", "above the 8192 MiB cap"},
		"window order":     {",4.59,2.99,", ",1,2.99,", "out of order"},
		"token counts":     {",24703395,", ",99703395,", "do not add up"},
		"split set":        {",workstation,", ",laptop,", "is split between"},
	} {
		bad := strings.Replace(lines[1], c.from, c.to, 1)
		if bad == lines[1] {
			t.Fatalf("%s: the fixture row no longer contains %q", name, c.from)
		}
		if err := loadWith(t, config, append([]string{lines[0], bad}, lines[2:]...)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := loadWith(t, config, append(lines[:len(lines)-1:len(lines)-1], lines[1])); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Errorf("duplicate row: %v", err)
	}
	lines[0] = strings.Replace(lines[0], "cost_usd", "price", 1)
	if err := loadWith(t, config, lines); err == nil || !strings.Contains(err.Error(), "cost_usd") {
		t.Errorf("comparing models without costs: %v", err)
	}
}

func loadWith(t *testing.T, config []byte, lines []string) error {
	t.Helper()
	dir := t.TempDir()
	for name, b := range map[string][]byte{"study.json": config, "runs.csv": []byte(strings.Join(lines, "\n"))} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, err := Load(dir)
	return err
}
