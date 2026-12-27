// Package study loads hackathon results and computes every number and claim
// the PDF prints. It has no drawing code.
package study

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Outcome values accepted in runs.csv.
const (
	Finished = "finished"
	Open     = "open"
	Failed   = "failed"
)

// Run is one model building one program in one language.
type Run struct {
	Program, Model, Effort, Language, Repeat, Outcome string
	Machine                                           string  // optional
	Cached, Output, Helper, Cost                      float64 // tokens, then dollars
	Rating, Wall, CPU, Container, App, AppSeconds     float64
	Lines, TestPct, Input, Peak1, Peak10, Peak60, Avg float64
	OOM, Helpers                                      int
	// Memory in MiB over time. Own is without the file cache that can go at once.
	// Container and App above are the highest, with it.
	ContainerAvg, ContainerOwn, ContainerOwnAvg float64
	AppAvg, AppOwn, AppOwnAvg                   float64
}

// ID names a run in the web page and in courses.json.
func (r Run) ID() string {
	return strings.Join([]string{r.Program, r.Model, r.Effort, r.Language, r.Repeat}, "/")
}

// Course is a run's memory and CPU over time, in steps of so many minutes.
type Course struct {
	Step   float64   `json:"step"`
	Memory []float64 `json:"memory"` // MiB with file cache, average of the step
	Top    []float64 `json:"top"`    // the highest in it
	Cores  []float64 `json:"cores"`
	Waits  [][2]int  `json:"waits"` // steps in which the lead waited, first and last
}

// Set identifies the runs that differ only in what the study compares.
func (s *Study) Set(r Run) string {
	if s.ByModel() {
		return strings.Join([]string{r.Program, r.Language, r.Repeat}, "\x00")
	}
	return strings.Join([]string{r.Program, r.Model, r.Effort, r.Repeat}, "\x00")
}

type Model struct{ ID, Name, Short string }

// Check describes a program's withheld test.
type Check struct {
	Name   string // table label, two words at most
	Phrase string // completes "runs that ..."
}

type Program struct {
	ID, Name, Short string
	Source          string // id used in the panel files, for collect
	Check           *Check
	AppRun          string   `json:"app_run"`  // what the memory run did
	RawNote         string   `json:"raw_note"` // printed under the raw table
	Languages       []string // its own set, when comparing models
}

// Box and Flow draw one small two-way cause diagram.
type Box struct {
	Title, Text string
	Code        bool
}
type Flow struct {
	After int // points printed before the diagram
	Start Box
	Rows  [][]Box
}
type Section struct {
	Title  string
	Break  bool // start a second details page here
	Points []string
	Flow   *Flow
}

type Config struct {
	Title, Author string
	Compare       string   // "language" (the default) or "model"
	Languages     []string // compared languages; programs set their own when comparing models
	Models        []Model
	Programs      []Program
	MemoryCapMiB  float64           `json:"memory_cap_mib"`
	CPUCap        float64           `json:"cpu_cap"`
	Titles        map[string]string // optional page title overrides
	Details       []Section
	Forbid        []string // strings that must not appear in the PDF
}

type Study struct {
	Config
	Runs         []Run
	HasAppTime   bool
	HasCost      bool
	HasMemory    bool                 // averages, and both with and without file cache
	Measures     []Measure            // between Groups
	ByLanguage   map[string][]Measure // per program, when comparing models
	CompleteSets int
	AllSets      int
}

// ByModel is true when models are the main comparison. Languages are then
// compared too, inside each program.
func (c Config) ByModel() bool { return c.Compare == "model" }

// Group is one of the things being compared: a language or a model.
type Group struct{ ID, Name, Short string }

func (c Config) Groups() []Group {
	var out []Group
	if c.ByModel() {
		for _, m := range c.Models {
			out = append(out, Group{m.ID, m.Name, m.Short})
		}
		return out
	}
	for _, l := range c.Languages {
		out = append(out, Group{l, Lang(l), Lang(l)})
	}
	return out
}

// Kind is the noun for a group.
func (c Config) Kind() string {
	if c.ByModel() {
		return "model"
	}
	return "language"
}

// Key is the group a run belongs to.
func (c Config) Key(r Run) string {
	if c.ByModel() {
		return r.Model
	}
	return r.Language
}

// Pages is the planned length: every page before the raw data, then one raw
// page per program.
func (c Config) Pages() int {
	n := 6 // averages, noise, container, app, ratings, details
	if c.ByModel() {
		n = 9 // also averages by language, combinations, tokens
	}
	for _, s := range c.Details {
		if s.Break {
			n++
		}
	}
	return n + len(c.Programs)
}

// Pages has one more when every run's memory is listed.
func (s *Study) Pages() int {
	n := s.Config.Pages()
	if s.HasMemory {
		n++
	}
	return n
}

// MaxPages is the agreed limit for each kind of study.
func (c Config) MaxPages() int {
	if c.ByModel() {
		return 12
	}
	return 8
}

// LanguagesOf lists the languages a program was built in.
func (c Config) LanguagesOf(p Program) []string {
	if c.ByModel() {
		return p.Languages
	}
	return c.Languages
}

// Of narrows w to one group.
func (s *Study) Of(g Group, w Where) []Run {
	if s.ByModel() {
		w.Model = g.ID
	} else {
		w.Language = g.ID
	}
	return s.Pick(w)
}

var columns = []string{"program", "model", "effort", "language", "rating", "outcome", "wall_min", "cpu_s", "container_mib",
	"peak_1s", "peak_10s", "peak_60s", "cores_avg", "app_mib", "lines", "test_pct", "input_tokens", "oom_kills", "helpers"}

// memory are the optional columns behind HasMemory.
var memory = []string{"container_avg_mib", "container_own_mib", "container_own_avg_mib", "app_avg_mib", "app_own_mib", "app_own_avg_mib"}

// ReadCSV returns rows keyed by header.
func ReadCSV(path string) ([]map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	recs, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(recs) < 2 {
		return nil, fmt.Errorf("%s: no rows", path)
	}
	var out []map[string]string
	for _, r := range recs[1:] {
		m := map[string]string{}
		for i, h := range recs[0] {
			m[h] = r[i]
		}
		out = append(out, m)
	}
	return out, nil
}

func ReadConfig(path string) (Config, error) {
	var c Config
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	var bad []error
	need := func(ok bool, msg string, a ...any) {
		if !ok {
			bad = append(bad, fmt.Errorf(msg, a...))
		}
	}
	need(slices.Contains([]string{"", "language", "model"}, c.Compare), "compare: want language or model, have %q", c.Compare)
	if c.ByModel() {
		need(len(c.Languages) == 0, "languages: set them on each program when comparing models")
		for _, p := range c.Programs {
			need(len(p.Languages) >= 2 && len(p.Languages) <= 4, "program %q: languages: want 2 to 4, have %d", p.ID, len(p.Languages))
		}
		need(len(c.Models) >= 2 && len(c.Models) <= 4, "models: want 2 to 4 to compare, have %d", len(c.Models))
	} else {
		need(len(c.Languages) >= 2 && len(c.Languages) <= 4, "languages: want 2 to 4, have %d", len(c.Languages))
		need(len(c.Models) >= 2 && len(c.Models) <= 6, "models: want 2 to 6, have %d", len(c.Models))
	}
	need(len(c.Programs) >= 1 && len(c.Programs) <= 2, "programs: want 1 or 2, have %d", len(c.Programs))
	need(c.MemoryCapMiB > 0 && c.CPUCap > 0, "memory_cap_mib and cpu_cap are required")
	need(len(c.Details) > 0 && !c.Details[0].Break, "details: the study details page needs at least one section, and the first cannot break")
	need(c.Pages() <= c.MaxPages(), "%d pages planned, the limit is %d", c.Pages(), c.MaxPages())
	for _, p := range c.Programs {
		need(p.ID != "" && p.Name != "" && p.Short != "" && p.AppRun != "", "program %q needs id, name, short and app_run", p.ID)
		need(p.Check == nil || p.Check.Name != "" && p.Check.Phrase != "", "program %q: check needs name and phrase", p.ID)
	}
	for _, m := range c.Models {
		need(m.ID != "" && m.Name != "" && m.Short != "", "model %q needs id, name and short", m.ID)
	}
	for k := range c.Titles {
		need(slices.Contains([]string{"averages", "effects", "languages", "tokens", "container", "app", "ratings"}, k), "titles: unknown page %q", k)
	}
	return c, errors.Join(bad...)
}

// Load reads study.json and runs.csv from dir and rejects data that would
// print a wrong or misleading number.
func Load(dir string) (*Study, error) {
	c, err := ReadConfig(filepath.Join(dir, "study.json"))
	if err != nil {
		return nil, err
	}
	rows, err := ReadCSV(filepath.Join(dir, "runs.csv"))
	if err != nil {
		return nil, err
	}
	s := &Study{Config: c}
	for _, h := range columns {
		if _, ok := rows[0][h]; !ok {
			return nil, fmt.Errorf("runs.csv: missing column %q", h)
		}
	}
	s.HasAppTime = slices.ContainsFunc(rows, func(r map[string]string) bool { return strings.TrimSpace(r["app_s"]) != "" })
	_, s.HasCost = rows[0]["cost_usd"]
	if s.ByModel() && !s.HasCost {
		return nil, errors.New("runs.csv: comparing models needs the columns cached_tokens, output_tokens, helper_tokens and cost_usd")
	}
	var bad []error
	if _, ok := rows[0][memory[0]]; ok && s.ByModel() {
		s.HasMemory = true
		for _, h := range memory {
			if _, ok := rows[0][h]; !ok {
				bad = append(bad, fmt.Errorf("runs.csv: has %s, so it needs %s too", memory[0], h))
			}
		}
		if s.Pages() > s.MaxPages() {
			bad = append(bad, fmt.Errorf("%d pages with the memory of every run, the limit is %d: use one page of details", s.Pages(), s.MaxPages()))
		}
	}
	seen := map[string]bool{}
	for i, r := range rows {
		fail := func(msg string, a ...any) {
			bad = append(bad, fmt.Errorf("runs.csv line %d: %s", i+2, fmt.Sprintf(msg, a...)))
		}
		n := func(k string) float64 {
			v, err := strconv.ParseFloat(strings.TrimSpace(r[k]), 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				fail("%s: %q is not a measurement", k, r[k])
			}
			return v
		}
		// An entry that does not start has no app to measure.
		app := func(k string) float64 {
			if strings.TrimSpace(r[k]) == "" {
				return math.NaN()
			}
			return n(k)
		}
		q := Run{Program: r["program"], Model: r["model"], Effort: r["effort"], Language: r["language"], Repeat: r["repeat"], Outcome: r["outcome"], Machine: r["machine"],
			Rating: n("rating"), Wall: n("wall_min"), CPU: n("cpu_s"), Container: n("container_mib"), App: app("app_mib"),
			Lines: n("lines"), TestPct: n("test_pct"), Input: n("input_tokens"), Peak1: n("peak_1s"), Peak10: n("peak_10s"),
			Peak60: n("peak_60s"), Avg: n("cores_avg"), OOM: int(n("oom_kills")), Helpers: int(n("helpers"))}
		if s.HasAppTime {
			q.AppSeconds = app("app_s")
		}
		if s.HasCost {
			q.Cached, q.Output, q.Helper, q.Cost = n("cached_tokens"), n("output_tokens"), n("helper_tokens"), n("cost_usd")
			if q.Cached > q.Input || q.Helper > q.Input+q.Output || q.Input == 0 || q.Output == 0 || q.Cost == 0 {
				fail("token counts do not add up: %.0f in, %.0f cached, %.0f out, %.0f by helpers, $%.2f", q.Input, q.Cached, q.Output, q.Helper, q.Cost)
			}
		}
		if s.HasMemory {
			q.ContainerAvg, q.ContainerOwn, q.ContainerOwnAvg = n(memory[0]), app(memory[1]), app(memory[2])
			q.AppAvg, q.AppOwn, q.AppOwnAvg = app(memory[3]), app(memory[4]), app(memory[5])
			// Allow rounding. The kernel's own peak is exact, readings can only miss it.
			for _, v := range [][2]float64{{q.ContainerAvg, q.Container}, {q.ContainerOwnAvg, q.ContainerOwn}, {q.ContainerOwn, q.Container}, {q.AppAvg, q.App}, {q.AppOwnAvg, q.AppOwn}, {q.AppOwn, q.App}} {
				if v[0] > v[1]*1.01+.1 {
					fail("an average is above the highest, or memory without cache above memory with it: %.1f and %.1f MiB", v[0], v[1])
				}
			}
		}
		p := s.Program(q.Program)
		switch {
		case p == nil:
			fail("unknown program %q", q.Program)
		case p.Check == nil && q.Outcome != "":
			fail("outcome %q, but program %q has no check in study.json", q.Outcome, q.Program)
		case p.Check != nil && !slices.Contains([]string{Finished, Open, Failed}, q.Outcome):
			fail("outcome %q: want finished, open or failed", q.Outcome)
		}
		if !slices.ContainsFunc(s.Models, func(m Model) bool { return m.ID == q.Model }) {
			fail("unknown model %q", q.Model)
		}
		if p != nil && !slices.Contains(s.LanguagesOf(*p), q.Language) {
			fail("unknown language %q", q.Language)
		}
		if q.Rating > 100 || q.TestPct > 100 {
			fail("rating and test_pct run from 0 to 100")
		}
		if q.Container > s.MemoryCapMiB*1.01 {
			fail("container_mib %.0f is above the %.0f MiB cap", q.Container, s.MemoryCapMiB)
		}
		// A longer window can only average down. Allow sampling jitter.
		if q.Peak10 > q.Peak1+.1 || q.Peak60 > q.Peak10+.1 || q.Avg > q.Peak60+.1 {
			fail("CPU windows are out of order: 1 s %.2f, 10 s %.2f, 60 s %.2f, run %.2f", q.Peak1, q.Peak10, q.Peak60, q.Avg)
		}
		if q.Peak60 > s.CPUCap*1.05 {
			fail("peak_60s %.2f is above the %g core cap", q.Peak60, s.CPUCap)
		}
		id := s.Set(q) + "\x00" + s.Key(q)
		if seen[id] {
			fail("duplicate run (use the repeat column for repeats)")
		}
		seen[id] = true
		s.Runs = append(s.Runs, q)
	}
	if s.ByModel() { // models are only comparable on the same machine
		on := map[string]string{}
		for _, r := range s.Runs {
			if m, ok := on[s.Set(r)]; ok && m != r.Machine {
				bad = append(bad, fmt.Errorf("runs.csv: the %s %s set %s is split between %q and %q", r.Program, r.Language, r.Repeat, m, r.Machine))
			}
			on[s.Set(r)] = r.Machine
		}
	}
	if err := errors.Join(bad...); err != nil {
		return nil, err
	}
	for _, p := range s.Programs {
		for _, g := range s.Groups() {
			if len(s.Of(g, Where{Program: p.ID})) == 0 {
				bad = append(bad, fmt.Errorf("no %s runs for %s", p.Name, g.Name))
			}
		}
		for _, m := range s.Models {
			if len(s.Pick(Where{Program: p.ID, Model: m.ID})) == 0 {
				bad = append(bad, fmt.Errorf("no %s runs by %s", p.Name, m.Name))
			}
		}
	}
	if err := errors.Join(bad...); err != nil {
		return nil, err
	}
	return s, s.measure()
}

func (s *Study) Program(id string) *Program {
	for i := range s.Programs {
		if s.Programs[i].ID == id {
			return &s.Programs[i]
		}
	}
	return nil
}

// Where selects runs. Empty fields match everything.
type Where struct{ Program, Model, Language, Outcome string }

func (s *Study) Pick(w Where) []Run { return Pick(s.Runs, w) }

func Pick(rs []Run, w Where) []Run {
	var out []Run
	for _, r := range rs {
		if (w.Program == "" || w.Program == r.Program) && (w.Model == "" || w.Model == r.Model) &&
			(w.Language == "" || w.Language == r.Language) && (w.Outcome == "" || w.Outcome == r.Outcome) {
			out = append(out, r)
		}
	}
	return out
}

// Vals leaves out what was not measured.
func Vals(rs []Run, f func(Run) float64) []float64 {
	out := make([]float64, 0, len(rs))
	for _, r := range rs {
		if v := f(r); !math.IsNaN(v) {
			out = append(out, v)
		}
	}
	return out
}

func Mean(v []float64) float64 {
	t := 0.0
	for _, x := range v {
		t += x
	}
	return t / float64(len(v))
}

func Median(v []float64) float64 {
	c := slices.Clone(v)
	slices.Sort(c)
	n := len(c)
	if n%2 == 1 {
		return c[n/2]
	}
	return (c[n/2-1] + c[n/2]) / 2
}
