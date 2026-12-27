package main

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"ahbs/study"
)

type Run = study.Run
type Where = study.Where
type Group = study.Group

// doc is one PDF being drawn. Overflow collects pages that ran out of room.
type doc struct {
	*PDF
	*study.Study
	over []error
}

const bottom = PH - 38 // last usable text baseline

func draw(s *study.Study, path string) error {
	d := &doc{PDF: newPDF(path, s.DocTitle(), s.Author, s.Pages()), Study: s}
	d.averages()
	if s.ByModel() {
		d.languageAverages()
		d.combinations()
		d.noise()
		d.ratingsAndCost()
		d.tokens()
		d.container()
		d.apps()
	} else {
		d.effects()
		d.container()
		d.appMemory()
		d.ratings()
	}
	d.details()
	for _, p := range s.Programs {
		if s.ByModel() {
			d.rawByModel(p)
		} else {
			d.raw(p)
		}
	}
	if s.HasMemory {
		d.rawMemory()
	}
	if err := d.finish(); err != nil {
		return err
	}
	if len(d.over) > 0 {
		return fmt.Errorf("does not fit: %v", d.over)
	}
	return nil
}

// ---- shared pieces ----

// foot closes a page. y is the last baseline drawn on it.
func (d *doc) foot(y float64) {
	if y > bottom+.5 {
		d.over = append(d.over, fmt.Errorf("page %d runs %.0f pt past the footer: shorten its text", d.page, y-bottom))
	}
	d.line(ML, PH-34, PW-ML, PH-34, .6, cRule, 1)
	d.drawText(ML, PH-20, d.DocTitle(), 8.5, wReg, cDim)
	d.drawTextRight(PW-ML, PH-20, fmt.Sprintf("%d / %d", d.page, d.total), 8.5, wReg, cDim)
}

// head draws a page title and its deck, returning the next y.
func (d *doc) head(title, deck string) float64 {
	d.nextPage(title)
	y := 56.0
	for _, l := range d.wrapLines(title, UW, 20, wBold) {
		d.drawText(ML, y, l, 20, wBold, cInk)
		y += 25
	}
	return d.drawWrapped(ML, y, UW, deck, 11, 15.5, wReg, cSoft) + 14
}

// chartTitle draws a chart heading and the line saying what is plotted.
func (d *doc) chartTitle(y float64, title, what string) float64 {
	d.drawText(ML, y, title, 12, wBold, cInk)
	return d.drawWrapped(ML, y+15, UW, what, 9.5, 13, wReg, cDim) + 8
}

// para draws closing text and returns its last baseline.
func (d *doc) para(y float64, s string) float64 {
	return d.drawWrapped(ML, y, UW, s, 11, 15.5, wReg, cSoft) - 15.5
}

func (d *doc) bullet(y float64, s string) float64 {
	d.circle(ML+2.5, y-3.5, 1.7, cDim, 1)
	return d.drawWrapped(ML+13, y, UW-13, s, 11, 15.5, wReg, cSoft) + 5
}

func (d *doc) note(y float64, s string) float64 {
	d.circle(ML+2.5, y-3.3, 1.6, cDim, 1)
	return d.drawWrapped(ML+13, y, UW-13, s, 10.5, 14, wReg, cSoft) + 4
}

// look is a group's colour and shape. A language's stay fixed across studies;
// models take theirs in study.json order.
type look struct{ col, shape int }

var looks = []look{{0x338ced, 0}, {0xe76624, 1}, {0x00a888, 2}, {0xd28e05, 3}}
var fixed = map[string]int{"go": 0, "rust": 1, "python": 2, "typescript": 3}

func (d *doc) look(lang string) look {
	if i := slices.IndexFunc(d.Models, func(m study.Model) bool { return d.ByModel() && m.ID == lang }); i >= 0 {
		return looks[i]
	}
	if i, ok := fixed[lang]; ok {
		return looks[i]
	}
	var free []int
	for i := range looks {
		if !slices.ContainsFunc(d.Languages, func(l string) bool { k, ok := fixed[l]; return ok && k == i }) {
			free = append(free, i)
		}
	}
	n := 0
	for _, l := range d.Languages {
		if l == lang {
			break
		}
		if _, ok := fixed[l]; !ok {
			n++
		}
	}
	return looks[free[n]]
}

// mark draws a group's dot shape, so colour is never the only cue.
func (d *doc) mark(lang string, x, y, r float64) {
	k := d.look(lang)
	for i, c := range []int{cBG, k.col} {
		q := r + 1.2*float64(1-i)
		switch k.shape {
		case 0:
			d.circle(x, y, q, c, 1)
		case 1:
			d.fillRect(x-q*.88, y-q*.88, q*1.76, q*1.76, c, 1)
		case 2:
			d.poly([][2]float64{{x, y - q*1.2}, {x + q*1.12, y + q*.85}, {x - q*1.12, y + q*.85}}, c, 1)
		default:
			d.poly([][2]float64{{x, y - q*1.25}, {x + q*1.25, y}, {x, y + q*1.25}, {x - q*1.25, y}}, c, 1)
		}
	}
}

func (d *doc) legend(x, y, size float64) {
	for _, g := range d.Groups() {
		d.mark(g.ID, x+3, y-3.3, 3.2)
		d.drawText(x+12, y, g.Short, size, wReg, cSoft)
		x += 29 + d.textWidth(g.Short, size, wReg)
	}
}

// strip draws one row of dots, spreading ties vertically by up to 9.6 pt.
func (d *doc) strip(cy float64, v []float64, sx func(float64) float64, lang string) {
	c := slices.Clone(v)
	slices.Sort(c)
	var placed [][2]float64
	for _, q := range c {
		x, dy := sx(q), 0.0
		for k := 0; ; k++ {
			dy = float64((k+1)/2) * 4.8
			if k%2 == 1 {
				dy = -dy
			}
			if k > 4 {
				dy = 0
				break
			}
			if !slices.ContainsFunc(placed, func(o [2]float64) bool { return math.Hypot(o[0]-x, o[1]-dy) < 5.2 }) {
				break
			}
		}
		placed = append(placed, [2]float64{x, dy})
		if lang != "" {
			d.mark(lang, x, cy+dy, 2.8)
		} else {
			d.circle(x, cy+dy, 4, cBG, 1)
			d.circle(x, cy+dy, 2.8, 0x8d99a6, 1)
		}
	}
	x := sx(study.Mean(v))
	d.fillRect(x-1.8, cy-9.8, 3.6, 19.6, cBG, 1)
	d.fillRect(x-1, cy-9, 2, 18, cInk, 1)
}

func comma(v float64) string {
	s := strconv.Itoa(int(math.Round(v)))
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func one(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }
func pct(v float64) string { return one(v) + "%" }

// mib and sec keep a decimal only where it carries information.
func mib(v float64) string {
	if math.IsNaN(v) {
		return "–"
	}
	if v < 100 {
		return one(v)
	}
	return comma(v)
}

func sec(v float64) string {
	if v < 10 {
		return strconv.FormatFloat(v, 'f', 2, 64)
	}
	return mib(v)
}

func signed(v float64) string {
	switch s := strconv.FormatFloat(math.Abs(v), 'f', 0, 64); {
	case v < 0:
		return "−" + s
	case v > 0:
		return "+" + s
	default:
		return s
	}
}

// ---- 1: averages ----

type cell struct {
	name string
	show func([]Run) string
}

func avg(f func(Run) float64, show func(float64) string) func([]Run) string {
	return func(g []Run) string {
		v := study.Vals(g, f)
		if len(v) == 0 {
			return "–"
		}
		return show(study.Mean(v))
	}
}

// both shows memory with file cache, and in brackets without what can go at once.
func both(with, without func(Run) float64, show func(float64) string) func([]Run) string {
	return func(g []Run) string { return avg(with, show)(g) + " (" + avg(without, show)(g) + ")" }
}

func top(f func(Run) float64, show func(float64) string) func([]Run) string {
	return func(g []Run) string { return show(slices.Max(study.Vals(g, f))) }
}

func (d *doc) rows(p study.Program) []cell {
	r := []cell{{"Rating, 0–100", avg(study.Rating, one)}}
	if p.Check != nil {
		r = append(r, cell{p.Check.Name + ": finished / open / failed", study.Tally})
	}
	r = append(r,
		cell{"Time to finish, min", avg(study.Wall, comma)},
		cell{"CPU time, s", avg(func(r Run) float64 { return r.CPU }, comma)},
		cell{"Container CPU, busiest 60 s, cores", avg(func(r Run) float64 { return r.Peak60 }, one)})
	if d.HasMemory {
		r = append(r,
			cell{"Container avg, MiB (no cache)", both(study.ContainerAvg, study.ContainerOwnAvg, comma)},
			cell{"Container max, MiB (no cache)", both(study.Container, study.ContainerOwn, comma)},
			cell{"App avg, MiB (no cache)", both(study.AppAvg, study.AppOwnAvg, mib)},
			cell{"App max, MiB (no cache)", both(study.App, study.AppOwn, mib)})
	} else {
		r = append(r,
			cell{"Container peak memory, MiB", avg(study.Container, comma)},
			cell{"Container peak memory, highest run", top(study.Container, comma)},
			cell{"App peak memory, MiB", avg(study.App, mib)})
	}
	if d.HasAppTime {
		r = append(r, cell{"App run time, s", avg(appSeconds, sec)})
	}
	r = append(r,
		cell{"Lines added", avg(func(r Run) float64 { return r.Lines }, comma)},
		cell{"Test share of code", avg(func(r Run) float64 { return r.TestPct }, pct)})
	if d.HasCost {
		r = append(r, cell{"Input tokens, millions", avg(input, one)}, cell{"Output tokens, thousands", avg(output, comma)},
			cell{"Cost at API rates", avg(study.Cost, usd)})
	}
	return r
}

func appSeconds(r Run) float64 { return r.AppSeconds }

func input(r Run) float64  { return r.Input / 1e6 }
func output(r Run) float64 { return r.Output / 1e3 }
func usd(v float64) string { return "$" + strconv.FormatFloat(v, 'f', 2, 64) }

// table draws one averages table, a column per group, and returns the next y.
func (d *doc) table(y, pitch float64, title string, names []string, groups [][]Run, rows []cell) float64 {
	d.drawText(ML, y, title, 12, wBold, cInk)
	first := 262.0
	if len(names) > 5 {
		first = 248
	}
	step := (PW - ML - first) / float64(len(names)-1)
	for i, n := range names {
		d.drawTextRight(first+step*float64(i), y, n, 9.5, wReg, cDim)
	}
	y += 5
	for _, r := range rows {
		d.line(ML, y, PW-ML, y, .6, cRule, 1)
		d.drawText(ML, y+12, r.name, 10, wReg, cSoft)
		for i, g := range groups {
			d.drawTextRight(first+step*float64(i), y+12, r.show(g), 10, wReg, cInk)
		}
		y += pitch
	}
	return y + 19
}

// languageAverages repeats the page 1 rows with a column per language.
func (d *doc) languageAverages() {
	y := d.head(d.LanguagesTitle(), "The same runs grouped by language. Every model built each language the same number of times.") - 2
	n := 0
	for _, p := range d.Programs {
		n += len(d.rows(p))
	}
	pitch := min(17.1, (bottom+22-y-24*float64(len(d.Programs)))/float64(n))
	for _, p := range d.Programs {
		var names []string
		var g [][]Run
		for _, l := range p.Languages {
			names, g = append(names, study.Lang(l)), append(g, d.Pick(Where{Program: p.ID, Language: l}))
		}
		y = d.table(y, pitch, p.Name, names, g, d.rows(p))
	}
	d.foot(y - 24)
}

func (d *doc) averages() {
	y := d.head(d.AveragesTitle(), d.AveragesDeck()) - 2
	var model []cell
	for _, p := range d.Programs {
		on := func(f func([]Run) string) func([]Run) string {
			return func(g []Run) string { return f(study.Pick(g, Where{Program: p.ID})) }
		}
		model = append(model, cell{"Rating, " + p.Short, on(avg(study.Rating, one))})
	}
	for _, p := range d.Programs {
		if p.Check != nil {
			model = append(model, cell{p.Check.Name + ": finished / open / failed", func(g []Run) string { return study.Tally(study.Pick(g, Where{Program: p.ID})) }})
		}
	}
	for _, p := range d.Programs {
		model = append(model, cell{"Time to finish, " + p.Short + ", min", func(g []Run) string {
			return avg(study.Wall, comma)(study.Pick(g, Where{Program: p.ID}))
		}})
	}
	model = append(model, cell{"Container peak memory, highest run", top(study.Container, comma)})

	var full []string
	for _, m := range d.Models {
		full = append(full, m.Name)
	}
	about := "Models: " + strings.Join(full, ", ") + "."
	if d.HasMemory {
		about += " No cache: without the file cache that the system can drop at once."
	}
	names := d.wrapLines(about, UW, 9, wReg)
	if d.ByModel() {
		model = nil // the program tables already show it
	}
	n := len(model)
	for _, p := range d.Programs {
		n += len(d.rows(p))
	}
	blocks := float64(len(d.Programs) + 1)
	pitch := min(17.1, (bottom+3-11*float64(len(names)-1)-y-24*blocks)/float64(n))
	if pitch < 13.5 {
		d.over = append(d.over, fmt.Errorf("page 1 has too many rows (%d)", n))
	}
	for _, p := range d.Programs {
		var g [][]Run
		for _, q := range d.Groups() {
			g = append(g, d.Of(q, Where{Program: p.ID}))
		}
		y = d.table(y, pitch, p.Name, d.GroupNames(), g, d.rows(p))
	}
	var short []string
	var g [][]Run
	for _, m := range d.Models {
		short, g = append(short, m.Short), append(g, d.Pick(Where{Model: m.ID}))
	}
	if len(model) > 0 {
		y = d.table(y, pitch, "By model", short, g, model)
	}
	y -= 3
	for i, l := range names {
		d.drawText(ML, y+11*float64(i), l, 9, wReg, cDim)
	}
	d.foot(y + 11*float64(len(names)-1))
}

// ---- 2: which measures move with the group ----

func (d *doc) effects() {
	y := d.head(d.EffectsTitle(), d.EffectsDeck())
	y = d.spread(y, 288) + 30
	for _, s := range d.EffectsPoints() {
		y = d.bullet(y, s)
	}
	d.foot(y - 20.5)
}

// spread charts every measure's ratio against its noise band in h points, and
// returns the bottom edge.
func (d *doc) spread(y, h float64) float64 {
	y = d.chartTitle(y, "Spread between "+d.Kind()+"s, by measure",
		"Highest "+d.Kind()+" average divided by lowest (geometric means, log scale). The grey band is where 95% of results land when "+d.Kind()+" labels are shuffled within each set, so a dot inside it is indistinguishable from noise.")
	es := d.Measures
	most := 4.0
	for _, e := range es {
		most = max(most, e.Ratio*1.05, e.Band*1.05)
	}
	pow := math.Ceil(math.Log2(most))
	x0, x1 := 168.0, 378.0
	sx := func(v float64) float64 { return x0 + (x1-x0)*math.Log2(v)/pow }
	top := y + 14
	rh := h / float64(len(es))
	bot := top + h
	for t := 0.0; t <= pow; t += math.Ceil(pow / 5) {
		v := math.Exp2(t)
		d.line(sx(v), top, sx(v), bot, .6, cRule, 1)
		d.drawTextCenter(sx(v), top-5, fmt.Sprintf("%g×", v), 9, wReg, cDim)
	}
	d.drawText(x1+20, top-5, "Lowest to highest", 9, wReg, cDim)
	for i, e := range es {
		cy := top + rh*(float64(i)+.5)
		d.drawText(ML, cy+3.5, e.Name, 11, wReg, cInk)
		d.fillRect(sx(1), cy-7, sx(e.Band)-sx(1), 14, cBand, 1)
		c := cSoft
		lx := sx(max(e.Ratio, e.Band)) + 8
		if e.Ratio > e.Band {
			c = cInk
		}
		d.circle(sx(e.Ratio), cy, 5.7, cBG, 1)
		d.circle(sx(e.Ratio), cy, 4.5, c, 1)
		f := "%.2f×"
		if e.Ratio >= 10 {
			f = "%.1f×"
		}
		t := fmt.Sprintf(f, e.Ratio)
		if lx+d.textWidth(t, 10.5, wBold) > x1+6 {
			d.drawTextRight(sx(e.Ratio)-8, cy+3.5, t, 10.5, wBold, c)
		} else {
			d.drawText(lx, cy+3.5, t, 10.5, wBold, c)
		}
		d.drawText(x1+20, cy+3.5, e.Low.Short+" to "+e.High.Short, 9.5, wReg, cSoft)
	}
	return bot
}

// noise shows the model chart and, under it, the languages of each program.
func (d *doc) noise() {
	y := d.head(d.EffectsTitle(), d.EffectsDeck())
	y = d.spread(y, min(17.5*float64(len(d.Measures)), 190)) + 28
	y = d.chartTitle(y, "Spread between languages, by program", "The same ratio with the top of its noise band in brackets. Bold: clearly outside the band.")
	n := float64(len(d.Programs))
	w := (UW - 128) / n
	for k, p := range d.Programs {
		x := ML + 128 + w*float64(k)
		d.drawText(x, y, p.Name, 9, wBold, cSoft)
	}
	y += 5
	for _, m := range d.Measures {
		d.line(ML, y, PW-ML, y, .6, cRule, 1)
		y += 11.5
		d.drawText(ML, y, m.Name, 9.5, wReg, cInk)
		for k, p := range d.Programs {
			x := ML + 128 + w*float64(k)
			for _, q := range d.ByLanguage[p.ID] {
				if q.Word != m.Word {
					continue
				}
				f, c := wReg, cSoft
				if q.Clear() {
					f, c = wBold, cInk
				}
				d.drawText(x, y, fmt.Sprintf("%.2f×", q.Ratio), 9.5, f, c)
				d.drawText(x+32, y, fmt.Sprintf("(%.2f×)", q.Band), 9, wReg, cDim)
				d.drawText(x+72, y, q.Low.Short+" to "+q.High.Short, 9, wReg, cSoft)
			}
		}
		y += 4
	}
	d.foot(y - 4)
}

// ---- ratings, cost and tokens, when models are compared ----

func (d *doc) ratingsAndCost() {
	y := d.head(d.RatingsTitle(), d.RatingsDeck())
	y = d.ratingStrips(y, 34) + 32
	d.foot(d.value(y, 236))
}

func (d *doc) tokens() {
	y := d.head(d.TokensTitle(), "Lead and helpers together. Cost prices the tokens at published API rates. It is not what a subscription costs.")
	for k, p := range d.Programs {
		what := "Dollars per run, log scale."
		if k == 0 {
			what += " White tick: average."
		}
		y = d.logStrips(y, p, d.Groups(), func(g Group) []Run { return d.Of(g, Where{Program: p.ID}) }, 26, what, study.Cost, usd)
	}
	y = d.chartTitle(y, "Where the tokens went", "Averages per run over all programs.")
	cols := []struct {
		h    string
		x    float64
		show func([]Run) string
	}{
		{"Input, M", 150, avg(input, one)},
		{"Cached", 206, func(g []Run) string { return fmt.Sprintf("%.0f%%", study.CachedShare(g)) }},
		{"Output, k", 268, avg(output, comma)},
		{"By helpers", 332, func(g []Run) string { return fmt.Sprintf("%.0f%%", study.HelperShare(g)) }},
		{"Helpers", 384, avg(func(r Run) float64 { return float64(r.Helpers) }, one)},
		{"Cost per finished run", PW - ML, func(g []Run) string {
			var c []Run // only programs with a hidden check can be finished
			for _, r := range g {
				if r.Outcome != "" {
					c = append(c, r)
				}
			}
			if v, ok := study.PerFinished(c); ok {
				return usd(v)
			}
			return "none finished"
		}},
	}
	if !slices.ContainsFunc(d.Programs, func(p study.Program) bool { return p.Check != nil }) {
		cols = cols[:len(cols)-1]
	}
	for _, c := range cols {
		d.drawTextRight(c.x, y, c.h, 9, wReg, cDim)
	}
	y += 5
	for _, g := range d.Groups() {
		d.line(ML, y, PW-ML, y, .6, cRule, 1)
		y += 15
		d.drawText(ML, y, g.Short, 10.5, wReg, cInk)
		for _, c := range cols {
			d.drawTextRight(c.x, y, c.show(d.Of(g, Where{})), 10.5, wReg, cInk)
		}
		y += 5
	}
	d.foot(y - 5)
}

// combinations shows each model in each language, the view for picking a
// winner. Every grid is one measure of one program.
func (d *doc) combinations() {
	n := len(d.Pick(Where{Program: d.Programs[0].ID, Model: d.Models[0].ID, Language: d.Programs[0].Languages[0]}))
	y := d.head("Every model in every language", fmt.Sprintf("Averages of %d runs per cell, so small gaps are noise. Bold: best in the grid.", n))
	type grid struct {
		title string
		show  func([]Run) string
		score func([]Run) float64 // higher is better
	}
	least := func(f func(Run) float64) func([]Run) float64 {
		return func(g []Run) float64 {
			if v := study.Vals(g, f); len(v) > 0 {
				return -study.Mean(v)
			}
			return math.Inf(-1)
		}
	}
	const gap = 21.0
	w := (UW - 2*gap) / 3
	for _, p := range d.Programs {
		grids := []grid{{"Rating", avg(study.Rating, one), func(g []Run) float64 { return study.Mean(study.Vals(g, study.Rating)) }}}
		if p.Check != nil {
			done := func(g []Run) int { return len(study.Pick(g, Where{Outcome: study.Finished})) }
			grids = append(grids, grid{p.Check.Name + " finished", func(g []Run) string { return fmt.Sprintf("%d of %d", done(g), len(g)) }, func(g []Run) float64 { return float64(done(g)) }})
		}
		grids = append(grids, grid{"Cost at API rates", avg(study.Cost, usd), least(study.Cost)}, grid{"App peak memory, MiB", avg(d.AppPeak(), mib), least(d.AppPeak())})
		if d.HasAppTime {
			grids = append(grids, grid{"App run time, s", avg(appSeconds, sec), least(appSeconds)})
		}
		grids = append(grids, grid{"Time to finish, min", avg(study.Wall, comma), least(study.Wall)})
		d.drawText(ML, y, p.Name, 13, wBold, cInk)
		y += 20
		for i, g := range grids {
			x, top := ML+(w+gap)*float64(i%3), y+116*float64(i/3)
			d.drawText(x, top, g.title, 9.5, wBold, cSoft)
			at := func(j int) float64 { return x + w - 36*float64(len(p.Languages)-1-j) }
			best := math.Inf(-1)
			for j, l := range p.Languages {
				d.drawTextRight(at(j), top+15, map[string]string{"typescript": "TS", "javascript": "JS"}[l]+map[bool]string{true: study.Lang(l)}[l != "typescript" && l != "javascript"], 8.5, wReg, cDim)
				for _, m := range d.Models {
					best = max(best, g.score(d.Pick(Where{Program: p.ID, Model: m.ID, Language: l})))
				}
			}
			for r, m := range d.Models {
				ly := top + 20 + 17*float64(r)
				d.line(x, ly, x+w, ly, .6, cRule, 1)
				d.drawText(x, ly+12, m.Short, 9, wReg, cSoft)
				for j, l := range p.Languages {
					c := d.Pick(Where{Program: p.ID, Model: m.ID, Language: l})
					f, k := wReg, cSoft
					if g.score(c) == best {
						f, k = wBold, cInk
					}
					d.drawTextRight(at(j), ly+12, g.show(c), 9, f, k)
				}
			}
		}
		y += 116*float64((len(grids)+2)/3) + 14
	}
	d.foot(y - 50)
}

// apps compares the finished programs by language.
func (d *doc) apps() {
	y := d.head(d.AppTitle(), "Peak memory and run time of the delivered program in one short run, without sustained load.")
	for k, p := range d.Programs {
		groups := study.Config{Languages: p.Languages}.Groups()
		of := func(g Group) []Run { return d.Pick(Where{Program: p.ID, Language: g.ID}) }
		what := "MiB, log scale. " + p.AppRun
		if k == 0 {
			what += " White tick: average."
		}
		name := p.Name
		p.Name = name + ": peak memory"
		if d.HasMemory {
			p.Name += " without file cache"
		}
		y = d.logStrips(y, p, groups, of, 21, what, d.AppPeak(), mib) - 5
		if d.HasAppTime {
			p.Name = name + ": run time"
			y = d.logStrips(y, p, groups, of, 21, "Seconds for the same run, log scale.", appSeconds, sec) - 5
		}
	}
	d.foot(y - 27 + 8) // the lowest marks need some air above the footer
}

// memoryAxis is the smallest round limit that holds every run.
func (d *doc) memoryAxis() float64 {
	most := slices.Max(study.Vals(d.Runs, study.Container))
	for _, g := range []float64{1, 2, 4, 6, 8, 12, 16} {
		if most <= g*1024 && g*1024 <= d.MemoryCapMiB {
			return g * 1024
		}
	}
	return d.MemoryCapMiB
}

// ---- 3: container maxima ----

func (d *doc) perGroup(p string) string {
	lo, hi := math.MaxInt, 0
	for _, g := range d.Groups() {
		n := len(d.Of(g, Where{Program: p}))
		lo, hi = min(lo, n), max(hi, n)
	}
	if lo == hi {
		return fmt.Sprint(lo)
	}
	return fmt.Sprintf("%d to %d", lo, hi)
}

// containerStrips plots every run's peak memory, one row per group. With HasMemory
// the run's average is beside it.
func (d *doc) containerStrips(y, rh, limit float64) float64 {
	scope := ""
	if len(d.Programs) == 2 {
		scope = "both programs, "
	}
	what, title := "Every run's memory.peak in GiB", "Max container memory"
	type panel struct {
		x0, x1 float64
		name   string
		get    func(Run) float64
	}
	panels := []panel{{108, 486, "", study.Container}}
	if d.HasMemory {
		what, title = "Every run in GiB", "Container memory"
		panels = []panel{{92, 282, "Average, without file cache", study.ContainerOwnAvg}, {306, 496, "Highest, with file cache", study.Container}}
	}
	y = d.chartTitle(y, title, fmt.Sprintf("%s, %s%s runs per %s. White tick: average.", what, scope, d.perGroup(""), d.Kind()))
	groups := d.Groups()
	n := float64(len(groups))
	top := y + 8
	if d.HasMemory {
		top += 15
	}
	for i, g := range groups {
		d.drawText(ML, top+rh*(float64(i)+.5)+3.5, g.Short, 11, wReg, cInk)
	}
	for _, p := range panels {
		sx := func(v float64) float64 { return p.x0 + (p.x1-p.x0)*v/limit }
		if p.name != "" {
			d.drawTextCenter((p.x0+p.x1)/2, y+4, p.name, 10, wReg, cSoft)
		}
		for i := range 5 {
			v := limit * float64(i) / 4
			d.line(sx(v), top, sx(v), top+rh*n, .6, cRule, 1)
			s := strconv.FormatFloat(v/1024, 'g', 3, 64)
			if i == 4 && limit == d.MemoryCapMiB && !d.ByModel() {
				s += " (cap)"
			}
			d.drawTextCenter(sx(v), top-5, s, 9, wReg, cDim)
		}
		for i, g := range groups {
			d.strip(top+rh*(float64(i)+.5), study.Vals(d.Of(g, Where{}), p.get), sx, g.ID)
		}
	}
	return top + rh*n
}

func (d *doc) container() {
	y := d.head(d.ContainerTitle(), "One container per run for the whole development session, sampled every second.")
	limit, caps := d.MemoryCapMiB, fmt.Sprintf("The cap was %g cores.", d.CPUCap)
	if d.ByModel() {
		limit = d.memoryAxis()
	}
	y = d.containerStrips(y, 31, limit) + 27
	groups := d.Groups()

	y = d.chartTitle(y, "Max CPU by time window", fmt.Sprintf("Cores used in a run's busiest 1 s, 10 s and 60 s, then over the whole run. Averages of %s runs per %s. %s", d.perGroup(d.Programs[0].ID), d.Kind(), caps))
	wins := []struct {
		n string
		f func(Run) float64
	}{{"1 s", func(r Run) float64 { return min(d.CPUCap, r.Peak1) }}, {"10 s", func(r Run) float64 { return min(d.CPUCap, r.Peak10) }},
		{"60 s", func(r Run) float64 { return min(d.CPUCap, r.Peak60) }}, {"whole run", func(r Run) float64 { return r.Avg }}}
	const ph = 90.0
	pw := (UW - 40*float64(len(d.Programs)-1)) / float64(len(d.Programs))
	step := math.Ceil(d.CPUCap / 4)
	for k, p := range d.Programs {
		ox := ML + float64(k)*(pw+40) + 14
		w := pw - 14
		d.drawText(ox, y+2, p.Name, 10.5, wReg, cSoft)
		oy := y + 14
		sy := func(v float64) float64 { return oy + ph*(1-v/d.CPUCap) }
		for g := 0.0; g <= d.CPUCap; g += step {
			d.line(ox, sy(g), ox+w, sy(g), .6, cRule, 1)
			d.drawTextRight(ox-6, sy(g)+3, fmt.Sprintf("%g", g), 9, wReg, cDim)
		}
		px := func(i int) float64 { return ox + 12 + (w-36)*float64(i)/3 }
		for i, q := range wins {
			d.drawTextCenter(px(i), oy+ph+14, q.n, 9, wReg, cDim)
		}
		for _, q := range groups {
			g := d.Of(q, Where{Program: p.ID})
			var pts [][2]float64
			for i, q := range wins {
				pts = append(pts, [2]float64{px(i), sy(study.Mean(study.Vals(g, q.f)))})
			}
			d.path(pts, 1.8, d.look(q.ID).col)
			for _, c := range pts {
				d.mark(q.ID, c[0], c[1], 3)
			}
		}
	}
	y += 14 + ph + 34
	d.legend(ML+14, y, 10)
	y += 24
	cx := []float64{240, 310, 372, 434, 504}
	d.drawText(ML, y, "Highest run", 9, wReg, cDim)
	for i, h := range []string{"Max mem, MiB", "CPU, 1 s", "10 s", "60 s", "Run average"} {
		d.drawTextRight(cx[i], y, h, 9, wReg, cDim)
	}
	y += 5
	for _, q := range groups {
		d.line(ML, y, PW-ML, y, .6, cRule, 1)
		y += 14
		g := d.Of(q, Where{})
		d.drawText(ML, y, q.Short, 10.5, wReg, cInk)
		d.drawTextRight(cx[0], y, comma(slices.Max(study.Vals(g, study.Container))), 10.5, wReg, cInk)
		for i, q := range wins {
			d.drawTextRight(cx[i+1], y, one(slices.Max(study.Vals(g, q.f))), 10.5, wReg, cInk)
		}
		y += 4.5
	}
	d.foot(d.para(y+15, d.ContainerNote()))
}

// ---- 4: finished app memory ----

// logTicks picks up to six round ticks around the data.
func logTicks(lo, hi float64) []float64 {
	base := math.Pow(10, math.Floor(math.Log10(lo)))
	start := base
	for _, m := range []float64{2, 5} {
		if base*m <= lo {
			start = base * m
		}
	}
	for f := 2.0; ; f *= 2 {
		t := []float64{start}
		for t[len(t)-1] < hi {
			t = append(t, t[len(t)-1]*f)
		}
		if len(t) <= 6 {
			return t
		}
	}
}

// logStrips plots every run of one program on a log scale, one row per group,
// with the average and median beside it. It returns the next y.
func (d *doc) logStrips(y float64, p study.Program, groups []Group, of func(Group) []Run, rh float64, what string, f func(Run) float64, show func(float64) string) float64 {
	x0, x1 := 108.0, 412.0
	n := float64(len(groups))
	y = d.chartTitle(y, p.Name, what)
	all := study.Vals(d.Pick(Where{Program: p.ID}), f)
	if len(all) == 0 {
		d.drawText(ML, y+12, "No entry got far enough to be measured.", 10, wReg, cDim)
		return y + 44
	}
	ticks := logTicks(slices.Min(all), slices.Max(all))
	lo, hi := ticks[0]/1.1, ticks[len(ticks)-1]*1.1
	sx := func(v float64) float64 { return x0 + (x1-x0)*math.Log(v/lo)/math.Log(hi/lo) }
	top := y + 10
	for _, g := range ticks {
		d.line(sx(g), top, sx(g), top+rh*n, .6, cRule, 1)
		d.drawTextCenter(sx(g), top-5, tick(g), 9, wReg, cDim)
	}
	mean := 468.0 // right edge of the Average column
	for _, g := range groups {
		if v := study.Vals(of(g), f); len(v) == 0 {
			continue
		} else if w := d.textWidth(show(study.Median(v)), 11, wReg); w > 30 {
			mean = min(mean, PW-ML-w-14)
		}
	}
	d.drawTextRight(mean, top-5, "Average", 9, wReg, cDim)
	d.drawTextRight(PW-ML, top-5, "Median", 9, wReg, cDim)
	for i, g := range groups {
		cy := top + rh*(float64(i)+.5)
		v := study.Vals(of(g), f)
		d.drawText(ML, cy+3.5, g.Short, 11, wReg, cInk)
		if len(v) == 0 {
			d.drawTextRight(mean, cy+3.5, "–", 11, wBold, cInk)
			d.drawTextRight(PW-ML, cy+3.5, "–", 11, wReg, cSoft)
			continue
		}
		d.strip(cy, v, sx, g.ID)
		if a, b := slices.Min(v), slices.Max(v); len(v) > 5 && b/a < 1.1 {
			t := fmt.Sprintf("all %d between %s and %s", len(v), one(a), one(b))
			if w := d.textWidth(t, 9, wReg); sx(a)-8-w > x0 {
				d.drawTextRight(sx(a)-8, cy+3.5, t, 9, wReg, cDim)
			} else {
				d.drawText(sx(b)+8, cy+3.5, t, 9, wReg, cDim)
			}
		}
		d.drawTextRight(mean, cy+3.5, show(study.Mean(v)), 11, wBold, cInk)
		d.drawTextRight(PW-ML, cy+3.5, show(study.Median(v)), 11, wReg, cSoft)
	}
	return top + rh*n + 32
}

// tick labels an axis value exactly, so 2.56 never reads as 3.
func tick(v float64) string {
	if v >= 100 {
		return comma(v)
	}
	return strconv.FormatFloat(v, 'g', 3, 64)
}

func (d *doc) appMemory() {
	y := d.head(d.AppTitle(), "Max RSS of the delivered program in one short run, without sustained load.")
	for k, p := range d.Programs {
		what := "MiB, log scale. " + p.AppRun
		if k == 0 {
			what += " White tick: average."
		}
		if d.Disjoint(p.ID) {
			what += " The ranges do not overlap."
		}
		y = d.logStrips(y, p, d.Groups(), func(g Group) []Run { return d.Of(g, Where{Program: p.ID}) }, 28, what, study.App, mib)
	}
	var checked []study.Program
	for _, p := range d.Programs {
		if p.Check != nil {
			checked = append(checked, p)
		}
	}
	if len(checked) == 0 {
		d.foot(y - 32)
		return
	}
	name, cx := "Average, all runs against runs that passed the hidden check", []float64{180, 240, 300, 384, 444, 504}
	if len(checked) == 1 {
		name = fmt.Sprintf("%s average, all runs against runs that %s", checked[0].Name, checked[0].Check.Phrase)
		cx = []float64{250, 380, 504}
	}
	heads, what := []string{"All runs", "Finished", "Runs that finished"}, "MiB, all measured on the same run described above."
	if len(checked) == 2 {
		heads[2] = "Count"
	}
	if d.HasAppTime { // the chart above already gives the average of all runs
		name, heads[0], heads[1] = "Runs that passed the hidden check", "MiB", "Seconds"
		what = "Average app memory and run time of those runs, and how many there were."
	}
	y = d.chartTitle(y, name, what)
	if len(checked) == 2 {
		for i, p := range checked {
			d.drawTextRight(cx[3*i+2], y, p.Name, 9, wBold, cSoft)
		}
		y += 12
	}
	for i := range checked {
		for j, h := range heads {
			d.drawTextRight(cx[3*i+j], y, h, 9, wReg, cDim)
		}
	}
	y += 5
	for _, g := range d.Groups() {
		d.line(ML, y, PW-ML, y, .6, cRule, 1)
		y += 15
		d.drawText(ML, y, g.Short, 10.5, wReg, cInk)
		for i, p := range checked {
			f := d.Of(g, Where{Program: p.ID, Outcome: study.Finished})
			a, b := avg(study.App, mib)(d.Of(g, Where{Program: p.ID})), avg(study.App, mib)(f)
			if d.HasAppTime {
				a, b = b, avg(appSeconds, sec)(f)
			}
			d.drawTextRight(cx[3*i], y, a, 10.5, wReg, cInk)
			d.drawTextRight(cx[3*i+1], y, b, 10.5, wReg, cInk)
			d.drawTextRight(cx[3*i+2], y, fmt.Sprint(len(f)), 10.5, wReg, cInk)
		}
		y += 5
	}
	d.foot(d.para(y+17, d.AppNote()))
}

// ---- 5: ratings and preferences ----

func (d *doc) ratings() {
	y := d.head(d.RatingsTitle(), d.RatingsDeck())
	rh := min(28, 211.5/float64(len(d.Languages)+len(d.Models)))
	if len(d.Programs) == 1 {
		rh = 32
	}
	bot := d.ratingStrips(y, rh)
	if len(d.Programs) == 2 {
		bot = d.preference(bot + 26)
	}
	d.foot(bot)
}

// ratingStrips plots every rating by language, unless models are the main
// comparison, and by model. It returns the bottom edge.
func (d *doc) ratingStrips(y, rh float64) float64 {
	what := "Every run, 0–100. White tick: average."
	if len(d.Programs) == 2 {
		what = "Every run on both programs, 0–100. White tick: average."
	}
	y = d.chartTitle(y, "Ratings", what)
	all := study.Vals(d.Runs, study.Rating)
	lo, hi := math.Floor(slices.Min(all)/10)*10, math.Ceil(slices.Max(all)/10)*10
	x0, x1 := 142.0, 440.0
	sx := func(v float64) float64 { return x0 + (x1-x0)*(v-lo+5)/(hi-lo+5) }
	top := y + 12
	rows := float64(len(d.Languages) + len(d.Models))
	gap := 9.0
	if d.ByModel() {
		gap = 0
	}
	bot := top + rh*rows + gap
	step := 10.0
	if hi-lo > 70 {
		step = 20
	}
	for g := lo; g <= hi; g += step {
		d.line(sx(g), top, sx(g), bot, .6, cRule, 1)
		d.drawTextCenter(sx(g), top-5, comma(g), 9, wReg, cDim)
	}
	d.drawTextRight(PW-ML, top-5, "Average", 9, wReg, cDim)
	cy := top + rh/2
	row := func(name string, g []Run, lang string) {
		v := study.Vals(g, study.Rating)
		d.drawText(ML, cy+3.5, name, 11, wReg, cInk)
		d.strip(cy, v, sx, lang)
		d.drawTextRight(PW-ML, cy+3.5, one(study.Mean(v)), 11, wBold, cInk)
		cy += rh
	}
	for _, l := range d.Languages {
		row(study.Lang(l), d.Pick(Where{Language: l}), l)
	}
	cy += gap
	for _, m := range d.Models {
		if d.ByModel() {
			row(m.Short, d.Pick(Where{Model: m.ID}), m.ID)
		} else {
			row(m.Name, d.Pick(Where{Model: m.ID}), "")
		}
	}
	return bot
}

// value plots each run's rating against its cost, one panel per program, and
// returns the last baseline.
func (d *doc) value(y, ph float64) float64 {
	y = d.chartTitle(y, "Rating against cost", "One mark per run. Up and to the left is better: a higher rating for fewer dollars at API rates (log scale).")
	n := float64(len(d.Programs))
	pw := (UW - 36*(n-1)) / n
	all := study.Vals(d.Runs, study.Rating)
	lo, hi := math.Floor(slices.Min(all)/10)*10, math.Ceil(slices.Max(all)/10)*10
	step := 10.0
	if hi-lo > 50 {
		step = 20
	}
	cost := study.Vals(d.Runs, study.Cost)
	ticks := logTicks(slices.Min(cost), slices.Max(cost))
	a, b := ticks[0]/1.15, ticks[len(ticks)-1]*1.15
	top := y + 16
	for k, p := range d.Programs {
		ox := ML + float64(k)*(pw+36) + 22
		w := pw - 22
		sx := func(v float64) float64 { return ox + w*math.Log(v/a)/math.Log(b/a) }
		sy := func(v float64) float64 { return top + 6 + (ph-12)*(hi-v)/(hi-lo) }
		d.drawText(ox, y+4, p.Name, 10.5, wReg, cSoft)
		for g := lo; g <= hi; g += step {
			d.line(ox, sy(g), ox+w, sy(g), .6, cRule, 1)
			d.drawTextRight(ox-6, sy(g)+3, comma(g), 9, wReg, cDim)
		}
		for _, t := range ticks {
			d.line(sx(t), top, sx(t), top+ph, .6, cRule, 1)
			d.drawTextCenter(sx(t), top+ph+13, "$"+tick(t), 9, wReg, cDim)
		}
		for _, r := range d.Pick(Where{Program: p.ID}) {
			d.mark(r.Model, sx(r.Cost), sy(r.Rating), 4)
		}
	}
	d.legend(ML+22, top+ph+34, 10)
	return top + ph + 34
}

type rect struct{ x0, y0, x1, y1 float64 }

func (a rect) hits(b rect) bool { return a.x0 < b.x1 && b.x0 < a.x1 && a.y0 < b.y1 && b.y0 < a.y1 }

// preference plots each model's language gaps on one program against the
// other, and returns the last baseline.
func (d *doc) preference(y float64) float64 {
	pts, r := d.Preferences()
	y = d.chartTitle(y, study.PreferenceTitle(r),
		fmt.Sprintf("Rating points above or below the model's own average, one mark per model and language. A lasting preference would follow the diagonal. The correlation is %s.", strings.Replace(fmt.Sprintf("%.2f", r), "-", "−", 1)))
	x0, side, hh := 112.0, 392.0, 168.0
	d.legend(x0, y, 9.5)
	top := y + 10
	lx, hx, ly, hy := -5.0, 5.0, -5.0, 5.0
	for _, q := range pts {
		lx, hx, ly, hy = min(lx, q.X), max(hx, q.X), min(ly, q.Y), max(hy, q.Y)
	}
	step := 5.0
	if max(hx-lx, hy-ly) > 40 {
		step = 10
	}
	lx, hx = math.Floor(lx/step)*step-1, math.Ceil(hx/step)*step+6 // room for labels
	ly, hy = math.Floor(ly/step)*step, hy+2.9
	sx := func(v float64) float64 { return x0 + side*(v-lx)/(hx-lx) }
	sy := func(v float64) float64 { return top + hh*(hy-v)/(hy-ly) }
	axis := func(g float64) int {
		if g == 0 {
			return cAxis
		}
		return cRule
	}
	for g := math.Ceil(lx/step) * step; g <= hx; g += step {
		d.line(sx(g), top, sx(g), top+hh, .6, axis(g), 1)
		d.drawTextCenter(sx(g), top+hh+13, signed(g), 9, wReg, cDim)
	}
	for g := ly; g <= hy; g += step {
		d.line(x0, sy(g), x0+side, sy(g), .6, axis(g), 1)
		d.drawTextRight(x0-7, sy(g)+3, signed(g), 9, wReg, cDim)
	}
	a, b := max(lx, ly), min(hx, hy)
	d.dashedLine(sx(a), sy(a), sx(b), sy(b), 1.2, cDim, 1)
	var busy []rect
	for _, q := range pts {
		busy = append(busy, rect{sx(q.X) - 5, sy(q.Y) - 5, sx(q.X) + 5, sy(q.Y) + 5})
	}
	for i := range 40 { // the diagonal is an obstacle for labels too
		v := a + (b-a)*float64(i)/39
		busy = append(busy, rect{sx(v) - 2, sy(v) - 2, sx(v) + 2, sy(v) + 2})
	}
	put := func(t string, size float64, spots [][2]float64) bool {
		w := d.textWidth(t, size, wReg)
		for _, s := range spots {
			x := s[0]
			if x < 0 { // negative: right-aligned at -x
				x = -x - w
			}
			b := rect{x - 1, s[1] - 8, x + w + 1, s[1] + 2}
			if b.x0 < x0 || b.x1 > x0+side+1 || b.y0 < top-2 || b.y1 > top+hh-1 || slices.ContainsFunc(busy, b.hits) {
				continue
			}
			busy = append(busy, b)
			c := cSoft
			if size < 9.5 {
				c = cDim
			}
			d.drawText(x, s[1], t, size, wReg, c)
			return true
		}
		return false
	}
	put("same preference on both", 9, [][2]float64{{sx(a) + 16, top + hh - 5}, {-(sx(b) - 14), top + 10}, {sx(b) + 8, top + 10}})
	far := slices.Clone(pts)
	slices.SortStableFunc(far, func(p, q study.Lead) int { return int(1000 * (math.Hypot(q.X, q.Y) - math.Hypot(p.X, p.Y))) })
	for i, q := range far {
		if i < 6 && math.Hypot(q.X, q.Y) > 6 {
			x, y, t := sx(q.X), sy(q.Y), q.Model.Short+" "+study.Lang(q.Language)
			w := d.textWidth(t, 9.5, wReg)
			put(t, 9.5, [][2]float64{{x + 8, y + 3.5}, {x - w/2, y - 9}, {-(x - 8), y + 3.5}, {x - w/2, y + 15}, {x - 8, y - 9}})
		}
	}
	for _, q := range pts {
		d.mark(q.Language, sx(q.X), sy(q.Y), 4)
	}
	d.drawTextCenter(x0+side/2, top+hh+28, d.Programs[0].Name, 10, wReg, cSoft)
	my := top + hh/2
	for i, l := range d.wrapLines(d.Programs[1].Name, 56, 10, wReg) {
		d.drawText(ML, my+12*float64(i), l, 10, wReg, cSoft)
	}
	return top + hh + 28
}

// ---- 6: study details ----

func (d *doc) details() {
	d.nextPage("Study details")
	d.drawText(ML, 56, "Study details", 20, wBold, cInk)
	y := 80.0
	for i, s := range d.Details {
		if s.Break {
			d.foot(y - 18)
			d.nextPage("Study details, continued")
			d.drawText(ML, 56, "Study details, continued", 20, wBold, cInk)
			y = 80
		} else if i > 0 {
			y += 11
		}
		d.drawText(ML, y, s.Title, 12, wBold, cInk)
		y += 17
		for j, t := range s.Points {
			if s.Flow != nil && s.Flow.After == j {
				y = d.flow(y+1, *s.Flow)
			}
			y = d.note(y, t)
		}
		if s.Flow != nil && s.Flow.After >= len(s.Points) {
			y = d.flow(y+1, *s.Flow)
		}
	}
	d.foot(y - 18)
}

func (d *doc) box(x, y, w float64, b study.Box) {
	d.roundPath(x, y, w, 44, 4)
	d.rgb(0x1a1f26, 1)
	d.fillPath()
	if b.Code {
		d.face = "DejaVu Sans Mono"
		d.drawText(x+9, y+15, b.Title, 8.6, wReg, cInk)
		d.face = "Lato"
	} else {
		d.drawText(x+9, y+15, b.Title, 9.5, wBold, cInk)
	}
	d.drawWrapped(x+9, y+27, w-14, b.Text, 9, 11, wReg, cSoft)
}

func (d *doc) arrow(x1, y1, x2, y2 float64) {
	d.line(x1, y1, x2, y2, 1.2, cAxis, 1)
	a := math.Atan2(y2-y1, x2-x1)
	d.poly([][2]float64{{x2 + 1, y2}, {x2 - 6*math.Cos(a-.45), y2 - 6*math.Sin(a-.45)}, {x2 - 6*math.Cos(a+.45), y2 - 6*math.Sin(a+.45)}}, cAxis, 1)
}

// flow draws one start box and two rows of two boxes.
func (d *doc) flow(y float64, f study.Flow) float64 {
	if len(f.Rows) != 2 || len(f.Rows[0]) != 2 || len(f.Rows[1]) != 2 {
		d.over = append(d.over, fmt.Errorf("a flow needs two rows of two boxes"))
		return y
	}
	d.box(ML+13, y+25, 114, f.Start)
	for i, r := range f.Rows {
		ry := y + 50*float64(i)
		d.box(190, ry, 134, r[0])
		d.box(350, ry, 154, r[1])
		d.arrow(324, ry+22, 348, ry+22)
	}
	d.arrow(163, y+40, 188, y+24)
	d.arrow(163, y+54, 188, y+70)
	return y + 112
}

// ---- 7 and 8: every run ----

// rawByModel lists one program's runs with their tokens and cost.
func (d *doc) rawByModel(p study.Program) {
	x := d.Pick(Where{Program: p.ID})
	title := fmt.Sprintf("Raw data: %s, %d runs", p.Noun(), len(x))
	d.nextPage(title)
	d.drawText(ML, 48, title, 15.5, wBold, cInk)
	cols := []struct {
		h1, h2 string
		x      float64
		show   func(Run) string
		peak   func(Run) float64
	}{
		{"", "Rating", 166, func(r Run) string { return one(r.Rating) }, study.Rating},
		{"Hidden", "check", 210, func(r Run) string { return r.Outcome }, nil},
		{"Time", "min", 235, func(r Run) string { return comma(r.Wall) }, study.Wall},
		{"CPU", "s", 268, func(r Run) string { return comma(r.CPU) }, func(r Run) float64 { return r.CPU }},
		{"Max", "MiB", 305, func(r Run) string { return comma(r.Container) }, study.Container},
		{"Max", "cores", 333, func(r Run) string { return one(r.Peak1) }, nil},
		{"App", "MiB", 364, func(r Run) string { return mib(r.App) }, study.App},
		{"App", "s", 393, func(r Run) string { return sec(r.AppSeconds) }, appSeconds},
		{"Lines", "added", 427, func(r Run) string { return comma(r.Lines) }, func(r Run) float64 { return r.Lines }},
		{"Tokens", "in, M", 462, func(r Run) string { return one(input(r)) }, input},
		{"API", "cost", PW - ML, func(r Run) string { return usd(r.Cost) }, study.Cost},
	}
	if !d.HasAppTime {
		cols = slices.Delete(cols, 7, 8)
	}
	y := 72.0
	d.drawText(ML, y+10, "Model, run", 8.5, wReg, cDim)
	d.drawText(90, y+10, "Language", 8.5, wReg, cDim)
	for _, c := range cols {
		d.drawTextRight(c.x, y, c.h1, 8, wReg, cDim)
		d.drawTextRight(c.x, y+10, c.h2, 8, wReg, cDim)
	}
	y += 14
	lines := d.wrapLines("Bold: column maximum. "+d.rawNote(p), UW, 8.5, wReg)
	rh := min(15, (bottom-y-13-11*float64(len(lines)-1)-6*float64(len(d.Models)))/float64(len(x)))
	if rh < 9.4 {
		d.over = append(d.over, fmt.Errorf("%d runs do not fit on one raw page (about 55 is the limit)", len(x)))
	}
	y += 2
	for _, m := range d.Models {
		d.line(ML, y, PW-ML, y, .6, cRule, 1)
		y += rh - 1
		for _, r := range inOrder(study.Pick(x, Where{Model: m.ID}), p) {
			d.mark(m.ID, ML+3, y-3, 2.6)
			d.drawText(ML+10, y, m.Short+" "+r.Repeat, 9, wReg, cInk)
			d.drawText(90, y, study.Lang(r.Language), 9, wReg, cSoft)
			for _, c := range cols {
				s, w, k := c.show(r), wReg, cSoft
				if c.peak != nil && highest(x, c.peak, r) {
					w, k = wBold, cInk
				}
				d.drawTextRight(c.x, y, s, 9, w, tint(s, k))
			}
			y += rh
		}
		y -= rh - 6
	}
	d.line(ML, y, PW-ML, y, .6, cRule, 1)
	y += 13
	for i, l := range lines {
		d.drawText(ML, y+11*float64(i), l, 8.5, wReg, cDim)
	}
	d.foot(y + 11*float64(len(lines)-1))
}

// rawMemory lists the memory of every run, one program beside the other.
func (d *doc) rawMemory() {
	title := fmt.Sprintf("Raw data: memory of all %d runs", len(d.Runs))
	d.nextPage(title)
	d.drawText(ML, 48, title, 15.5, wBold, cInk)
	gib := func(v float64) string {
		return dash(v, func(v float64) string { return strconv.FormatFloat(v/1024, 'f', 1, 64) })
	}
	small := func(v float64) string { return dash(v, mib) }
	cols := []struct {
		h    string
		x    float64
		show func(float64) string
		get  func(Run) float64
	}{
		{"avg", 71, gib, study.ContainerAvg}, {"own", 89, gib, study.ContainerOwnAvg}, {"max", 107, gib, study.Container}, {"own", 125, gib, study.ContainerOwn},
		{"avg", 149, small, study.AppAvg}, {"own", 174, small, study.AppOwnAvg}, {"max", 199, small, study.App}, {"own", 224, small, study.AppOwn},
	}
	note := d.wrapLines("Container: GiB, the whole sandbox while its lead worked, one sample a second. App: MiB, the finished program in one short run. "+
		"avg: average. max: highest. own: the same without file cache that can go at once. For containers that comes from readings about every 5 minutes, so short peaks between them are missing. "+
		"Bold: highest of the column. –: not measured.", UW, 8.5, wReg)
	const w = UW/2 + 6
	most := 0
	for _, p := range d.Programs {
		most = max(most, len(d.Pick(Where{Program: p.ID})))
	}
	rh := min(15, (bottom-94-13-11*float64(len(note)-1)-6*float64(len(d.Models)))/float64(most))
	if rh < 9.4 {
		d.over = append(d.over, fmt.Errorf("the memory of %d runs does not fit on one page", most))
	}
	low := 0.0
	for k, p := range d.Programs {
		ox, y := ML+w*float64(k), 72.0
		x := d.Pick(Where{Program: p.ID})
		d.drawText(ox, y-6, p.Name, 9.5, wBold, cInk)
		y += 6
		d.drawTextRight(ox+125, y, "Container, GiB", 8, wReg, cDim)
		d.drawTextRight(ox+224, y, "App, MiB", 8, wReg, cDim)
		for _, c := range cols {
			d.drawTextRight(ox+c.x, y+10, c.h, 8, wReg, cDim)
		}
		y += 16
		for _, m := range d.Models {
			d.line(ox, y, ox+224, y, .6, cRule, 1)
			y += rh - 1
			for _, r := range inOrder(study.Pick(x, Where{Model: m.ID}), p) {
				d.drawText(ox, y, m.Short+" "+r.Repeat, 8.5, wReg, cInk)
				d.drawText(ox+37, y, study.ShortLang(r.Language), 8.5, wReg, cSoft)
				for _, c := range cols {
					f, k := wReg, cSoft
					if highest(x, c.get, r) {
						f, k = wBold, cInk
					}
					d.drawTextRight(ox+c.x, y, c.show(c.get(r)), 8.5, f, k)
				}
				y += rh
			}
			y -= rh - 6
		}
		d.line(ox, y, ox+224, y, .6, cRule, 1)
		low = max(low, y)
	}
	low += 13
	for i, l := range note {
		d.drawText(ML, low+11*float64(i), l, 8.5, wReg, cDim)
	}
	d.foot(low + 11*float64(len(note)-1))
}

func dash(v float64, show func(float64) string) string {
	if math.IsNaN(v) {
		return "–"
	}
	return show(v)
}

// inOrder sorts one model's runs of a program by language and number.
func inOrder(g []Run, p study.Program) []Run {
	slices.SortFunc(g, func(a, b Run) int {
		if c := slices.Index(p.Languages, a.Language) - slices.Index(p.Languages, b.Language); c != 0 {
			return c
		}
		return strings.Compare(a.Repeat, b.Repeat)
	})
	return g
}

// tint colours an outcome word and leaves everything else alone.
func tint(s string, k int) int {
	switch s {
	case study.Finished:
		return cInk
	case study.Open:
		return cDim
	case study.Failed:
		return 0xf08a8a
	}
	return k
}

func (d *doc) raw(p study.Program) {
	x := d.Pick(Where{Program: p.ID})
	title := fmt.Sprintf("Raw data: %s, %d runs", p.Noun(), len(x))
	d.nextPage(title)
	d.drawText(ML, 48, title, 15.5, wBold, cInk)
	type col struct {
		h1, h2 string
		w      float64
		show   func(Run) string
		peak   func(Run) float64 // bold the column maximum
	}
	cols := []col{{"", "Rating", 0, func(r Run) string { return one(r.Rating) }, study.Rating}}
	if p.Check != nil {
		h := strings.SplitN(p.Check.Name, " ", 2)
		if len(h) < 2 {
			h = []string{"", h[0]}
		}
		cols = append(cols, col{h[0], h[1], 43, func(r Run) string { return r.Outcome }, nil})
	}
	cols = append(cols,
		col{"Time", "min", 27, func(r Run) string { return comma(r.Wall) }, study.Wall},
		col{"CPU", "s", 34, func(r Run) string { return comma(r.CPU) }, func(r Run) float64 { return r.CPU }},
		col{"Max mem", "MiB", 42, func(r Run) string { return comma(r.Container) }, study.Container},
		col{"Max CPU", "cores", 40, func(r Run) string { return one(r.Peak1) }, nil},
		col{"App mem", "MiB", 39, func(r Run) string { return mib(r.App) }, study.App})
	if d.HasAppTime {
		cols = append(cols, col{"App", "s", 27, func(r Run) string { return sec(r.AppSeconds) }, func(r Run) float64 { return r.AppSeconds }})
	}
	cols = append(cols, col{"Lines", "added", 36, func(r Run) string { return comma(r.Lines) }, func(r Run) float64 { return r.Lines }})
	effort, mark := 115.0, 161.0
	if d.HasAppTime { // one more column, so everything moves closer
		effort, mark = 112, 153
		for i := range cols {
			if w := map[string]float64{"Max mem": 37, "Max CPU": 34, "App mem": 36, "Lines": 34}[cols[i].h1]; w > 0 {
				cols[i].w = w
			}
		}
	}
	at := make([]float64, len(cols))
	at[len(cols)-1] = PW - ML
	for i := len(cols) - 1; i > 0; i-- {
		at[i-1] = at[i] - cols[i].w
	}
	y := 72.0
	d.drawText(ML, y+10, "Model", 8.5, wReg, cDim)
	d.drawText(effort, y+10, "Effort", 8.5, wReg, cDim)
	d.drawText(mark-3, y+10, "Language", 8.5, wReg, cDim)
	for i, c := range cols {
		d.drawTextRight(at[i], y, c.h1, 8, wReg, cDim)
		d.drawTextRight(at[i], y+10, c.h2, 8, wReg, cDim)
	}
	y += 16
	note := "Bold: column maximum. " + d.rawNote(p)
	lines := d.wrapLines(note, UW, 8.5, wReg)
	room := bottom - y - 13 - 11*float64(len(lines)-1) - 5*float64(len(d.Models))
	rh := min(12.6, room/float64(len(x)))
	if rh < 9.4 {
		d.over = append(d.over, fmt.Errorf("%d runs do not fit on one raw page (about 55 is the limit)", len(x)))
	}
	efforts := []string{"low", "medium", "high", "xhigh", "max"}
	for _, m := range d.Models {
		d.line(ML, y, PW-ML, y, .6, cRule, 1)
		y += rh
		g := study.Pick(x, Where{Model: m.ID})
		slices.SortStableFunc(g, func(a, b Run) int {
			if c := slices.Index(efforts, a.Effort) - slices.Index(efforts, b.Effort); c != 0 {
				return c
			}
			if c := strings.Compare(a.Repeat, b.Repeat); c != 0 {
				return c
			}
			return slices.Index(d.Languages, a.Language) - slices.Index(d.Languages, b.Language)
		})
		for i, r := range g {
			if i == 0 {
				d.drawText(ML, y, m.Name, 9, wBold, cInk)
			}
			if i == 0 || d.Set(g[i-1]) != d.Set(r) {
				e := map[string]string{"xhigh": "XHigh"}[r.Effort]
				if e == "" && r.Effort != "" {
					e = strings.ToUpper(r.Effort[:1]) + r.Effort[1:]
				}
				if r.Repeat != "" {
					e += " " + r.Repeat
				}
				d.drawText(effort, y, e, 9, wReg, cInk)
			}
			d.mark(r.Language, mark, y-3, 2.6)
			d.drawText(mark+8, y, study.Lang(r.Language), 9, wReg, cInk)
			for j, c := range cols {
				w, k := wReg, cSoft
				if c.peak != nil && highest(x, c.peak, r) {
					w, k = wBold, cInk
				}
				d.drawTextRight(at[j], y, c.show(r), 9, w, tint(c.show(r), k))
			}
			y += rh
		}
		y -= rh - 5
	}
	d.line(ML, y, PW-ML, y, .6, cRule, 1)
	d.foot(d.drawWrapped(ML, y+13, UW, note, 8.5, 11, wReg, cDim) - 11)
}

// highest is true for the run with the largest value of its column.
func highest(all []Run, f func(Run) float64, r Run) bool {
	v := study.Vals(all, f)
	return len(v) > 0 && f(r) == slices.Max(v)
}

func (d *doc) rawNote(p study.Program) string {
	t := p.RawNote
	if x := d.Pick(Where{Program: p.ID}); len(study.Vals(x, study.App)) < len(x) || d.HasAppTime && len(study.Vals(x, appSeconds)) < len(x) {
		t = strings.TrimSpace(t + " –: not measured, because the entry did not get that far. Averages leave it out.")
	}
	if d.ByModel() {
		return strings.TrimSpace(t + " Max MiB: container memory.peak. Max cores: highest 1 s sample. App MiB: max RSS of the finished program in one short run. Runs with the same language and number shared a machine.")
	}
	if p.ID == d.Programs[0].ID {
		t += fmt.Sprintf(" Max mem: container memory.peak, %g GiB cap. Max CPU: highest 1 s sample, %g-core cap, jitter reads slightly over. App mem: max RSS of the finished program in one short run.", d.MemoryCapMiB/1024, d.CPUCap)
	}
	return strings.TrimSpace(t)
}
