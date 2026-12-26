package usage

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// Rate is dollars per million tokens. A call whose prompt is longer than
// Above pays the Long rates for all of its tokens.
type Rate struct {
	Input          float64 `json:"input"`
	CacheRead      float64 `json:"cache_read"`
	CacheWrite     float64 `json:"cache_write"`
	CacheWriteLong float64 `json:"cache_write_1h"`
	Output         float64 `json:"output"`
	Above          int64   `json:"above,omitempty"`
	Long           *Rate   `json:"long,omitempty"`
}

// Rates is pinned per round, so every run is priced the same way.
type Rates struct {
	Source  string          `json:"source"`
	Fetched string          `json:"fetched"`
	Models  map[string]Rate `json:"models"`
}

//go:embed rates.json
var pinned []byte

// Pinned is the rate card built into this binary.
var Pinned = func() Rates {
	var r Rates
	if err := json.Unmarshal(pinned, &r); err != nil {
		panic(err) // the embedded file is checked by the tests
	}
	return r
}()

var variant = regexp.MustCompile(`-(extra-low|low|medium|high|xhigh|tiered|control|thinking|agent|orchestrator|trial)$`)
var dated = regexp.MustCompile(`-20\d{6}$`)

// canonical turns a harness's model name into the published id.
func canonical(m string) string {
	m = strings.ToLower(strings.TrimSpace(m))
	m = strings.NewReplacer(" (", "-", ")", "", " ", "-").Replace(m)
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	m = strings.TrimSuffix(m, "[1m]")
	if m == "gemini-pro-orchestrator-neon" {
		return "gemini-4-neon"
	}
	if strings.HasPrefix(m, "gemini-") {
		m = variant.ReplaceAllString(m, "")
	}
	return dated.ReplaceAllString(m, "")
}

func price(model string, t Tokens) (float64, bool) {
	r, ok := Pinned.Models[model]
	if !ok {
		return 0, false
	}
	if r.Long != nil && t.Input() > r.Above {
		r = *r.Long
	}
	return (float64(t.Fresh)*r.Input + float64(t.CacheRead)*r.CacheRead + float64(t.CacheWrite)*r.CacheWrite +
		float64(t.CacheWriteLong)*r.CacheWriteLong + float64(t.Output)*r.Output) / 1e6, true
}

func sortRows(r []Row) {
	slices.SortFunc(r, func(a, b Row) int {
		if a.Helper != b.Helper {
			if b.Helper {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Model, b.Model)
	})
}

// Total is the run's use, split into lead and helpers.
type Total struct {
	Tokens
	Helper   Tokens
	USD      float64
	Unpriced []string // models with no published rate; USD leaves them out
}

func (r Report) Total() Total {
	var t Total
	for _, x := range r.Rows {
		t.add(x.Tokens)
		if x.Helper {
			t.Helper.add(x.Tokens)
		}
		t.USD += x.USD
		if !x.Priced && !slices.Contains(t.Unpriced, x.Model) {
			t.Unpriced = append(t.Unpriced, x.Model)
		}
	}
	return t
}
