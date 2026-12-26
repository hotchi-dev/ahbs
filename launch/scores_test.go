package main

import (
	"context"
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
	put(id, "judged-20260101-000000/entry-a.json", `{"works": ["x"], "score": 1}`) // an earlier one
	put(id, "judged-20260102-000000/entry-a.json", `{"works": ["x"], "score": 60, "scores": {"core": 70, "code": 40}}`)
	put(id, "judged-20260102-000000/entry-b.json", `{"works": ["x"], "score": 75}`)
	put(id, "judged-20260102-000000/entry-checks.jsonl", `{"check": "./build", "ok": true, "saw": ""}`+"\n"+`{"check": "a split", "ok": false, "saw": ""}`+"\n"+`{"check": "power", "ok": true, "saw": ""}`+"\n")
	if err := l.scores(context.Background()); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{
		"scores.csv":  "infra/claude-opus-5-6/high/go/2,67.5,all_judges,primary,raw",
		"cells.csv":   "infra/claude-opus-5-6/high/go/2,open,2,1,0",
		"ratings.csv": "infra/claude-opus-5-6/high/go/2,a,60,70,0,0,40,0",
	} {
		b, _ := os.ReadFile(filepath.Join(l.results, file))
		if !strings.Contains(string(b), want+"\n") {
			t.Errorf("%s:\n%s", file, b)
		}
	}
	put("infra-go-opus-1", "judged-20260102-000000/entry-a.json", `{"works": ["x"], "score": 60}`)
	if err := l.scores(context.Background()); err == nil || !strings.Contains(err.Error(), "infra-go-opus-1") {
		t.Errorf("a missing judge was not reported: %v", err)
	}
}

func TestOutcome(t *testing.T) {
	yes, no := true, false
	for want, found := range map[string][]result{
		"finished": {{Check: "./build", OK: &yes}, {Check: "x", OK: &yes}},
		"open":     {{Check: "x", OK: &yes}, {Check: "y"}},
		"failed":   {{Check: "./build", OK: &yes}, {Check: "x", OK: &no}},
		"":         nil,
	} {
		if got, _ := outcome(found); got != want {
			t.Errorf("%v: %q, want %q", found, got, want)
		}
	}
}
