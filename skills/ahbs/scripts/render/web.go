package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"ahbs/study"
)

// report is the page. It needs nothing else, neither files nor a network. The data is
// JSON in it, so a reader can take that out again.
//
//go:embed report.html
var report []byte

const slot = "/*DATA*/null"

// value is a number, or null when it was not measured.
type value float64

func (v value) MarshalJSON() ([]byte, error) {
	if math.IsNaN(float64(v)) {
		return []byte("null"), nil
	}
	return []byte(strconv.FormatFloat(float64(v), 'f', -1, 64)), nil
}

type webProgram struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Check     string   `json:"check,omitempty"`
	AppRun    string   `json:"app_run"`
	Languages []string `json:"languages"`
}

type webMeasure struct {
	Name  string `json:"name"`
	Ratio value  `json:"ratio"`
	Band  value  `json:"band"`
	Low   string `json:"low"`
	High  string `json:"high"`
	Clear bool   `json:"clear"`
}

type webSection struct {
	Title  string   `json:"title"`
	Points []string `json:"points"`
}

// webData is all that the page shows.
type webData struct {
	Title      string                  `json:"title"`
	Headline   string                  `json:"headline"`
	Deck       string                  `json:"deck"`
	Compare    string                  `json:"compare"`
	MemoryCap  value                   `json:"memory_cap_mib"`
	Models     []map[string]string     `json:"models"`
	Languages  map[string]string       `json:"languages"`
	Programs   []webProgram            `json:"programs"`
	Runs       []map[string]any        `json:"runs"`
	Noise      []webMeasure            `json:"noise"`
	ByLanguage map[string][]webMeasure `json:"noise_by_language,omitempty"`
	Details    []webSection            `json:"details"`
	Courses    map[string]study.Course `json:"courses,omitempty"`
}

func measures(all []study.Measure) (out []webMeasure) {
	for _, m := range all {
		out = append(out, webMeasure{m.Name, value(m.Ratio), value(m.Band), m.Low.Short, m.High.Short, m.Clear()})
	}
	return
}

// collectWeb takes everything from the same Study as the PDF.
func collectWeb(s *study.Study, dir string) (d webData, err error) {
	d = webData{Title: s.DocTitle(), Headline: s.AveragesTitle(), Deck: s.AveragesDeck(), Compare: s.Kind(), MemoryCap: value(s.MemoryCapMiB), Languages: map[string]string{}, Noise: measures(s.Measures)}
	for _, m := range s.Models {
		d.Models = append(d.Models, map[string]string{"id": m.ID, "name": m.Name, "short": m.Short})
	}
	for _, p := range s.Programs {
		w := webProgram{ID: p.ID, Name: p.Name, AppRun: p.AppRun, Languages: s.LanguagesOf(p)}
		if p.Check != nil {
			w.Check = p.Check.Name
		}
		for _, l := range w.Languages {
			d.Languages[l] = study.Lang(l)
		}
		d.Programs = append(d.Programs, w)
		if s.ByModel() {
			if d.ByLanguage == nil {
				d.ByLanguage = map[string][]webMeasure{}
			}
			d.ByLanguage[p.ID] = measures(s.ByLanguage[p.ID])
		}
	}
	for _, r := range s.Runs {
		m := map[string]any{"id": r.ID(), "program": r.Program, "model": r.Model, "effort": r.Effort, "language": r.Language, "repeat": r.Repeat, "outcome": r.Outcome}
		for k, v := range map[string]float64{"rating": r.Rating, "wall_min": r.Wall, "cpu_s": r.CPU, "cores_avg": r.Avg, "peak_1s": r.Peak1, "peak_60s": r.Peak60, "container_mib": r.Container,
			"app_mib": r.App, "lines": r.Lines, "test_pct": r.TestPct, "input_tokens": r.Input, "helpers": float64(r.Helpers), "oom_kills": float64(r.OOM)} {
			m[k] = value(v)
		}
		if s.HasAppTime {
			m["app_s"] = value(r.AppSeconds)
		}
		if s.HasCost {
			m["cached_tokens"], m["output_tokens"], m["helper_tokens"], m["cost_usd"] = value(r.Cached), value(r.Output), value(r.Helper), value(r.Cost)
		}
		if s.HasMemory {
			m["container_avg_mib"], m["container_own_mib"], m["container_own_avg_mib"] = value(r.ContainerAvg), value(r.ContainerOwn), value(r.ContainerOwnAvg)
			m["app_avg_mib"], m["app_own_mib"], m["app_own_avg_mib"] = value(r.AppAvg), value(r.AppOwn), value(r.AppOwnAvg)
		}
		d.Runs = append(d.Runs, m)
	}
	for _, x := range s.Details {
		d.Details = append(d.Details, webSection{x.Title, x.Points})
	}
	b, err := os.ReadFile(filepath.Join(dir, "courses.json"))
	if errors.Is(err, os.ErrNotExist) { // older studies, and those made by hand
		return d, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &d.Courses)
	}
	return d, err
}

// web writes the page. Marshal escapes <, > and &, so nothing in the data can end the
// script element it is in.
func web(s *study.Study, dir, path string) error {
	d, err := collectWeb(s, dir)
	if err != nil {
		return err
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if bytes.Count(report, []byte(slot)) != 1 {
		return errors.New("report.html has no place for the data")
	}
	return os.WriteFile(path, bytes.Replace(report, []byte(slot), b, 1), 0o644)
}

var embedded = regexp.MustCompile(`(?s)<script type="application/json" id="data">(.*?)</script>`)

// checkWeb reads the page back: every run must be in it with the numbers of runs.csv,
// and it must not say what the PDF may not say or load anything.
func checkWeb(s *study.Study, dir, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var bad []error
	fail := func(f string, a ...any) { bad = append(bad, fmt.Errorf(f, a...)) }
	m := embedded.FindSubmatch(b)
	if m == nil {
		return errors.New("study.html has no data")
	}
	if x := leaks.Find(m[1]); x != nil {
		fail("study.html leaks %q", x)
	}
	for _, f := range append(sources(s), s.Forbid...) {
		if regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(f) + `\b`).Match(m[1]) {
			fail("study.html contains the forbidden string %q", f)
		}
	}
	if x := regexp.MustCompile(`(?i)(src|href)\s*=\s*["'](https?:)?//|@import|url\(\s*["']?(https?:)?//`).Find(b); x != nil {
		fail("study.html loads something: %q", x)
	}
	var d struct{ Runs []map[string]any }
	if err := json.Unmarshal(m[1], &d); err != nil {
		return fmt.Errorf("the data in study.html: %w", err)
	}
	rows, err := study.ReadCSV(filepath.Join(dir, "runs.csv"))
	if err != nil {
		return err
	}
	in := map[string]map[string]any{}
	for _, r := range d.Runs {
		in[fmt.Sprint(r["id"])] = r
	}
	if len(in) != len(rows) {
		fail("study.html has %d runs, runs.csv %d", len(in), len(rows))
	}
	n := 0
	for _, r := range rows {
		id := strings.Join([]string{r["program"], r["model"], r["effort"], r["language"], r["repeat"]}, "/")
		for k, have := range in[id] {
			text, ok := r[k]
			if !ok {
				continue // the run's id
			}
			n++
			switch v := have.(type) {
			case nil:
				ok = strings.TrimSpace(text) == ""
			case float64:
				want, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
				ok = err == nil && want == v
			default:
				ok = fmt.Sprint(v) == text
			}
			if !ok {
				fail("study.html has %s = %v for %s, runs.csv %q", k, have, id, text)
			}
		}
	}
	if err := errors.Join(bad...); err != nil {
		return fmt.Errorf("check failed:\n%w", err)
	}
	fmt.Printf("check passed: study.html has %d runs, %d values match runs.csv\n", len(in), n)
	return nil
}
