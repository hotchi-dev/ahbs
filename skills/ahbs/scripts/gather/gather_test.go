package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ahbs/study"
)

// The time in which the lead waits for the judges is no part of its average.
func TestMeanMemory(t *testing.T) {
	line := `{"At":"2026-01-01T00:00:%02dZ","CPUUsec":1000,"MemoryBytes":%d,"PeakBytes":%d,"Waiting":%t}` + "\n"
	var b strings.Builder
	for i, mib := range []int{100, 300, 900, 900, 200} {
		fmt.Fprintf(&b, line, i, mib<<20, 900<<20, mib == 900)
	}
	s, err := summarize(strings.NewReader(b.String()))
	if err != nil || s.MeanMiB != 200 || s.PeakMiB != 900 || s.Avg != .0005 {
		t.Errorf("%+v %v", s, err)
	}
}

func TestCourse(t *testing.T) {
	p := filepath.Join(t.TempDir(), "resources.jsonl")
	var b strings.Builder
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 4800 { // 80 minutes with one core at work, the last 20 of them waiting
		fmt.Fprintf(&b, `{"At":%q,"CPUUsec":%d,"MemoryBytes":%d,"Waiting":%t}`+"\n", at.Add(time.Duration(i)*time.Second).Format(time.RFC3339), i*1e6, (100+i%2*10)<<20, i >= 3600)
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := course(p)
	if err != nil || len(c.Memory) < buckets || len(c.Memory) > buckets+1 || c.Memory[9] != 105 || c.Top[9] != 110 || c.Cores[9] != 1 {
		t.Fatalf("%d points, %+v %v", len(c.Memory), c, err)
	}
	if len(c.Waits) != 1 || math.Abs(float64(c.Waits[0][0])*c.Step-60) > .5 || c.Waits[0][1] < buckets-1 {
		t.Errorf("%v of %v minutes", c.Waits, c.Step)
	}
}

// One run goes through every table, and each missing piece stops it.
func TestCollect(t *testing.T) {
	dir := t.TempDir()
	put := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	put("study.json", `{"compare":"model","memory_cap_mib":10240,"cpu_cap":6,"models":[{"id":"o","name":"Opus","short":"Opus"},{"id":"a","name":"Astra","short":"Astra"}],
 "programs":[{"id":"route","source":"task1","name":"Route","short":"route","languages":["go","rust"],"check":{"name":"Maps","phrase":"finished"},"app_run":"Run."}],"details":[{"title":"D","points":["x"]}]}`)
	put("container_peaks.csv", "slot,path,samples,peak_MiB,cpu_s,peak1s,peak10s,peak60s,avg,span_s,oom,mean_MiB\ns1,x,9,2000.5,900.25,5.5,3.1,2.2,0.5,60,0,1500.25\n")
	entries := put("entries.csv", "project,model,effort,language,repeat,machine,slot,peak_MiB,cpu_s,wall_s,rss,CodeAdded,test_share,observed_input,oom_kills,workers,app_s,own_MiB,own_avg_MiB,rss_avg,rss_own,rss_own_avg\ntask1,o,high,go,2,server-1,s1,2000.5,900.25,5400,14.5,8000,30,1,0,0,1.25,1200,900.5,12,13,11\n")
	scores := put("scores.csv", "panel,variant,scale,cell_id,median\nall_judges,primary,raw,task1/o/high/go/2,71.5\n")
	cells := put("cells.csv", "cell_id,withheld_outcome\ntask1/o/high/go/2,finished\n")
	good := `{"Helpers":3,"Total":{"Fresh":100,"CacheRead":900,"CacheWrite":20,"CacheWriteLong":30,"Output":50,"Helper":{"Fresh":10,"Output":5},"USD":1.5,"Unpriced":null}}`
	put("s1.json", good)
	args := []string{"-dir", dir, "-entries", entries, "-scores", scores, "-cells", cells, "-usage", dir}
	if err := collect(args); err != nil {
		t.Fatal(err)
	}
	rows, err := study.ReadCSV(filepath.Join(dir, "runs.csv"))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"program": "route", "repeat": "2", "machine": "server-1", "rating": "71.5", "outcome": "finished", "wall_min": "90.0000", "peak_1s": "5.5", "app_s": "1.25",
		"container_avg_mib": "1500.25", "container_own_mib": "1200", "container_own_avg_mib": "900.5", "app_avg_mib": "12", "app_own_mib": "13", "app_own_avg_mib": "11",
		"input_tokens": "1050", "cached_tokens": "900", "output_tokens": "50", "helper_tokens": "15", "helpers": "3", "cost_usd": "1.5000"} {
		if rows[0][k] != v {
			t.Errorf("%s = %q, want %q", k, rows[0][k], v)
		}
	}
	for what, body := range map[string]string{"unread sessions": strings.Replace(good, `"Helpers":3`, `"Unread":["a.jsonl: damaged"]`, 1), "an unpriced model": strings.Replace(good, "null", `["gpt-9"]`, 1)} {
		put("s1.json", body)
		if err := collect(args); err == nil || !strings.Contains(err.Error(), "incomplete") {
			t.Errorf("accepted a token record with %s: %v", what, err)
		}
	}
}
