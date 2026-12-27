package study

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

var names = map[string]string{"go": "Go", "rust": "Rust", "python": "Python", "typescript": "TypeScript", "javascript": "JavaScript", "csharp": "C#", "cpp": "C++"}

// ShortLang is for narrow columns.
func ShortLang(l string) string {
	if s := map[string]string{"typescript": "TS", "javascript": "JS", "python": "Py"}[l]; s != "" {
		return s
	}
	return Lang(l)
}

// Lang is a language's display name.
func Lang(id string) string {
	if n := names[id]; n != "" {
		return n
	}
	return strings.ToUpper(id[:1]) + id[1:]
}

// Join lists words as "a, b and c".
func Join(w []string) string {
	if len(w) < 2 {
		return strings.Join(w, "")
	}
	return strings.Join(w[:len(w)-1], ", ") + " and " + w[len(w)-1]
}

func upper(s string) string { return strings.ToUpper(s[:1]) + s[1:] }
func lower(s string) string { return strings.ToLower(s[:1]) + s[1:] }

// Noun is a program's name inside a sentence.
func (p Program) Noun() string { return lower(p.Name) }

func plural(n int, w string) string {
	if n == 1 {
		return "1 " + w
	}
	return fmt.Sprintf("%d %ss", n, w)
}

func word(n int) string {
	w := []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten"}
	if n < len(w) {
		return w[n]
	}
	return strconv.Itoa(n)
}

func (s *Study) GroupNames() []string {
	var out []string
	for _, g := range s.Groups() {
		out = append(out, g.Short)
	}
	return out
}

func (s *Study) DocTitle() string {
	if s.Config.Title != "" {
		return s.Config.Title
	}
	return fmt.Sprintf("%s across %d agent coding runs", Join(s.GroupNames()), len(s.Runs))
}

func (s *Study) title(page, auto string) string {
	if t := s.Titles[page]; t != "" {
		return t
	}
	return auto
}

func (s *Study) words(keep func(Measure) bool) []string {
	var out []string
	for _, m := range s.Measures {
		if keep(m) {
			out = append(out, m.Word)
		}
	}
	return out
}

func (s *Study) find(word string) *Measure {
	for i := range s.Measures {
		if s.Measures[i].Word == word {
			return &s.Measures[i]
		}
	}
	return nil
}

// Shares returns the rating variance between languages and between models,
// per program.
func (s *Study) Shares() (lang, model []float64) {
	for _, p := range s.Programs {
		g := s.Pick(Where{Program: p.ID})
		lang = append(lang, Explained(g, func(r Run) string { return r.Language }))
		model = append(model, Explained(g, func(r Run) string { return r.Model }))
	}
	return
}

func (s *Study) followsModel() bool {
	m := s.find("ratings")
	if s.ByModel() || m == nil || m.Ratio > m.Band {
		return false
	}
	l, k := s.Shares()
	for i := range l {
		if k[i] < 2*l[i] {
			return false
		}
	}
	return true
}

func (s *Study) AveragesTitle() string {
	if s.ByModel() {
		return s.title("averages", s.leaders())
	}
	t := "Language made no clear difference."
	if c := s.words(Measure.Clear); len(c) > 0 {
		t = "Language changed " + Join(c) + "."
	}
	if s.followsModel() {
		t += " Ratings followed the model."
	}
	return s.title("averages", t)
}

// leaders names the best rated and the cheapest model, but only where the
// difference is larger than noise.
func (s *Study) leaders() string {
	r, c := s.find("ratings"), s.find("cost")
	rated, cost := r != nil && r.Clear(), c != nil && c.Clear()
	switch {
	case rated && cost && r.High == c.Low:
		return r.High.Short + " rated highest and cost least"
	case rated && cost:
		return fmt.Sprintf("%s rated highest, %s cost least", r.High.Short, c.Low.Short)
	case rated:
		return r.High.Short + " rated highest. Cost did not separate the models."
	case cost:
		return "Ratings did not separate the models. " + c.Low.Short + " cost least."
	}
	return "Neither ratings nor cost separated the models"
}

func (s *Study) AveragesDeck() string {
	most := 0
	for _, m := range s.Models {
		e := map[string]bool{}
		for _, r := range s.Pick(Where{Model: m.ID}) {
			e[r.Effort] = true
		}
		most = max(most, len(e))
	}
	if s.ByModel() {
		n := map[string]bool{}
		for _, r := range s.Runs {
			n[r.Repeat] = true
		}
		return fmt.Sprintf("%d agent coding runs: %d models, %s, %s languages each, %s runs per combination. Values are averages unless marked.",
			len(s.Runs), len(s.Models), plural(len(s.Programs), "program"), word(len(s.Programs[0].Languages)), word(len(n)))
	}
	return fmt.Sprintf("%d agent coding runs: %d models, %d languages, %s, %s. Values are averages unless marked.",
		len(s.Runs), len(s.Models), len(s.Languages), plural(len(s.Programs), "program"), plural(most, "effort level"))
}

func (s *Study) EffectsTitle() string {
	return s.title("effects", map[bool]string{true: "Which differences are larger than noise", false: "Which language differences are larger than noise"}[s.ByModel()])
}

func (s *Study) EffectsDeck() string {
	same := "same program, model and effort, different language"
	if s.ByModel() {
		var n []string
		for _, p := range s.Programs {
			sets, _ := s.languages(p).sets(Rating)
			n = append(n, fmt.Sprintf("%d (%s)", len(sets), p.Short))
		}
		return fmt.Sprintf("Models compare in %d matched sets of %s, languages in %s sets of %s. Within a set only the model or the language differs, never the machine.",
			s.CompleteSets, word(len(s.Models)), Join(n), word(len(s.Programs[0].Languages)))
	}
	t := fmt.Sprintf("Runs compare in %d matched sets of %s: %s.", s.CompleteSets, word(len(s.Groups())), same)
	if n := s.AllSets - s.CompleteSets; n > 0 {
		t += fmt.Sprintf(" %s with a missing run %s left out.", upper(plural(n, "set")), map[bool]string{true: "is", false: "are"}[n == 1])
	}
	return t
}

func (s *Study) EffectsPoints() []string {
	var out []string
	inside := s.words(func(m Measure) bool { return m.Ratio <= m.Band })
	clear := s.words(Measure.Clear)
	if len(clear) > 0 {
		v := "differ"
		if len(clear) == 1 && !strings.HasSuffix(clear[0], "s") {
			v = "differs"
		}
		out = append(out, fmt.Sprintf("%s %s by more than shuffled labels do.", upper(Join(clear)), v))
	} else {
		out = append(out, "No measure is clearly wider than shuffled labels.")
	}
	if len(inside) > 0 && len(clear) > 0 {
		v := "do"
		if len(inside) == 1 && !strings.HasSuffix(inside[0], "s") {
			v = "does"
		}
		out = append(out, fmt.Sprintf("%s %s not.", upper(Join(inside)), v))
	}
	if e := s.words(Measure.Edge); len(e) > 1 {
		out = append(out, fmt.Sprintf("%s sit on the edge of their bands. With %s measures tested, treat those as unproven.", upper(Join(e)), word(len(s.Measures))))
	}
	for _, m := range s.Measures {
		if m.Edge() && len(s.words(Measure.Edge)) == 1 {
			out = append(out, fmt.Sprintf("%s sits on the edge of its band (%.2f× against %.2f×). With %s measures tested, treat that one as unproven.", upper(m.Word), m.Ratio, m.Band, word(len(s.Measures))))
		}
	}
	gap := func(w func(i int) Where, n int) float64 {
		var v []float64
		for i := range n {
			v = append(v, Mean(Vals(s.Pick(w(i)), Rating)))
		}
		return slices.Max(v) - slices.Min(v)
	}
	return append(out, fmt.Sprintf("Average ratings differ by %.1f points between languages and by %.1f points between models.",
		gap(func(i int) Where { return Where{Language: s.Languages[i]} }, len(s.Languages)),
		gap(func(i int) Where { return Where{Model: s.Models[i].ID} }, len(s.Models))))
}

func gib(mib float64) string { return strconv.FormatFloat(mib/1024, 'f', -1, 64) + " GiB" }

func (s *Study) under(lim float64) int {
	n := 0
	for _, r := range s.Runs {
		if r.Container < lim {
			n++
		}
	}
	return n
}

// typical is the smallest power-of-two limit that more than half of the runs
// stayed under.
func (s *Study) typical() float64 {
	t := 256.0
	for s.under(t)*2 <= len(s.Runs) && t < s.MemoryCapMiB {
		t *= 2
	}
	return t
}

func (s *Study) ContainerTitle() string {
	p1 := Median(Vals(s.Runs, func(r Run) float64 { return r.Peak1 }))
	p60 := Median(Vals(s.Runs, func(r Run) float64 { return r.Peak60 }))
	mem := "Most runs stayed under " + gib(s.typical())
	if s.typical() >= s.MemoryCapMiB {
		mem = "Half the runs came close to the " + gib(s.MemoryCapMiB) + " cap"
	}
	if s.ByModel() { // each machine has its own limits
		return s.title("container", mem+" of memory")
	}
	cpu := fmt.Sprintf("peaked under the %g-core cap", s.CPUCap)
	switch {
	case p1 >= .95*s.CPUCap && p60 < .5*s.CPUCap:
		cpu = fmt.Sprintf("filled all %g cores only in short bursts", s.CPUCap)
	case p1 >= .95*s.CPUCap:
		cpu = fmt.Sprintf("filled all %g cores", s.CPUCap)
	}
	return s.title("container", mem+" and "+cpu)
}

func (s *Study) ContainerNote() string {
	t := s.typical()
	out := fmt.Sprintf("%d of %d runs stayed under %s", s.under(t), len(s.Runs), gib(t))
	lim := t
	if t*2 < s.MemoryCapMiB {
		lim = t * 2
		out += fmt.Sprintf(" and %d under %s", s.under(lim), gib(lim))
	}
	out += "."
	if n := len(s.Runs) - s.under(lim); n > 0 {
		var who []string
		help := 0
		for _, m := range s.Models {
			hit := false
			for _, r := range s.Pick(Where{Model: m.ID}) {
				if r.Container >= lim {
					hit = true
					if r.Helpers > 0 {
						help++
					}
				}
			}
			if hit {
				who = append(who, m.Short)
			}
		}
		if len(who) <= 3 {
			out += fmt.Sprintf(" Those above that were led by %s (%d), %d with helper agents.", Join(who), n, help)
		} else {
			out += fmt.Sprintf(" The %d above that came from %d models, %d with helper agents.", n, len(who), help)
		}
	}
	killed := 0
	for _, r := range s.Runs {
		if r.OOM > 0 {
			killed++
		}
	}
	if killed > 0 {
		return out + fmt.Sprintf(" %s had processes killed at the memory cap.", upper(plural(killed, "run")))
	}
	return out + " No run had a process killed for memory."
}

// lightestLanguages words the clear app memory results per program.
func (s *Study) lightestLanguages() string {
	won := map[string][]string{}
	var order []string
	for _, p := range s.Programs {
		for _, m := range s.ByLanguage[p.ID] {
			if m.Word == "app memory" && m.Clear() {
				if won[m.Low.Name] == nil {
					order = append(order, m.Low.Name)
				}
				won[m.Low.Name] = append(won[m.Low.Name], "the "+p.Short)
			}
		}
	}
	var t []string
	for _, l := range order {
		t = append(t, l+" on "+Join(won[l]))
	}
	if len(t) == 0 {
		return "Language did not clearly change app memory"
	}
	return "Least app memory: " + strings.Join(t, ", ")
}

func (s *Study) AppTitle() string {
	if s.ByModel() {
		return s.title("app", s.lightestLanguages())
	}
	g, n, of := s.Lightest()
	t := fmt.Sprintf("%s apps used the least memory in %d of %d sets", g.Short, n, of)
	if n*2 <= of {
		t = fmt.Sprintf("No %s was lightest in most sets: %s led %d of %d", s.Kind(), g.Short, n, of)
	}
	return s.title("app", t)
}

// Disjoint reports whether no two groups' app memory ranges overlap.
func (s *Study) Disjoint(program string) bool {
	type span struct{ lo, hi float64 }
	var v []span
	for _, g := range s.Groups() {
		a := Vals(s.Of(g, Where{Program: program}), App)
		if len(a) == 0 {
			return false
		}
		v = append(v, span{slices.Min(a), slices.Max(a)})
	}
	slices.SortFunc(v, func(a, b span) int {
		if a.lo < b.lo {
			return -1
		}
		return 1
	})
	for i := 1; i < len(v); i++ {
		if v[i].lo <= v[i-1].hi {
			return false
		}
	}
	return true
}

// AppNote says whether the lightest group stays lightest among the runs
// that passed the withheld check.
func (s *Study) AppNote() string {
	var out []string
	for _, p := range s.Programs {
		if p.Check == nil {
			continue
		}
		low := func(outcome string) (string, int, int) {
			best, name, a, b := math.Inf(1), "", math.MaxInt, 0
			for _, q := range s.Groups() {
				g := s.Of(q, Where{Program: p.ID, Outcome: outcome})
				a, b = min(a, len(g)), max(b, len(g))
				if len(g) == 0 {
					continue
				}
				if v := Mean(Vals(g, App)); v < best {
					best, name = v, q.Short
				}
			}
			return name, a, b
		}
		every, _, _ := low("")
		done, a, b := low(Finished)
		count := fmt.Sprintf("%d to %d runs", a, b)
		if a == b {
			count = plural(a, "run")
		}
		switch {
		case b == 0:
			out = append(out, fmt.Sprintf("No %s run %s.", p.Noun(), p.Check.Phrase))
		case done != every:
			out = append(out, fmt.Sprintf("Among %s runs that %s, %s averaged less memory than %s. That leaves %s per %s, so that ranking is weak.", p.Noun(), p.Check.Phrase, done, every, count, s.Kind()))
		default:
			out = append(out, fmt.Sprintf("%s also averaged least among %s runs that %s (%s per %s).", done, p.Noun(), p.Check.Phrase, count, s.Kind()))
		}
	}
	return strings.Join(out, " ")
}

func (s *Study) RatingsTitle() string {
	t := "Ratings did not separate the " + s.Kind() + "s"
	if m := s.find("ratings"); m != nil && m.Clear() {
		t = "Ratings differed by " + s.Kind()
	} else if s.followsModel() {
		t = "Ratings tracked the model, not the language"
	}
	return s.title("ratings", t)
}

func (s *Study) RatingsDeck() string {
	l, m := s.Shares()
	if s.ByModel() {
		shares := func(v []float64) (out []string) {
			for i, p := range s.Programs {
				out = append(out, fmt.Sprintf("%.0f%% (%s)", v[i]*100, p.Short))
			}
			return
		}
		// With unrelated labels the expected share is (groups-1)/(runs-1).
		n := float64(len(s.Pick(Where{Program: s.Programs[0].ID})) - 1)
		return fmt.Sprintf("The model accounts for %s of rating variance, the language for %s. Chance alone gives about %.0f%% and %.0f%%.",
			Join(shares(m)), Join(shares(l)), 100*float64(len(s.Models)-1)/n, 100*float64(len(s.Programs[0].Languages)-1)/n)
	}
	if len(l) == 1 {
		return fmt.Sprintf("Language accounts for %.0f%% of rating variance. The model accounts for %.0f%%.", l[0]*100, m[0]*100)
	}
	return fmt.Sprintf("Language accounts for %.0f%% of rating variance on the %s and %.0f%% on the %s. The model accounts for %.0f%% and %.0f%%.",
		l[0]*100, s.Programs[0].Noun(), l[1]*100, s.Programs[1].Noun(), m[0]*100, m[1]*100)
}

// TokensTitle names the cheapest and dearest model when cost clearly differs.
func (s *Study) TokensTitle() string {
	m := s.find("cost")
	if m == nil || !m.Clear() {
		return s.title("tokens", "Cost per run did not separate the models")
	}
	avg := func(g Group) float64 { return Mean(Vals(s.Of(g, Where{}), Cost)) }
	return s.title("tokens", fmt.Sprintf("%s cost least per run, %s most: $%.2f against $%.2f", m.Low.Short, m.High.Short, avg(m.Low), avg(m.High)))
}

// LanguagesTitle counts, per program, the measures on which languages clearly
// differ.
func (s *Study) LanguagesTitle() string {
	var t []string
	for i, p := range s.Programs {
		n := 0
		for _, m := range s.ByLanguage[p.ID] {
			if m.Clear() {
				n++
			}
		}
		of := ""
		if i == 0 {
			of = fmt.Sprintf(" of %d measures", len(s.ByLanguage[p.ID]))
		}
		t = append(t, fmt.Sprintf("%d%s on the %s", n, of, p.Short))
	}
	return s.title("languages", "Language clearly changed "+Join(t))
}

// HelperShare and CachedShare are percentages over all of the runs' tokens,
// so long runs weigh more than short ones.
func HelperShare(rs []Run) float64 {
	h, t := 0.0, 0.0
	for _, r := range rs {
		h, t = h+r.Helper, t+r.Input+r.Output
	}
	return 100 * h / t
}

func CachedShare(rs []Run) float64 {
	c, t := 0.0, 0.0
	for _, r := range rs {
		c, t = c+r.Cached, t+r.Input
	}
	return 100 * c / t
}

// PerFinished is the cost of all the runs divided by those that passed the
// withheld check. ok is false when none did.
func PerFinished(rs []Run) (usd float64, ok bool) {
	n := len(Pick(rs, Where{Outcome: Finished}))
	if n == 0 {
		return 0, false
	}
	return Mean(Vals(rs, Cost)) * float64(len(rs)) / float64(n), true
}

func PreferenceTitle(r float64) string {
	switch {
	case r >= .6:
		return "Language preferences by model carried over"
	case r >= .3:
		return "Language preferences by model carried over only weakly"
	}
	return "Language preferences by model did not carry over"
}

// Tally counts outcomes as "finished / open / failed".
func Tally(rs []Run) string {
	return fmt.Sprintf("%d / %d / %d", len(Pick(rs, Where{Outcome: Finished})), len(Pick(rs, Where{Outcome: Open})), len(Pick(rs, Where{Outcome: Failed})))
}
