package study

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
)

// Measure compares the spread between groups with the spread that random
// labels give inside the same matched sets.
type Measure struct {
	Name, Word  string // chart label, and the noun used in sentences
	Get         func(Run) float64
	Ratio, Band float64 // highest over lowest group, and the shuffles' 95th percentile
	Low, High   Group
}

// Clear is a spread well outside the band. Edge is outside it by under 5%.
func (m Measure) Clear() bool { return m.Ratio > m.Band*1.05 }
func (m Measure) Edge() bool  { return m.Ratio > m.Band && !m.Clear() }

func Rating(r Run) float64    { return r.Rating }
func Container(r Run) float64 { return r.Container }
func App(r Run) float64       { return r.App }
func Wall(r Run) float64      { return r.Wall }

func ContainerAvg(r Run) float64    { return r.ContainerAvg }
func ContainerOwn(r Run) float64    { return r.ContainerOwn }
func ContainerOwnAvg(r Run) float64 { return r.ContainerOwnAvg }
func AppAvg(r Run) float64          { return r.AppAvg }
func AppOwn(r Run) float64          { return r.AppOwn }
func AppOwnAvg(r Run) float64       { return r.AppOwnAvg }

func Cost(r Run) float64 { return r.Cost }

// AppPeak is what programs are compared by: without file cache where that is known,
// because the system can take it back.
func (s *Study) AppPeak() func(Run) float64 {
	if s.HasMemory {
		return AppOwn
	}
	return App
}

const shuffles = 20000

// split says how runs fall into matched sets of groups.
type split struct {
	runs     []Run
	groups   []Group
	key, set func(Run) string
}

func (s *Study) split() split { return split{s.Runs, s.Groups(), s.Key, s.Set} }

// languages compares the languages of one program: same model, repeat and
// machine. A repeat whose languages ran on different machines is left out.
func (s *Study) languages(p Program) split {
	c := Config{Languages: p.Languages}
	return split{s.Pick(Where{Program: p.ID}), c.Groups(), c.Key, func(r Run) string { return r.Model + "\x00" + r.Repeat + "\x00" + r.Machine }}
}

// sets returns the complete matched sets, one value per group in order, and
// how many sets there are in all.
func (q split) sets(f func(Run) float64) ([][]float64, int) {
	m := map[string][]float64{}
	var keys []string
	for _, r := range q.runs {
		k := q.set(r)
		if m[k] == nil {
			m[k] = slices.Repeat([]float64{math.NaN()}, len(q.groups))
			keys = append(keys, k)
		}
		m[k][slices.IndexFunc(q.groups, func(g Group) bool { return g.ID == q.key(r) })] = f(r)
	}
	var out [][]float64
	for _, k := range keys {
		if !slices.ContainsFunc(m[k], math.IsNaN) {
			out = append(out, m[k])
		}
	}
	return out, len(keys)
}

func (s *Study) measure() error {
	all := []Measure{
		{Name: "App peak memory", Word: "app memory", Get: s.AppPeak()},
		{Name: "CPU time", Word: "CPU time", Get: func(r Run) float64 { return r.CPU }},
		{Name: "Lines added", Word: "lines added", Get: func(r Run) float64 { return r.Lines }},
		{Name: "Test share of code", Word: "test share", Get: func(r Run) float64 { return r.TestPct }},
		{Name: "Container peak memory", Word: "container peak memory", Get: Container},
		{Name: "Input tokens", Word: "input tokens", Get: func(r Run) float64 { return r.Input }},
		{Name: "Time to finish", Word: "time to finish", Get: Wall},
		{Name: "Rating", Word: "ratings", Get: Rating},
	}
	if s.HasAppTime {
		all = append(all, Measure{Name: "App run time", Word: "app run time", Get: func(r Run) float64 { return r.AppSeconds }})
	}
	if s.HasCost {
		all = append(all, Measure{Name: "Output tokens", Word: "output tokens", Get: func(r Run) float64 { return r.Output }},
			Measure{Name: "Cost at API rates", Word: "cost", Get: Cost})
	}
	if s.HasMemory {
		all = append(all, Measure{Name: "App avg memory", Word: "app average memory", Get: AppOwnAvg},
			Measure{Name: "Container avg memory", Word: "container average memory", Get: ContainerOwnAvg})
	}
	done, n := s.split().sets(Rating)
	s.CompleteSets, s.AllSets = len(done), n
	if len(done) < 5 {
		return fmt.Errorf("only %d complete matched sets: too few to compare %ss (want at least 5)", len(done), s.Kind())
	}
	s.Measures = s.split().compare(all)
	if s.ByModel() {
		s.ByLanguage = map[string][]Measure{}
		for _, p := range s.Programs {
			if done, _ := s.languages(p).sets(Rating); len(done) < 5 {
				return fmt.Errorf("only %d complete matched sets of languages for %s (want at least 5)", len(done), p.Name)
			}
			s.ByLanguage[p.ID] = s.languages(p).compare(all)
		}
	}
	return nil
}

func (q split) compare(all []Measure) (out []Measure) {
	for _, m := range all {
		sets, _ := q.sets(m.Get)
		if len(sets) < 5 {
			fmt.Printf("note: %s was measured in %d complete sets only, so it is left out of the noise chart\n", m.Name, len(sets))
			continue
		}
		zero := false
		for _, v := range sets {
			for i := range v {
				zero = zero || v[i] <= 0
				v[i] = math.Log(v[i])
			}
		}
		if zero { // a ratio needs positive values
			fmt.Printf("note: %s has zeros, so it is left out of the noise chart\n", m.Name)
			continue
		}
		m.shuffle(q.groups, sets)
		out = append(out, m)
	}
	slices.SortStableFunc(out, func(a, b Measure) int {
		switch {
		case a.Ratio > b.Ratio:
			return -1
		case a.Ratio < b.Ratio:
			return 1
		}
		return 0
	})
	return out
}

func (m *Measure) shuffle(groups []Group, sets [][]float64) {
	n := len(groups)
	spread := func(sum []float64) float64 {
		return math.Exp((slices.Max(sum) - slices.Min(sum)) / float64(len(sets)))
	}
	obs := make([]float64, n)
	for _, v := range sets {
		for i, x := range v {
			obs[i] += x
		}
	}
	m.Ratio = spread(obs)
	m.Low = groups[slices.Index(obs, slices.Min(obs))]
	m.High = groups[slices.Index(obs, slices.Max(obs))]
	rng := rand.New(rand.NewPCG(1, 2)) // fixed seed, so a rebuild prints the same band
	sim := make([]float64, shuffles)
	sum := make([]float64, n)
	for i := range sim {
		clear(sum)
		for _, v := range sets {
			for j, q := range rng.Perm(n) {
				sum[j] += v[q]
			}
		}
		sim[i] = spread(sum)
	}
	slices.Sort(sim)
	m.Band = sim[shuffles*95/100]
}

// Explained is the share of rating variance between groups.
func Explained(rs []Run, key func(Run) string) float64 {
	g := Mean(Vals(rs, Rating))
	tot, bet := 0.0, 0.0
	groups := map[string][]float64{}
	for _, r := range rs {
		tot += (r.Rating - g) * (r.Rating - g)
		groups[key(r)] = append(groups[key(r)], r.Rating)
	}
	if tot == 0 {
		return 0
	}
	for _, v := range groups {
		bet += float64(len(v)) * (Mean(v) - g) * (Mean(v) - g)
	}
	return bet / tot
}

// Lead is one model's rating in one language relative to its own average, on
// each of the two programs.
type Lead struct {
	Model    Model
	Language string
	X, Y     float64
}

// Preferences returns every model and language present on both programs, and
// the correlation between the two.
func (s *Study) Preferences() ([]Lead, float64) {
	var out []Lead
	for _, m := range s.Models {
		dev := func(p, l string) (float64, bool) {
			g := s.Pick(Where{Program: p, Model: m.ID})
			v := Pick(g, Where{Language: l})
			if len(v) == 0 {
				return 0, false
			}
			return Mean(Vals(v, Rating)) - Mean(Vals(g, Rating)), true
		}
		for _, l := range s.Languages {
			x, a := dev(s.Programs[0].ID, l)
			y, b := dev(s.Programs[1].ID, l)
			if a && b {
				out = append(out, Lead{m, l, x, y})
			}
		}
	}
	xy, xx, yy := 0.0, 0.0, 0.0
	for _, d := range out {
		xy, xx, yy = xy+d.X*d.Y, xx+d.X*d.X, yy+d.Y*d.Y
	}
	if xx == 0 || yy == 0 {
		return out, 0
	}
	return out, xy / math.Sqrt(xx*yy)
}

// Lightest counts the complete sets in which each group had the lowest app
// memory, and returns the leader. Sets with an app that was not measured are left
// out.
func (s *Study) Lightest() (g Group, wins, of int) {
	n := make([]int, len(s.Groups()))
	sets, _ := s.split().sets(App)
	for _, v := range sets {
		n[slices.Index(v, slices.Min(v))]++
	}
	i := slices.Index(n, slices.Max(n))
	return s.Groups()[i], n[i], len(sets)
}
