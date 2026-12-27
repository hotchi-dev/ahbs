package main

import (
	"bufio"
	"encoding/json"
	"math"
	"os"
	"time"

	"ahbs/study"
)

// buckets is how many points a run's course over time has in the web page.
const buckets = 240

// course reads a trace and returns memory and CPU over time.
func course(path string) (c study.Course, err error) {
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	var all []sample
	in := bufio.NewScanner(f)
	in.Buffer(nil, 1<<20)
	for in.Scan() {
		var p sample
		if json.Unmarshal(in.Bytes(), &p) == nil && !p.At.IsZero() {
			all = append(all, p)
		}
	}
	if err := in.Err(); err != nil || len(all) < 2 {
		return c, err
	}
	start := all[0].At
	span := all[len(all)-1].At.Sub(start)
	step := max(span/buckets, time.Second)
	n := int(span/step) + 1
	c = study.Course{Step: step.Seconds() / 60, Memory: make([]float64, n), Top: make([]float64, n), Cores: make([]float64, n)}
	count, seconds, waits := make([]float64, n), make([]float64, n), make([]float64, n)
	for i, p := range all {
		b := int(p.At.Sub(start) / step)
		mib := float64(p.Memory) / (1 << 20)
		c.Memory[b] += mib
		c.Top[b] = max(c.Top[b], mib)
		count[b]++
		if p.Waiting {
			waits[b]++
		}
		if i > 0 && p.CPU >= all[i-1].CPU {
			c.Cores[b] += float64(p.CPU-all[i-1].CPU) / 1e6
			seconds[b] += p.At.Sub(all[i-1].At).Seconds()
		}
	}
	for b := range n {
		c.Memory[b] = math.Round(c.Memory[b] / max(1, count[b]))
		c.Top[b] = math.Round(c.Top[b])
		if seconds[b] > 0 {
			c.Cores[b] = math.Round(100*c.Cores[b]/seconds[b]) / 100
		}
		if waits[b] > count[b]/2 { // stretches as pairs of first and last point
			if k := len(c.Waits); k > 0 && c.Waits[k-1][1] == b-1 {
				c.Waits[k-1][1] = b
			} else {
				c.Waits = append(c.Waits, [2]int{b, b})
			}
		}
	}
	return c, nil
}
