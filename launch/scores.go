package main

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// scores turns what the judges saved into the two tables the PDF skill reads,
// and one with every single score. The last judging of an entry counts.
func (l *launcher) scores(context.Context) error {
	medians := [][]string{{"cell_id", "median", "panel", "variant", "scale"}}
	outcomes := [][]string{{"cell_id", "withheld_outcome", "works", "does_not", "not_tried"}}
	single := [][]string{{"cell_id", "judge", "score", "core", "reliable", "extras", "code", "guide"}}
	var without []string
	for _, s := range l.Slots {
		all, _ := filepath.Glob(filepath.Join(l.dir(s.ID), "judged-*"))
		if len(all) == 0 {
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
			if o.Score == nil {
				continue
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
		}
		if len(given) > 0 {
			medians = append(medians, []string{cell, strconv.FormatFloat(median(given), 'f', -1, 64), "all_judges", "primary", "raw"})
		}
		found, err := readResults(filepath.Join(dir, "entry-checks.jsonl"))
		if err != nil {
			return err
		}
		if word, n := outcome(found); word != "" {
			outcomes = append(outcomes, []string{cell, word, strconv.Itoa(n[0]), strconv.Itoa(n[1]), strconv.Itoa(n[2])})
		}
	}
	for name, rows := range map[string][][]string{"scores.csv": medians, "cells.csv": outcomes, "ratings.csv": single} {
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
		return fmt.Errorf("a judge is missing for %s", strings.Join(without, ", "))
	}
	return nil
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
// could not be tried keeps an entry from being finished.
func outcome(found []result) (word string, n [3]int) {
	beyond := 0
	for _, r := range found {
		switch {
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
	case len(found) == 0:
		return "", n
	case n[1]+n[2] == 0:
		return "finished", n
	case beyond == 0:
		return "failed", n
	}
	return "open", n
}
