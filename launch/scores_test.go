package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hotchi-dev/ahbs/internal/round"
)

func TestScores(t *testing.T) {
	r, err := round.Files("../round.json", "../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	l := &launcher{Round: r, results: t.TempDir()}
	l.Launch.Judges.Models = []string{"a", "b"}
	put := func(id, name, text string) {
		p := filepath.Join(l.dir(id), name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(text), 0o644)
	}
	const id = "infra-go-opus-2"
	put(id, "judged-entry-20260101-000000/entry-a.json", `{"works": ["x"], "score": 1}`) // an earlier one
	put(id, "judged-entry-20260102-000000/entry-a.json", `{"works": ["x"], "score": 60, "scores": {"core": 70, "reliable": 0, "extras": 0, "code": 40, "guide": 0}}`)
	put(id, "judged-entry-20260102-000000/entry-b.json", `{"works": ["x"], "score": 75, "scores": {"core": 0, "reliable": 0, "extras": 0, "code": 0, "guide": 0}}`)
	put(id, "part-judged-entry-20260103-000000/entry-a.json", `{"wor`) // the launcher ended while it wrote this
	put(id, "judged-entry-20260102-000000/entry-checks.jsonl", `{"check": "./build", "ok": true, "saw": ""}`+"\n"+`{"check": "a split", "ok": false, "saw": "", "measured": {"mib_1x1000": 88.5}}`+"\n"+`{"check": "power", "ok": true, "saw": ""}`+"\n")
	if err := l.scores(context.Background()); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{
		"scores.csv":   "infra/claude-opus-5-6/high/go/2,67.5,all_judges,primary,raw",
		"cells.csv":    "infra/claude-opus-5-6/high/go/2,open,2,1,0",
		"ratings.csv":  "infra/claude-opus-5-6/high/go/2,a,60,70,0,0,40,0",
		"measured.csv": "infra/claude-opus-5-6/high/go/2,a split,mib_1x1000,88.5",
	} {
		b, _ := os.ReadFile(filepath.Join(l.results, file))
		if !strings.Contains(string(b), want+"\n") {
			t.Errorf("%s:\n%s", file, b)
		}
	}
	put("infra-go-opus-1", "judged-entry-20260102-000000/entry-a.json", `{"works": ["x"], "score": 60}`)
	if err := l.scores(context.Background()); err == nil || !strings.Contains(err.Error(), "infra-go-opus-1") {
		t.Errorf("a missing judge was not reported: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(l.results, "scores.csv")); strings.Contains(string(b), "go/1") {
		t.Errorf("one judge of two is not all of them:\n%s", b)
	}
	// Judging the draft later does not hide the entry's result.
	put(id, "judged-draft-20260103-000000/draft-a.json", `{"works": ["x"]}`)
	l.scores(context.Background())
	if b, _ := os.ReadFile(filepath.Join(l.results, "scores.csv")); !strings.Contains(string(b), "go/2,67.5") {
		t.Errorf("a later draft hides the entry:\n%s", b)
	}
}

// The table of sessions takes its numbers from what the launcher saved, and an
// app's from the checks. A session that is not done is left out.
func TestEntries(t *testing.T) {
	r, err := round.Files("../round.json", "../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	l := &launcher{Round: r, results: t.TempDir()}
	const id = "infra-go-opus-2"
	for name, text := range map[string]string{
		"run.json":        `{"ID": "infra-go-opus-2", "Task": "infra", "Language": "go", "Model": "m", "Effort": "high", "Repeat": 2, "Node": "n", "Status": "done"}`,
		"state.json":      `{"Used": 1800000000000}`,
		"code.json":       `{"Start": {"Lines": 10}, "Now": {"Lines": 210, "Tests": 50}, "Added": 200}`,
		"metered.json":    `{"Helpers": 3, "Total": {"Fresh": 5, "CacheRead": 10, "Output": 7, "USD": 1}}`,
		"resources.jsonl": `{"CPUUsec": 1000000, "PeakBytes": 1048576}` + "\n" + `{"CPUUsec": 9000000, "PeakBytes": 3145728, "OOMKills": 1}` + "\n" + `{"CPUUsec": 500000, "PeakBytes": 0, "OOMKills": 1}` + "\n",
		"judged-entry-20260102-000000/entry-checks.jsonl": `{"check": "x", "ok": true, "saw": "", "measured": {"app_mib": 12.5, "app_s": 2, "app_avg_mib": 10, "app_own_mib": 9, "app_own_avg_mib": 8}}` + "\n",
	} {
		p := filepath.Join(l.dir(id), name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(text), 0o644)
	}
	var pack bytes.Buffer
	z := gzip.NewWriter(&pack)
	w := tar.NewWriter(z)
	clock := `{"Turn": 1, "Container": {"Memory": 1048576}}` + "\n" + `{"Turn": 2, "Container": {"Memory": 3145728}}` + "\n"
	w.WriteHeader(&tar.Header{Name: "ahbs-clock/clock.jsonl", Mode: 0o644, Size: int64(len(clock))})
	w.Write([]byte(clock))
	if err := errors.Join(w.Close(), z.Close(), os.WriteFile(filepath.Join(l.dir(id), "clock.tar.gz"), pack.Bytes(), 0o600)); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(l.dir("infra-go-opus-1"), 0o755)
	os.WriteFile(filepath.Join(l.dir("infra-go-opus-1"), "run.json"), []byte(`{"Status": "running"}`), 0o644)
	rows, bad, err := l.entries()
	want := "infra m high go 2 n infra-go-opus-2 1800 9.50 3.00 12.500 2.000 200 25.0 15 2 3 3.00 2.00 10.000 9.000 8.000"
	if err != nil || len(bad) > 0 || len(rows) != 2 || strings.Join(rows[1], " ") != want {
		t.Errorf("%v %v %v, want %s", err, bad, rows, want)
	}
	// One that lacks something is named, and the others are still there.
	os.WriteFile(filepath.Join(l.dir("infra-go-opus-1"), "run.json"), []byte(`{"Status": "done"}`), 0o644)
	if rows, bad, err := l.entries(); err != nil || len(rows) != 2 || len(bad) != 1 || !strings.Contains(bad[0].Error(), "infra-go-opus-1") {
		t.Errorf("%v %v %v", err, bad, rows)
	}
	if err := l.scores(context.Background()); err == nil || !strings.Contains(err.Error(), "no complete judging: infra-go-opus-1") {
		t.Errorf("a session nobody judged: %v", err)
	}
	if _, err := os.Stat(filepath.Join(l.results, "usage", id+".json")); err != nil {
		t.Error(err)
	}
}

func TestOutcome(t *testing.T) {
	yes, no := true, false
	if got, _ := outcome([]result{{Check: "./build", OK: &yes}, {Check: "the checks after these"}}); got != "open" {
		t.Errorf("nothing beyond the build was tried: %q", got)
	}
	for want, found := range map[string][]result{
		"finished": {{Check: "./build", OK: &yes}, {Check: "x", OK: &yes}, {Check: "extra: y"}},
		"open":     {{Check: "x", OK: &yes}, {Check: "y"}},
		"failed":   {{Check: "./build", OK: &yes}, {Check: "x", OK: &no}, {Check: "extra: y", OK: &yes}},
		"":         nil,
	} {
		if got, _ := outcome(found); got != want {
			t.Errorf("%v: %q, want %q", found, got, want)
		}
	}
}
