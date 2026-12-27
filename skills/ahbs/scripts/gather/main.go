// Command gather turns hackathon evidence into runs.csv.
//
//	gather peaks ROOT            print container_peaks.csv from every resources.jsonl under ROOT
//	gather collect -dir D ...    join panel tables and container_peaks.csv into D/runs.csv
//
// Both only read their inputs. peaks needs nothing but this binary, so it can
// be copied to the worker host.
package main

import (
	"bufio"
	"cmp"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"ahbs/study"
)

func main() {
	if len(os.Args) < 2 {
		must(errors.New("usage: gather peaks ROOT | gather collect -dir DIR -entries F -scores F -cells F"))
	}
	switch os.Args[1] {
	case "peaks":
		if len(os.Args) != 3 {
			must(errors.New("usage: gather peaks ROOT"))
		}
		must(peaks(os.Args[2], os.Stdout))
	case "collect":
		must(collect(os.Args[2:]))
	default:
		must(fmt.Errorf("unknown command %q", os.Args[1]))
	}
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// sample is one cgroup reading in resources.jsonl.
type sample struct {
	At       time.Time
	Peak     uint64 `json:"PeakBytes"`
	CPU      uint64 `json:"CPUUsec"`
	Memory   uint64 `json:"MemoryBytes"`
	OOMKills uint64
	Waiting  bool // the lead did not work
}

type summary struct {
	Samples                         int
	PeakMiB, CPU, P1, P10, P60, Avg float64
	Span                            float64
	MeanMiB                         float64 // while the lead worked
	OOM                             uint64
}

func summarize(r io.Reader) (summary, error) {
	var s []sample
	in := bufio.NewReader(r)
	for {
		line, err := in.ReadBytes('\n')
		if err == io.EOF {
			break // an unterminated last line is a partial write
		}
		if err != nil {
			return summary{}, err
		}
		var p sample
		if json.Unmarshal(line, &p) == nil && !p.At.IsZero() {
			s = append(s, p)
		}
	}
	if len(s) < 2 {
		return summary{}, errors.New("fewer than two samples")
	}
	out := summary{Samples: len(s), CPU: float64(s[0].CPU) / 1e6}
	held, working, worked := 0.0, 0, 0.0
	for i, p := range s {
		out.PeakMiB = max(out.PeakMiB, float64(p.Peak)/(1<<20))
		if !p.Waiting {
			held += float64(p.Memory) / (1 << 20)
			working++
		}
		if i == 0 {
			out.OOM = p.OOMKills
			continue
		}
		if before := s[i-1].OOMKills; p.CPU < s[i-1].CPU { // both counters began again
			out.OOM += p.OOMKills
		} else if p.OOMKills > before {
			out.OOM += p.OOMKills - before
		}
		gap := p.At.Sub(s[i-1].At).Seconds()
		if gap <= 0 {
			continue
		}
		if !p.Waiting {
			worked += gap
		}
		if p.CPU < s[i-1].CPU { // counter reset: keep the work, infer no rate
			out.CPU += float64(p.CPU) / 1e6
			continue
		}
		used := float64(p.CPU-s[i-1].CPU) / 1e6
		out.CPU += used
		if gap >= .5 {
			out.P1 = max(out.P1, used/gap)
		}
	}
	window := func(w float64) float64 {
		best, j := 0.0, 0
		for i := range s {
			for s[i].At.Sub(s[j].At).Seconds() > w+.5 {
				j++
			}
			if g := s[i].At.Sub(s[j].At).Seconds(); g >= w-1 && s[i].CPU >= s[j].CPU {
				best = max(best, float64(s[i].CPU-s[j].CPU)/1e6/g)
			}
		}
		return best
	}
	out.P10, out.P60 = window(10), window(60)
	out.Span = s[len(s)-1].At.Sub(s[0].At).Seconds()
	out.Avg = out.CPU / max(1, worked) // the trace does not count what others use while the lead waits
	out.MeanMiB = held / float64(max(1, working))
	return out, nil
}

func peaks(root string, w io.Writer) error {
	out := csv.NewWriter(w)
	out.Write([]string{"slot", "path", "samples", "peak_MiB", "cpu_s", "peak1s", "peak10s", "peak60s", "avg", "span_s", "oom", "mean_MiB"})
	n := 0
	err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.Name() != "resources.jsonl" {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		s, err := summarize(f)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		dir := filepath.Dir(path)
		rel, _ := filepath.Rel(root, dir)
		f2 := func(v float64) string { return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64) }
		out.Write([]string{filepath.Base(dir), rel, strconv.Itoa(s.Samples), f2(s.PeakMiB), f2(s.CPU), f2(s.P1), f2(s.P10), f2(s.P60),
			strconv.FormatFloat(s.Avg, 'f', 3, 64), strconv.FormatFloat(s.Span, 'f', 1, 64), strconv.FormatUint(s.OOM, 10), f2(s.MeanMiB)})
		n++
		return nil
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("no resources.jsonl under %s", root)
	}
	out.Flush()
	return out.Error()
}

// counts and usage mirror the JSON that `clock usage` prints.
type counts struct{ Fresh, CacheRead, CacheWrite, CacheWriteLong, Output int64 }

func (c counts) input() int64 { return c.Fresh + c.CacheRead + c.CacheWrite + c.CacheWriteLong }

type usage struct {
	Helpers int
	Unread  []string
	Total   struct {
		counts
		Helper   counts
		USD      float64
		Unpriced []string
	}
}

// readUsage refuses a partial record, because its totals would read low.
func readUsage(path string) (usage, error) {
	var u usage
	b, err := os.ReadFile(path)
	if err != nil {
		return u, err
	}
	if err := json.Unmarshal(b, &u); err != nil {
		return u, fmt.Errorf("%s: %w", path, err)
	}
	if len(u.Unread) > 0 || len(u.Total.Unpriced) > 0 {
		return u, fmt.Errorf("%s is incomplete: unread %v, no rate for %v", path, u.Unread, u.Total.Unpriced)
	}
	return u, nil
}

var outcomes = map[string]string{study.Finished: study.Finished, study.Open: study.Open, study.Failed: study.Failed, "": ""}

// collect joins the per-run table, the judge medians, the withheld outcomes
// and the container peaks. Every run must match exactly one trace.
func collect(args []string) error {
	fs := flag.NewFlagSet("collect", flag.ExitOnError)
	dir := fs.String("dir", "", "study folder holding study.json and container_peaks.csv")
	entries := fs.String("entries", "", "per-run table (entries.csv)")
	scores := fs.String("scores", "", "judge medians (entry_scores.csv)")
	cells := fs.String("cells", "", "withheld outcomes (cells.csv)")
	tokens := fs.String("usage", "", "folder of <slot>.json files from `clock usage`")
	traces := fs.String("traces", "", "folder with <slot>/resources.jsonl, for each run's course in the web page")
	fs.Parse(args)
	if *dir == "" || *entries == "" || *scores == "" || *cells == "" {
		return errors.New("collect needs -dir, -entries, -scores and -cells")
	}
	c, err := study.ReadConfig(filepath.Join(*dir, "study.json"))
	if err != nil {
		return err
	}
	program := map[string]study.Program{}
	for _, p := range c.Programs {
		program[cmp.Or(p.Source, p.ID)] = p
	}
	rating := map[string]string{}
	rows, err := study.ReadCSV(*scores)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r["panel"] == "all_judges" && r["variant"] == "primary" && r["scale"] == "raw" {
			rating[r["cell_id"]] = r["median"]
		}
	}
	outcome := map[string]string{}
	if rows, err = study.ReadCSV(*cells); err != nil {
		return err
	}
	for _, r := range rows {
		outcome[r["cell_id"]] = r["withheld_outcome"]
	}
	if rows, err = study.ReadCSV(filepath.Join(*dir, "container_peaks.csv")); err != nil {
		return err
	}
	trace := map[string][]map[string]string{}
	for _, r := range rows {
		trace[r["slot"]] = append(trace[r["slot"]], r)
	}
	if rows, err = study.ReadCSV(*entries); err != nil {
		return err
	}
	head := []string{"program", "model", "effort", "language", "rating", "outcome", "wall_min", "cpu_s", "container_mib", "peak_1s", "peak_10s", "peak_60s",
		"cores_avg", "app_mib", "lines", "test_pct", "input_tokens", "oom_kills", "helpers"}
	_, timed := rows[0]["app_s"]
	if timed {
		head = append(head, "app_s")
	}
	_, repeats := rows[0]["repeat"]
	if repeats {
		head = append(head, "repeat")
	}
	_, machines := rows[0]["machine"]
	if machines {
		head = append(head, "machine")
	}
	_, memory := rows[0]["own_MiB"]
	if memory {
		head = append(head, "container_avg_mib", "container_own_mib", "container_own_avg_mib", "app_avg_mib", "app_own_mib", "app_own_avg_mib")
	}
	if *tokens != "" {
		head = append(head, "cached_tokens", "output_tokens", "helper_tokens", "cost_usd")
	}
	table := [][]string{head}
	courses := map[string]study.Course{}
	var bad []error
	num := func(s string) float64 {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return math.NaN()
		}
		return v
	}
	for _, e := range rows {
		p, ok := program[e["project"]]
		id := strings.Join([]string{e["project"], e["model"], e["effort"], e["language"]}, "/")
		if repeats {
			id += "/" + e["repeat"]
		}
		if !ok {
			bad = append(bad, fmt.Errorf("%s: no program in study.json has the source or id %q", id, e["project"]))
			continue
		}
		var hit []map[string]string
		for _, t := range trace[e["slot"]] {
			if math.Abs(num(t["peak_MiB"])-num(e["peak_MiB"])) < .02 && math.Abs(num(t["cpu_s"])-num(e["cpu_s"])) < .05 {
				hit = append(hit, t)
			}
		}
		o, known := outcomes[outcome[id]]
		switch {
		case len(hit) != 1:
			bad = append(bad, fmt.Errorf("%s: %d container traces match, want 1", id, len(hit)))
			continue
		case rating[id] == "":
			bad = append(bad, fmt.Errorf("%s: no rating", id))
			continue
		case !known:
			bad = append(bad, fmt.Errorf("%s: unknown outcome %q", id, outcome[id]))
			continue
		}
		if p.Check == nil {
			o = ""
		}
		t := hit[0]
		row := []string{p.ID, e["model"], e["effort"], e["language"], rating[id], o, strconv.FormatFloat(num(e["wall_s"])/60, 'f', 4, 64), e["cpu_s"], e["peak_MiB"],
			t["peak1s"], t["peak10s"], t["peak60s"], t["avg"], e["rss"], e["CodeAdded"], e["test_share"], e["observed_input"], e["oom_kills"], e["workers"]}
		if timed {
			row = append(row, e["app_s"])
		}
		if repeats {
			row = append(row, e["repeat"])
		}
		if machines {
			row = append(row, e["machine"])
		}
		if memory {
			row = append(row, t["mean_MiB"], e["own_MiB"], e["own_avg_MiB"], e["rss_avg"], e["rss_own"], e["rss_own_avg"])
		}
		if *tokens != "" {
			u, err := readUsage(filepath.Join(*tokens, e["slot"]+".json"))
			if err != nil {
				bad = append(bad, fmt.Errorf("%s: %w", id, err))
				continue
			}
			n := func(v int64) string { return strconv.FormatInt(v, 10) }
			t := u.Total
			row[slices.Index(head, "input_tokens")] = n(t.input())
			row[slices.Index(head, "helpers")] = strconv.Itoa(u.Helpers)
			row = append(row, n(t.CacheRead), n(t.Output), n(t.Helper.input()+t.Helper.Output), strconv.FormatFloat(t.USD, 'f', 4, 64))
		}
		table = append(table, row)
		if *traces != "" {
			c, err := course(filepath.Join(*traces, e["slot"], "resources.jsonl"))
			if err != nil {
				bad = append(bad, fmt.Errorf("%s: %w", id, err))
				continue
			}
			courses[study.Run{Program: p.ID, Model: e["model"], Effort: e["effort"], Language: e["language"], Repeat: e["repeat"]}.ID()] = c
		}
	}
	if err := errors.Join(bad...); err != nil {
		return err
	}
	if *traces != "" {
		b, err := json.Marshal(courses)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(*dir, "courses.json"), b, 0o644); err != nil {
			return err
		}
	}
	f, err := os.Create(filepath.Join(*dir, "runs.csv"))
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	w.WriteAll(table)
	if err := errors.Join(w.Error(), f.Close()); err != nil {
		return err
	}
	fmt.Printf("wrote %d runs to %s\n", len(table)-1, f.Name())
	return nil
}
