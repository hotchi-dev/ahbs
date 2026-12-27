package main

import (
	"errors"
	"fmt"
	"html"
	"maps"
	"math"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"ahbs/study"
)

// without has the column that is shown in brackets beside another.
var without = map[string]string{"container_avg_mib": "container_own_avg_mib", "container_mib": "container_own_mib", "app_avg_mib": "app_own_avg_mib", "app_mib": "app_own_mib"}

// leaks are strings a shared PDF must never carry.
var leaks = regexp.MustCompile(`(?i)/home/|/Users/|\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b|\bw\d\d-s\d\b|\bsk-[a-z0-9]|\bgh[opsur]_[a-z0-9]{20}|\bgithub_pat_|\bAKIA[0-9A-Z]{16}|\bxox[abp]-|-----BEGIN`)

// check reads the finished PDF back. It takes expected values straight from
// runs.csv text, not from the drawing code, so a mapping bug shows up.
func check(s *study.Study, dir, pdf string) error {
	raw, err := exec.Command("pdftotext", "-layout", pdf, "-").Output()
	if err != nil {
		return fmt.Errorf("pdftotext (poppler-utils) is needed for the check: %w", err)
	}
	pages := strings.Split(strings.TrimSuffix(string(raw), "\f"), "\f")
	var bad []error
	fail := func(f string, a ...any) { bad = append(bad, fmt.Errorf(f, a...)) }
	if len(pages) != s.Pages() || len(pages) > s.MaxPages() {
		return fmt.Errorf("want %d pages and at most %d, have %d", s.Pages(), s.MaxPages(), len(pages))
	}
	raw1 := len(pages) - len(s.Programs)
	if s.HasMemory {
		raw1-- // the last page has the memory of both
	}
	squash := func(t string) string { return strings.Join(strings.Fields(t), " ") }
	lines := make([][]string, len(pages))
	for i, p := range pages {
		for l := range strings.SplitSeq(p, "\n") {
			lines[i] = append(lines[i], squash(l))
		}
		if m := leaks.FindString(p); m != "" {
			fail("page %d leaks %q", i+1, m)
		}
		for _, f := range append(sources(s), s.Forbid...) {
			if regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(f) + `\b`).MatchString(p) {
				fail("page %d contains the forbidden string %q", i+1, f)
			}
		}
	}

	rows, err := study.ReadCSV(filepath.Join(dir, "runs.csv"))
	if err != nil {
		return err
	}
	num := func(t string) float64 { v, _ := strconv.ParseFloat(strings.TrimSpace(t), 64); return v }
	group := regexp.MustCompile(`(\d)(\d{3})$`)
	whole := func(v float64) string { return group.ReplaceAllString(fmt.Sprintf("%.0f", math.Floor(v+.5)), "$1,$2") }
	small := func(v float64) string {
		if v < 100 {
			return fmt.Sprintf("%.1f", v)
		}
		return whole(v)
	}
	given := func(t string, show func(float64) string) string { // what was not measured is a dash
		if t == "" {
			return "–"
		}
		return show(num(t))
	}
	checked := 0
	expect := func(page int, end string) {
		checked++
		for _, l := range lines[page] {
			if l == end || strings.HasSuffix(l, " "+end) {
				return
			}
		}
		fail("page %d has no row %q", page+1, end)
	}
	beside := func(page int, part string) { // two tables share the lines of that page
		checked++
		for _, l := range lines[page] {
			if strings.Contains(l+" ", " "+strings.TrimSpace(part)+" ") {
				return
			}
		}
		fail("page %d has no row with %q", page+1, part)
	}
	for i, p := range s.Programs {
		sum := map[string]map[string]float64{}
		n := map[string]map[string]float64{}
		for _, r := range rows {
			if r["program"] != p.ID {
				continue
			}
			l, name := r["language"], study.Lang(r["language"])
			if s.ByModel() {
				l = r["model"]
				for _, m := range s.Models {
					if m.ID == l {
						name = m.Short + " " + r["repeat"] + " " + name
					}
				}
			}
			cells := []string{name, fmt.Sprintf("%.1f", num(r["rating"]))}
			if r["outcome"] != "" {
				cells = append(cells, r["outcome"])
			}
			cells = append(cells, whole(num(r["wall_min"])), whole(num(r["cpu_s"])), whole(num(r["container_mib"])),
				fmt.Sprintf("%.1f", num(r["peak_1s"])), given(r["app_mib"], small))
			if s.HasAppTime {
				cells = append(cells, given(r["app_s"], sec))
			}
			cells = append(cells, whole(num(r["lines"])))
			if s.ByModel() {
				cells = append(cells, fmt.Sprintf("%.1f", num(r["input_tokens"])/1e6), fmt.Sprintf("$%.2f", num(r["cost_usd"])))
			}
			expect(raw1+i, strings.Join(cells, " "))
			keys := []string{"rating", "wall_min", "cpu_s", "container_mib", "peak_60s", "app_mib", "lines", "test_pct"}
			if s.HasMemory {
				keys = append(keys, "container_avg_mib", "container_own_mib", "container_own_avg_mib", "app_avg_mib", "app_own_mib", "app_own_avg_mib")
				gib := func(v float64) string { return fmt.Sprintf("%.1f", v/1024) }
				beside(len(pages)-1, strings.Join([]string{study.ShortLang(r["language"]),
					given(r["container_avg_mib"], gib), given(r["container_own_avg_mib"], gib), given(r["container_mib"], gib), given(r["container_own_mib"], gib),
					given(r["app_avg_mib"], small), given(r["app_own_avg_mib"], small), given(r["app_mib"], small), given(r["app_own_mib"], small)}, " "))
			}
			if s.HasCost {
				keys = append(keys, "input_tokens", "output_tokens", "cost_usd")
			}
			columns := []string{l}
			if s.ByModel() { // page 2 averages the same rows by language
				columns = append(columns, r["language"])
			}
			for _, c := range columns {
				if sum[c] == nil {
					sum[c], n[c] = map[string]float64{}, map[string]float64{}
				}
				for _, k := range keys {
					if sum[c][k] += num(r[k]); r[k] != "" {
						n[c][k]++
					}
				}
			}
		}
		show := map[string]func(float64) string{"wall_min": whole, "cpu_s": whole, "container_mib": whole, "lines": whole, "app_mib": small,
			"container_avg_mib": whole, "container_own_mib": whole, "container_own_avg_mib": whole, "app_avg_mib": small, "app_own_mib": small, "app_own_avg_mib": small,
			"test_pct":      func(v float64) string { return fmt.Sprintf("%.1f%%", v) },
			"input_tokens":  func(v float64) string { return fmt.Sprintf("%.1f", v/1e6) },
			"output_tokens": func(v float64) string { return whole(v / 1e3) },
			"cost_usd":      func(v float64) string { return fmt.Sprintf("$%.2f", v) }}
		groups := s.Groups()
		for k := range sum[groups[0].ID] {
			f := show[k]
			if f == nil {
				f = func(v float64) string { return fmt.Sprintf("%.1f", v) }
			}
			row := func(ids []string) string {
				var c []string
				for _, id := range ids {
					if n[id][k] == 0 {
						c = append(c, "–")
						continue
					}
					c = append(c, f(sum[id][k]/n[id][k]))
				}
				return strings.Join(c, " ")
			}
			var ids []string
			for _, g := range groups {
				ids = append(ids, g.ID)
			}
			pair, paired := without[k]
			if s.HasMemory && paired || slices.Contains(slices.Collect(maps.Values(without)), k) {
				if !s.HasMemory || !paired {
					continue // it is shown beside the other
				}
				row = func(ids []string) string {
					var c []string
					for _, id := range ids {
						for i, k := range []string{k, pair} {
							t := "–"
							if n[id][k] > 0 {
								t = f(sum[id][k] / n[id][k])
							}
							c = append(c, []string{t, "(" + t + ")"}[i])
						}
					}
					return strings.Join(c, " ")
				}
			}
			expect(0, row(ids))
			if s.ByModel() {
				expect(1, row(p.Languages))
			}
		}
	}

	boxes, err := exec.Command("pdftotext", "-bbox", pdf, "-").Output()
	if err != nil {
		return err
	}
	words := overlaps(string(boxes), fail)
	if err := errors.Join(bad...); err != nil {
		return fmt.Errorf("check failed:\n%w", err)
	}
	fmt.Printf("check passed: %d pages, %d table rows match runs.csv, %d words without overlap\n", len(pages), checked, words)
	return nil
}

func sources(s *study.Study) []string {
	var out []string
	for _, p := range s.Programs {
		if p.Source != "" && !strings.EqualFold(p.Source, p.Name) && !strings.EqualFold(p.Source, p.Short) {
			out = append(out, p.Source)
		}
	}
	return out
}

var wordBox = regexp.MustCompile(`xMin="([\d.-]+)" yMin="([\d.-]+)" xMax="([\d.-]+)" yMax="([\d.-]+)">(.*?)</word>`)

// overlaps reports words that touch each other or leave the page margins.
func overlaps(x string, fail func(string, ...any)) int {
	type w struct {
		rect
		t string
	}
	total := 0
	for i, page := range strings.Split(x, "<page ")[1:] {
		var seen []w
		for _, m := range wordBox.FindAllStringSubmatch(page, -1) {
			var v [4]float64
			for j := range v {
				v[j], _ = strconv.ParseFloat(m[j+1], 64)
			}
			q := w{rect{v[0], v[1], v[2], v[3]}, html.UnescapeString(m[5])}
			if q.x0 < ML-1 || q.x1 > PW-ML+1.5 || q.y1 > PH-8 {
				fail("page %d: %q leaves the margins", i+1, q.t)
			}
			h := (q.y1 - q.y0) * .22 // line height includes leading, letters do not
			q.rect = rect{q.x0 + .3, q.y0 + h, q.x1 - .3, q.y1 - h}
			for _, o := range seen {
				if o.hits(q.rect) {
					fail("page %d: %q overlaps %q", i+1, o.t, q.t)
				}
			}
			seen = append(seen, q)
			total++
		}
	}
	return total
}
