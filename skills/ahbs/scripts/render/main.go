// Command render draws the hackathon study PDF from study.json and runs.csv,
// then checks the finished file against the raw rows.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"ahbs/study"
)

func main() {
	dir := flag.String("dir", ".", "folder with study.json and runs.csv")
	out := flag.String("out", "", "PDF path (default <dir>/study.pdf)")
	only := flag.Bool("check", false, "check an existing PDF without drawing it")
	flag.Parse()
	if *out == "" {
		*out = filepath.Join(*dir, "study.pdf")
	}
	s, err := study.Load(*dir)
	must(err)
	if !*only {
		must(draw(s, *out))
		must(web(s, *dir, filepath.Join(*dir, "study.html")))
		facts(s)
	}
	must(check(s, *dir, *out))
	must(checkWeb(s, *dir, filepath.Join(*dir, "study.html")))
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// facts prints what the automatic wording was based on, so a title override
// can be compared with it.
func facts(s *study.Study) {
	fmt.Printf("%d runs, %d of %d matched sets complete\n", len(s.Runs), s.CompleteSets, s.AllSets)
	for _, m := range s.Measures {
		v := "inside"
		if m.Clear() {
			v = "CLEAR"
		} else if m.Edge() {
			v = "edge"
		}
		fmt.Printf("  %-22s %6.2fx  band %.2fx  %-6s  %s to %s\n", m.Name, m.Ratio, m.Band, v, m.Low.Short, m.High.Short)
	}
	l, m := s.Shares()
	fmt.Printf("  rating variance: language %.3f, model %.3f\n", l, m)
	for page, t := range s.Titles {
		fmt.Printf("  title override on %q: %s\n", page, t)
	}
}
