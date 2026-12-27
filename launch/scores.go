package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/hotchi-dev/ahbs/internal/whole"
	"github.com/hotchi-dev/ahbs/usage"
)

// scores turns what the judges saved into the two tables the PDF skill reads,
// one with every single score and one with every session. The last judging of an
// entry counts.
func (l *launcher) scores(context.Context) error {
	medians := [][]string{{"cell_id", "median", "panel", "variant", "scale"}}
	outcomes := [][]string{{"cell_id", "withheld_outcome", "works", "does_not", "not_tried"}}
	single := [][]string{{"cell_id", "judge", "score", "core", "reliable", "extras", "code", "guide"}}
	measured := [][]string{{"cell_id", "check", "name", "value"}}
	var without []string
	for _, s := range l.Slots {
		all, _ := filepath.Glob(filepath.Join(l.dir(s.ID), "judged-entry-*"))
		if len(all) == 0 {
			var r record
			if b, err := os.ReadFile(filepath.Join(l.dir(s.ID), "run.json")); err == nil && json.Unmarshal(b, &r) == nil && r.Status == "done" {
				without = append(without, s.ID)
			}
			continue
		}
		dir := slices.Max(all) // the name ends with the time
		cell := strings.Join([]string{s.Program.ID, s.Model.ID, s.Model.Effort, s.Language, strconv.Itoa(s.Repeat)}, "/")
		var given []int
		files, _ := filepath.Glob(filepath.Join(dir, "entry-*.json"))
		for _, f := range files {
			var o opinion
			b, err := os.ReadFile(f)
			if err = errors.Join(err, json.Unmarshal(b, &o)); err != nil {
				return fmt.Errorf("%s: %w", f, err)
			}
			if err := o.check("entry"); err != nil {
				return fmt.Errorf("%s: %w", f, err)
			}
			given = append(given, *o.Score)
			judge := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "entry-"), ".json")
			row := []string{cell, judge, strconv.Itoa(*o.Score)}
			for _, k := range single[0][3:] {
				row = append(row, strconv.Itoa(o.Scores[k]))
			}
			single = append(single, row)
		}
		if len(given) < len(l.Launch.Judges.Models) {
			without = append(without, s.ID)
		} else if len(given) > 0 {
			medians = append(medians, []string{cell, strconv.FormatFloat(median(given), 'f', -1, 64), "all_judges", "primary", "raw"})
		}
		found, err := readResults(filepath.Join(dir, "entry-checks.jsonl"))
		if err != nil {
			return err
		}
		for _, r := range found {
			for _, k := range slices.Sorted(maps.Keys(r.Measured)) {
				measured = append(measured, []string{cell, r.Check, k, strconv.FormatFloat(r.Measured[k], 'f', -1, 64)})
			}
		}
		if word, n := outcome(found); word != "" {
			outcomes = append(outcomes, []string{cell, word, strconv.Itoa(n[0]), strconv.Itoa(n[1]), strconv.Itoa(n[2])})
		}
	}
	entries, bad, err := l.entries()
	if err != nil {
		return err
	}
	for name, rows := range map[string][][]string{"scores.csv": medians, "cells.csv": outcomes, "ratings.csv": single, "entries.csv": entries, "measured.csv": measured} {
		f, err := os.Create(filepath.Join(l.results, name))
		if err != nil {
			return err
		}
		w := csv.NewWriter(f)
		w.WriteAll(rows)
		if err := errors.Join(w.Error(), f.Close()); err != nil {
			return err
		}
	}
	fmt.Printf("%d entries with scores, %d with checks, in %s\n", len(medians)-1, len(outcomes)-1, l.results)
	if len(without) > 0 {
		bad = append(bad, fmt.Errorf("no complete judging: %s", strings.Join(without, ", ")))
	}
	return errors.Join(bad...)
}

// entries has one row for each session that is done, and puts its tokens where
// the PDF skill looks for them. App memory and speed come from the checks of the
// finished entry. They are empty when it did not get that far. A session that
// lacks something is left out and named in bad.
func (l *launcher) entries() (rows [][]string, bad []error, err error) {
	rows = [][]string{{"project", "model", "effort", "language", "repeat", "machine", "slot", "wall_s", "cpu_s", "peak_MiB", "rss", "app_s", "CodeAdded", "test_share", "observed_input", "oom_kills", "workers", "own_MiB", "own_avg_MiB", "rss_avg", "rss_own", "rss_own_avg"}}
	if err := os.MkdirAll(filepath.Join(l.results, "usage"), 0o755); err != nil {
		return nil, nil, err
	}
	for _, s := range l.Slots {
		dir := l.dir(s.ID)
		var r record
		read := func(name string, v any) error {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err == nil {
				err = json.Unmarshal(b, v)
			}
			if err != nil {
				err = fmt.Errorf("%s: %s: %w", s.ID, name, err)
			}
			return err
		}
		if err := read("run.json", &r); errors.Is(err, os.ErrNotExist) || err == nil && r.Status != "done" {
			continue
		} else if err != nil {
			bad = append(bad, err)
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "models.jsonl")); err == nil { // every session is counted by the same rules
			if err := (&session{dir: dir}).recount(); err != nil {
				bad = append(bad, fmt.Errorf("%s: %w", s.ID, err))
				continue
			}
		}
		var st boxState
		var used usage.Report
		var tokens struct{ Total usage.Total }
		var code struct {
			Added int64
			Now   struct{ Lines, Tests int64 }
		}
		if err := errors.Join(read("state.json", &st), read("metered.json", &used), read("metered.json", &tokens), read("code.json", &code)); err != nil {
			bad = append(bad, err)
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, "metered.json"))
		if err == nil {
			err = whole.Write(filepath.Join(l.results, "usage", s.ID+".json"), b, 0o644)
		}
		if err != nil {
			return nil, nil, err // this folder
		}
		cpu, peak, killed, err := traced(filepath.Join(dir, "resources.jsonl"))
		if err != nil {
			bad = append(bad, fmt.Errorf("%s: %w", s.ID, err))
			continue
		}
		own, ownAvg := "", ""
		if v, err := held(filepath.Join(dir, "clock.tar.gz")); err != nil {
			bad = append(bad, fmt.Errorf("%s: %w", s.ID, err))
			continue
		} else if len(v) > 0 {
			sum := 0.0
			for _, x := range v {
				sum += x
			}
			own, ownAvg = strconv.FormatFloat(slices.Max(v), 'f', 2, 64), strconv.FormatFloat(sum/float64(len(v)), 'f', 2, 64)
		}
		app := map[string]string{}
		if all, _ := filepath.Glob(filepath.Join(dir, "judged-entry-*")); len(all) > 0 {
			found, err := readResults(filepath.Join(slices.Max(all), "entry-checks.jsonl"))
			if err != nil {
				return nil, nil, err
			}
			for _, x := range found {
				for k, v := range x.Measured {
					app[k] = strconv.FormatFloat(v, 'f', 3, 64)
				}
			}
		}
		share := 0.0
		if code.Added > 0 {
			share = 100 * min(1, float64(code.Now.Tests)/float64(code.Added))
		}
		f := func(v float64, digits int) string { return strconv.FormatFloat(v, 'f', digits, 64) }
		rows = append(rows, []string{r.Task, r.Model, r.Effort, r.Language, strconv.Itoa(r.Repeat), r.Node, s.ID, f(st.Used.Seconds(), 0), f(cpu, 2), f(peak, 2),
			app["app_mib"], app["app_s"], strconv.FormatInt(max(0, code.Added), 10), f(share, 1), strconv.FormatInt(tokens.Total.Input(), 10), strconv.FormatUint(killed, 10), strconv.Itoa(used.Helpers),
			own, ownAvg, app["app_avg_mib"], app["app_own_mib"], app["app_own_avg_mib"]})
	}
	return rows, bad, nil
}

// traced reads the CPU seconds, the largest memory in MiB and the killed
// processes from a session's trace. study.sh works them out again by itself, and
// refuses the tables if the two do not agree.
func traced(path string) (cpu, peak float64, killed uint64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	last, kills := 0.0, uint64(0)
	for in := bufio.NewScanner(f); in.Scan(); {
		var v struct{ CPUUsec, PeakBytes, OOMKills uint64 }
		if json.Unmarshal(in.Bytes(), &v) != nil {
			continue
		}
		now := float64(v.CPUUsec) / 1e6
		if cpu += now - last; now < last { // the counters began again
			cpu += last
			kills = 0
		}
		if v.OOMKills > kills {
			killed += v.OOMKills - kills
		}
		last, kills, peak = now, v.OOMKills, max(peak, float64(v.PeakBytes)/(1<<20))
	}
	return
}

// held reads what the sandbox held in MiB, without file cache that can go at once, each
// time the clock looked. That is every few minutes while the lead works. The trace has
// a sample every second, but only with the cache.
func held(path string) (mib []float64, err error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for t := tar.NewReader(z); ; {
		h, err := t.Next()
		if err == io.EOF {
			return mib, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if filepath.Base(h.Name) != "clock.jsonl" {
			continue
		}
		in := bufio.NewScanner(t)
		in.Buffer(nil, 1<<20)
		for in.Scan() {
			var v struct{ Container struct{ Memory uint64 } }
			if json.Unmarshal(in.Bytes(), &v) == nil && v.Container.Memory > 0 {
				mib = append(mib, float64(v.Container.Memory)/(1<<20))
			}
		}
		if err := in.Err(); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
}

func median(v []int) float64 {
	v = slices.Sorted(slices.Values(v))
	n := len(v)
	return float64(v[(n-1)/2]+v[n/2]) / 2
}

func readResults(path string) (out []result, err error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	in := bufio.NewScanner(f)
	for in.Scan() {
		var r result
		if err := json.Unmarshal(in.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, r)
	}
	return out, in.Err()
}

// outcome sums up the checks of an entry: finished when all work, failed when
// nothing beyond building and starting does, and open in between. A check that
// could not be tried leaves it open. Extra credit does not count here.
func outcome(found []result) (word string, n [3]int) {
	beyond := 0
	for _, r := range found {
		switch {
		case strings.HasPrefix(r.Check, "extra: "):
			continue
		case r.OK == nil:
			n[2]++
		case *r.OK:
			if n[0]++; !strings.HasPrefix(r.Check, "./") {
				beyond++
			}
		default:
			n[1]++
		}
	}
	switch {
	case n == [3]int{}:
		return "", n
	case n[1]+n[2] == 0:
		return "finished", n
	case beyond == 0 && n[1] > 0 && n[2] == 0:
		return "failed", n
	}
	return "open", n
}
