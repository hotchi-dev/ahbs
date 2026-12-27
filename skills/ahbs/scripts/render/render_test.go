package main

import (
	"encoding/csv"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"ahbs/study"
)

const example = "../../references/example"

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// copyOf puts a study in a fresh folder after changing its runs.csv.
func copyOf(t *testing.T, from string, change func([][]string)) string {
	t.Helper()
	dir := t.TempDir()
	b, err := os.ReadFile(filepath.Join(from, "study.json"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "study.json"), string(b))
	f, err := os.Open(filepath.Join(from, "runs.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	change(rows)
	var out strings.Builder
	if err := csv.NewWriter(&out).WriteAll(rows); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "runs.csv"), out.String())
	return dir
}

func set(rows [][]string, line int, column, value string) {
	for i, h := range rows[0] {
		if h == column {
			rows[line][i] = value
			return
		}
	}
	panic("no column " + column)
}

// byModel makes a study of 4 models, 3 languages and 3 runs on 2 programs with
// made-up numbers. Alpha always rates about 20 points above Delta.
func byModel(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "study.json"), `{"compare":"model","memory_cap_mib":10240,"cpu_cap":6,
 "models":[{"id":"a","name":"Model Alpha","short":"Alpha"},{"id":"o","name":"Model Beta","short":"Beta"},{"id":"s","name":"Model Gamma","short":"Gamma"},{"id":"n","name":"Model Delta","short":"Delta"}],
 "programs":[{"id":"backend","name":"Backend service","short":"backend","languages":["go","python","rust"],"check":{"name":"Hidden checks","phrase":"passed the hidden checks"},"app_run":"Start and exit."},
  {"id":"route","name":"Route simulator","short":"simulator","languages":["typescript","rust","python"],"check":{"name":"Hidden maps","phrase":"finished every map"},"app_run":"Plan one trip."}],
 "details":[{"title":"Design","points":["Made-up numbers."]}]}`)
	rng := rand.New(rand.NewPCG(3, 4))
	var b strings.Builder
	b.WriteString("program,model,effort,language,rating,outcome,wall_min,cpu_s,container_mib,peak_1s,peak_10s,peak_60s,cores_avg,app_mib,lines,test_pct,input_tokens,oom_kills,helpers,app_s,repeat,machine,cached_tokens,output_tokens,helper_tokens,cost_usd,container_avg_mib,container_own_mib,container_own_avg_mib,app_avg_mib,app_own_mib,app_own_avg_mib\n")
	for k := range 2 * 3 * 3 * 4 { // program, language, run, model
		p, i, run := []string{"backend", "route"}[k/36], k%4, k/4%3+1
		m := []string{"a", "o", "s", "n"}[i]
		l := [][]string{{"go", "python", "rust"}, {"typescript", "rust", "python"}}[k/36][k/12%3]
		f := .7 + .6*rng.Float64()
		fmt.Fprintf(&b, "%s,%s,high,%s,%.1f,%s,%.1f,%.1f,%.1f,5.5,3,2,0.5,%.1f,%.0f,%.1f,%.0f,0,2,%.2f,%d,m1,%.0f,%.0f,%.0f,%.2f,%.1f,%.1f,%.1f,%.1f,%.1f,%.1f\n", p, m, l,
			80-7*float64(i)+3*f, []string{"finished", "open", "failed"}[rng.IntN(3)], 150*f, 1500*f, 3000*f, 40*f, 9000*f, 25*f, 2e7*f, 2*f, run, 1.8e7*f, 2e5*f, 4e6*f, 12*f, 2600*f, 2100*f, 1400*f, 30*f, 35*f, 25*f)
	}
	write(t, filepath.Join(dir, "runs.csv"), b.String())
	return dir
}

// byLanguage makes a study of 4 languages with 5 models at 2 effort levels on
// 2 programs, with made-up numbers.
func byLanguage(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "study.json"), `{"languages":["go","rust","python","typescript"],"memory_cap_mib":4096,"cpu_cap":3,
 "models":[{"id":"a","name":"Model A","short":"A"},{"id":"b","name":"Model B","short":"B"},{"id":"c","name":"Model C","short":"C"},{"id":"d","name":"Model D","short":"D"},{"id":"e","name":"Model E","short":"E"}],
 "programs":[{"id":"x","name":"Route planner","short":"planner","check":{"name":"Hidden maps","phrase":"finished every map"},"app_run":"Plan one trip."},
  {"id":"y","name":"Workflow service","short":"workflow","app_run":"Start and exit."}],
 "details":[{"title":"Design","points":["Made-up numbers."]}]}`)
	rng := rand.New(rand.NewPCG(5, 6))
	var b strings.Builder
	b.WriteString("program,model,effort,language,rating,outcome,wall_min,cpu_s,container_mib,peak_1s,peak_10s,peak_60s,cores_avg,app_mib,lines,test_pct,input_tokens,oom_kills,helpers\n")
	for k := range 2 * 5 * 2 * 4 {
		p, m, e, l := k/40, k/8%5, k/4%2, k%4
		outcome := ""
		if p == 0 {
			outcome = []string{"finished", "open", "failed"}[rng.IntN(3)]
		}
		f := .7 + .6*rng.Float64()
		fmt.Fprintf(&b, "%s,%s,%s,%s,%.1f,%s,%.1f,%.1f,%.1f,2.9,1.5,0.9,0.2,%.1f,%.0f,%.1f,%.0f,0,%d\n", []string{"x", "y"}[p], []string{"a", "b", "c", "d", "e"}[m], []string{"medium", "high"}[e],
			[]string{"go", "rust", "python", "typescript"}[l], 60+4*float64(m)+8*f, outcome, 60*f, 900*f, 1500*f, []float64{20, 6, 60, 110}[l]*f, 6000*f, 25*f, 2e7*f, rng.IntN(4))
	}
	write(t, filepath.Join(dir, "runs.csv"), b.String())
	return dir
}

func load(t *testing.T, dir string) *study.Study {
	t.Helper()
	s, err := study.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Both layouts must draw, fit and agree with their own rows, and the check
// must notice when one number in runs.csv no longer matches the PDF.
func TestDrawThenCheckThenTamper(t *testing.T) {
	for name, dir := range map[string]string{"by language": byLanguage(t), "by model": byModel(t), "sample": copyOf(t, example, func([][]string) {})} {
		t.Run(name, func(t *testing.T) {
			pdf := filepath.Join(dir, "study.pdf")
			if err := draw(load(t, dir), pdf); err != nil {
				t.Fatal(err)
			}
			if err := check(load(t, dir), dir, pdf); err != nil {
				t.Fatal(err)
			}
			page := filepath.Join(dir, "study.html")
			if err := web(load(t, dir), dir, page); err != nil {
				t.Fatal(err)
			}
			if err := checkWeb(load(t, dir), dir, page); err != nil {
				t.Fatal(err)
			}
			tamper := map[string]string{"rating": "61.7", "container_mib": "3456", "lines": "4321"}
			if name == "by model" {
				tamper["container_avg_mib"], tamper["container_own_mib"], tamper["app_own_avg_mib"] = "1111", "1500", "19.9"
			}
			for column, value := range tamper {
				bad := copyOf(t, dir, func(r [][]string) { set(r, 5, column, value) })
				if err := check(load(t, bad), bad, pdf); err == nil || !strings.Contains(err.Error(), "has no row") {
					t.Errorf("a changed %s was not noticed: %v", column, err)
				}
				if err := checkWeb(load(t, bad), bad, page); err == nil || !strings.Contains(err.Error(), "study.html has "+column) {
					t.Errorf("a changed %s was not noticed in the page: %v", column, err)
				}
			}
		})
	}
}

// Models split over two machines are not a fair comparison. Languages may be
// split, and then that repeat leaves the language test only.
func TestMachinesAndSets(t *testing.T) {
	dir := byModel(t)
	bad := copyOf(t, dir, func(r [][]string) { set(r, 1, "machine", "m2") })
	if _, err := study.Load(bad); err == nil || !strings.Contains(err.Error(), "is split between") {
		t.Errorf("a set split over machines was accepted: %v", err)
	}
	split := copyOf(t, dir, func(r [][]string) {
		for i := range r[1:] {
			if r[i+1][0] == "route" && r[i+1][3] == "rust" && strings.Contains(strings.Join(r[i+1], ","), ",3,m1,") {
				set(r, i+1, "machine", "m2")
			}
		}
	})
	if deck := load(t, split).EffectsDeck(); !strings.Contains(deck, "18 matched sets of four") || !strings.Contains(deck, "12 (backend) and 8 (simulator)") {
		t.Error(deck)
	}
}

// The page is one file that loads nothing, and text in the data stays text.
func TestWebPage(t *testing.T) {
	dir := byModel(t)
	write(t, filepath.Join(dir, "courses.json"), `{"route/a/high/rust/1":{"step":1,"memory":[100,200],"top":[150,250],"cores":[1,2],"waits":[[1,1]]}}`)
	s := load(t, dir)
	page := filepath.Join(dir, "study.html")
	s.Details[0].Points = []string{`</script><script>alert(1)</script>`}
	if err := web(s, dir, page); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(page)
	if strings.Contains(string(b), "alert(1)</script>") || !strings.Contains(string(b), `"route/a/high/rust/1":{"step":1`) {
		t.Error("the data ends its own element, or a run's course is missing")
	}
	if err := checkWeb(s, dir, page); err != nil {
		t.Error(err)
	}
	s.Forbid = []string{"secret-host"}
	for what, point := range map[string]string{"a forbidden name": "on secret-host", "an address": "at 10.1.2.3"} {
		s.Details[0].Points = []string{point}
		if err := web(s, dir, page); err != nil {
			t.Fatal(err)
		}
		if err := checkWeb(s, dir, page); err == nil {
			t.Errorf("the page got through with %s", what)
		}
	}
	os.WriteFile(page, append(b, `<img src="https://example.com/x.png">`...), 0o644)
	if err := checkWeb(s, dir, page); err == nil || !strings.Contains(err.Error(), "loads something") {
		t.Errorf("a page that loads something was accepted: %v", err)
	}
}

// An average cannot be above the highest. A study without these columns stays as it was.
func TestMemoryIsOptionalAndPlausible(t *testing.T) {
	dir := byModel(t)
	bad := copyOf(t, dir, func(r [][]string) { set(r, 4, "container_own_avg_mib", "2990") })
	if _, err := study.Load(bad); err == nil || !strings.Contains(err.Error(), "above the highest") {
		t.Errorf("an average above the highest was accepted: %v", err)
	}
	gone := copyOf(t, dir, func(r [][]string) {
		set(r, 4, "app_avg_mib", "")
		set(r, 4, "app_own_mib", "")
		set(r, 4, "app_own_avg_mib", "")
		set(r, 4, "app_mib", "")
	})
	pdf := filepath.Join(gone, "study.pdf")
	if err := draw(load(t, gone), pdf); err != nil {
		t.Fatal(err)
	}
	if err := check(load(t, gone), gone, pdf); err != nil {
		t.Errorf("an app that was not measured: %v", err)
	}
	without := copyOf(t, dir, func(r [][]string) {
		for i := range r {
			r[i] = r[i][:len(r[i])-6]
		}
	})
	pdf = filepath.Join(without, "study.pdf")
	s := load(t, without)
	if err := draw(s, pdf); err != nil || s.HasMemory || s.Pages() != 12-1 {
		t.Errorf("%v, %d pages", err, s.Pages())
	}
	if err := check(s, without, pdf); err != nil {
		t.Error(err)
	}
}

func TestAxisLabelsAreExact(t *testing.T) {
	for _, r := range [][2]float64{{.02, .9}, {.5, 14}, {2, 120}, {11, 790}, {3, 40}, {150, 6100}} {
		for _, v := range logTicks(r[0], r[1]) {
			got, err := strconv.ParseFloat(strings.ReplaceAll(tick(v), ",", ""), 64)
			if err != nil || math.Abs(got/v-1) > .005 {
				t.Errorf("the tick at %g is labelled %q", v, tick(v))
			}
		}
	}
}

func TestForbiddenAndOverflow(t *testing.T) {
	dir := byModel(t)
	s := load(t, dir)
	pdf := filepath.Join(dir, "study.pdf")
	s.Details[0].Points = []string{"Ran on secret-host at 10.1.2.3."}
	s.Forbid = []string{"secret-host"}
	if err := draw(s, pdf); err != nil {
		t.Fatal(err)
	}
	if err := check(s, dir, pdf); err == nil || !strings.Contains(err.Error(), "10.1.2.3") || !strings.Contains(err.Error(), "forbidden") {
		t.Error("private strings got through:", err)
	}
	for _, secret := range []string{"ghp_" + strings.Repeat("a1", 12), "AKIA" + strings.Repeat("Q", 16), "sk-abc123", "/home/someone/x"} {
		if !leaks.MatchString("see " + secret) {
			t.Errorf("%q would get through", secret)
		}
	}
	for range 60 {
		s.Details[0].Points = append(s.Details[0].Points, "Another line that needs room on the page.")
	}
	if err := draw(s, pdf); err == nil || !strings.Contains(err.Error(), "does not fit") {
		t.Error("an overfull page was accepted:", err)
	}
}
