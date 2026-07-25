package obs_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/muthuishere/agentic-nexus/internal/obs"
)

// parsed is a checked Prometheus text exposition page.
type parsed struct {
	// order is the family declaration order.
	order []string
	// typ maps family → declared type.
	typ map[string]string
	// helps counts "# HELP" lines per family (must be exactly 1).
	helps map[string]int
	// types counts "# TYPE" lines per family (must be exactly 1).
	types map[string]int
	// series maps family → series line → value.
	series map[string]map[string]string
	// familyOf maps a sample's metric name to its family.
	orphans []string
}

// parsePromText validates and indexes Prometheus text, failing the test on any
// structural violation (a sample before its family declaration, a repeated
// HELP/TYPE, a duplicate series).
func parsePromText(t *testing.T, text string) parsed {
	t.Helper()
	p := parsed{
		typ:    map[string]string{},
		helps:  map[string]int{},
		types:  map[string]int{},
		series: map[string]map[string]string{},
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		t.Fatalf("exposition text must end in a newline")
	}
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "# HELP "):
			name := field(line[len("# HELP "):], 1)
			p.helps[name]++
			if p.helps[name] > 1 {
				t.Errorf("family %q declared HELP %d times", name, p.helps[name])
			}
			if _, seen := p.series[name]; !seen {
				p.order = append(p.order, name)
				p.series[name] = map[string]string{}
			}
		case strings.HasPrefix(line, "# TYPE "):
			decl := line[len("# TYPE "):]
			name, typ := field(decl, 1), field(decl, 2)
			p.types[name]++
			if p.types[name] > 1 {
				t.Errorf("family %q declared TYPE %d times", name, p.types[name])
			}
			p.typ[name] = typ
			if _, seen := p.series[name]; !seen {
				p.order = append(p.order, name)
				p.series[name] = map[string]string{}
			}
		case strings.HasPrefix(line, "#"):
			// A comment is legal but this package emits none.
			t.Errorf("unexpected comment line %q", line)
		default:
			ident, value, ok := splitSample(line)
			if !ok {
				t.Fatalf("malformed sample line %q", line)
			}
			if _, err := strconv.ParseFloat(value, 64); err != nil {
				t.Errorf("sample %q has a non-numeric value %q", line, value)
			}
			fam := familyOf(ident, p.typ)
			if _, declared := p.series[fam]; !declared {
				p.orphans = append(p.orphans, line)
				t.Errorf("sample %q has no declared family (looked for %q)", line, fam)
				continue
			}
			if _, dup := p.series[fam][ident]; dup {
				t.Errorf("duplicate series %q in family %q", ident, fam)
			}
			p.series[fam][ident] = value
		}
	}
	return p
}

// field returns the nth space-separated field of a line (1-based).
func field(line string, n int) string {
	parts := strings.SplitN(line, " ", n+1)
	if len(parts) < n {
		return ""
	}
	return parts[n-1]
}

// splitSample splits "name{labels} value" into identity and value.
func splitSample(line string) (ident, value string, ok bool) {
	i := strings.LastIndex(line, " ")
	if i < 0 {
		return "", "", false
	}
	return line[:i], line[i+1:], true
}

// familyOf resolves a sample's metric name to its family, folding the
// histogram/summary suffixes onto the base family.
func familyOf(ident string, typ map[string]string) string {
	name := ident
	if i := strings.IndexByte(name, '{'); i >= 0 {
		name = name[:i]
	}
	if _, ok := typ[name]; ok {
		return name
	}
	for _, sfx := range []string{"_bucket", "_sum", "_count"} {
		if base := strings.TrimSuffix(name, sfx); base != name {
			if k, ok := typ[base]; ok && (k == "histogram" || k == "summary") {
				return base
			}
		}
	}
	return name
}

// toolnexusText is a realistic Client.Metrics() page (counter + histogram,
// exactly the families toolnexus renders).
func toolnexusText(model string, requests int) string {
	return "# HELP toolnexus_llm_requests_total Total LLM requests.\n" +
		"# TYPE toolnexus_llm_requests_total counter\n" +
		"toolnexus_llm_requests_total{model=\"" + model + "\",status=\"ok\"} " + strconv.Itoa(requests) + "\n" +
		"# HELP toolnexus_llm_tokens_total Total tokens, by type.\n" +
		"# TYPE toolnexus_llm_tokens_total counter\n" +
		"toolnexus_llm_tokens_total{type=\"completion\"} 2\n" +
		"toolnexus_llm_tokens_total{type=\"prompt\"} 3\n" +
		"# HELP toolnexus_llm_request_duration_seconds LLM request duration in seconds.\n" +
		"# TYPE toolnexus_llm_request_duration_seconds histogram\n" +
		"toolnexus_llm_request_duration_seconds_bucket{model=\"" + model + "\",le=\"0.05\"} 0\n" +
		"toolnexus_llm_request_duration_seconds_bucket{model=\"" + model + "\",le=\"+Inf\"} 1\n" +
		"toolnexus_llm_request_duration_seconds_sum{model=\"" + model + "\"} 0.12\n" +
		"toolnexus_llm_request_duration_seconds_count{model=\"" + model + "\"} 1\n" +
		"# HELP toolnexus_run_errors_total Total run errors.\n" +
		"# TYPE toolnexus_run_errors_total counter\n"
}

func TestMetricsRenderIsValidPromText(t *testing.T) {
	m := obs.NewMetrics()
	m.Observe(obs.Labels{Agent: "alpha", Tenant: "acme", TokenID: "tok-a", Node: "node-1"},
		obs.MetricSample{Event: "run", Model: "gpt-x", Turns: 2, ToolCalls: 1, TotalTokens: 500, Ms: 120})
	m.Observe(obs.Labels{Agent: "alpha", Tenant: "acme", TokenID: "tok-a", Node: "node-1"},
		obs.MetricSample{Event: "run", Model: "gpt-x", Turns: 1, TotalTokens: 100, Ms: 90, Error: "boom"})
	m.Observe(obs.Labels{Agent: "beta"},
		obs.MetricSample{Event: "llm", Model: "gpt-x", Status: "ok", PromptTokens: 3, CompletionTokens: 2, Ms: 30})
	m.Observe(obs.Labels{Agent: "beta"},
		obs.MetricSample{Event: "tool", Tool: "add", Source: "native", Ms: 5})

	p := parsePromText(t, m.Render())

	for _, want := range []string{
		"nexus_runs_total",
		"nexus_run_errors_total",
		"nexus_llm_requests_total",
		"nexus_llm_tokens_total",
		"nexus_tool_calls_total",
	} {
		if _, ok := p.series[want]; !ok {
			t.Errorf("missing family %q (families: %v)", want, p.order)
		}
	}
	if got := p.series["nexus_runs_total"][`nexus_runs_total{agent="alpha",tenant="acme",token_id="tok-a",node="node-1"}`]; got != "2" {
		t.Errorf("nexus_runs_total for alpha = %q, want 2 (series: %v)", got, p.series["nexus_runs_total"])
	}
	if got := p.series["nexus_run_errors_total"][`nexus_run_errors_total{agent="alpha",tenant="acme",token_id="tok-a",node="node-1"}`]; got != "1" {
		t.Errorf("nexus_run_errors_total = %q, want 1 (series: %v)", got, p.series["nexus_run_errors_total"])
	}
	if got := p.series["nexus_llm_tokens_total"][`nexus_llm_tokens_total{agent="alpha",model="gpt-x",type="total"}`]; got != "600" {
		t.Errorf("token total = %q, want 600 (series: %v)", got, p.series["nexus_llm_tokens_total"])
	}
}

func TestMetricsMergesDuplicateFamilies(t *testing.T) {
	tests := []struct {
		name    string
		sources []string
		// wantSeries maps a series identity to its merged value.
		wantSeries map[string]string
	}{
		{
			name:    "two runtime registries declaring the same families",
			sources: []string{toolnexusText("gpt-x", 1), toolnexusText("gpt-x", 4)},
			wantSeries: map[string]string{
				// Identical series identities are SUMMED (both registries are
				// cumulative counters over disjoint calls).
				`toolnexus_llm_requests_total{model="gpt-x",status="ok"}`:                "5",
				`toolnexus_llm_tokens_total{type="prompt"}`:                              "6",
				`toolnexus_llm_request_duration_seconds_bucket{model="gpt-x",le="+Inf"}`: "2",
				`toolnexus_llm_request_duration_seconds_count{model="gpt-x"}`:            "2",
				`toolnexus_llm_request_duration_seconds_sum{model="gpt-x"}`:              "0.24",
			},
		},
		{
			name:    "distinct label sets stay distinct under one declaration",
			sources: []string{toolnexusText("gpt-x", 1), toolnexusText("gpt-y", 7)},
			wantSeries: map[string]string{
				`toolnexus_llm_requests_total{model="gpt-x",status="ok"}`: "1",
				`toolnexus_llm_requests_total{model="gpt-y",status="ok"}`: "7",
			},
		},
		{
			name:    "an empty-but-valid registry contributes only declarations",
			sources: []string{toolnexusText("gpt-x", 1), "# HELP toolnexus_run_errors_total Total run errors.\n# TYPE toolnexus_run_errors_total counter\n"},
			wantSeries: map[string]string{
				`toolnexus_llm_requests_total{model="gpt-x",status="ok"}`: "1",
			},
		},
		{
			name:       "a source with no trailing newline still merges",
			sources:    []string{strings.TrimSuffix(toolnexusText("gpt-x", 1), "\n")},
			wantSeries: map[string]string{`toolnexus_llm_requests_total{model="gpt-x",status="ok"}`: "1"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := obs.NewMetrics()
			for _, src := range tc.sources {
				text := src
				m.AddSource(func() string { return text })
			}
			out := m.Render()
			p := parsePromText(t, out) // fails on any duplicate HELP/TYPE or series

			for ident, want := range tc.wantSeries {
				fam := familyOf(ident, p.typ)
				if got := p.series[fam][ident]; got != want {
					t.Errorf("%s = %q, want %q (family %q: %v)", ident, got, want, fam, p.series[fam])
				}
			}
			// The platform's own families always come first, exactly once.
			if len(p.order) == 0 || !strings.HasPrefix(p.order[0], "nexus_") {
				t.Errorf("platform families should lead: %v", p.order)
			}
			seen := map[string]bool{}
			for _, f := range p.order {
				if seen[f] {
					t.Errorf("family %q appears twice in declaration order", f)
				}
				seen[f] = true
			}
		})
	}
}

func TestMetricsHandler(t *testing.T) {
	m := obs.NewMetrics()
	m.AddSource(func() string { return toolnexusText("gpt-x", 1) })
	m.Observe(obs.Labels{Agent: "alpha"}, obs.MetricSample{Event: "run", Model: "gpt-x", TotalTokens: 10})

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
		t.Errorf("Content-Type = %q", ct)
	}
	parsePromText(t, rec.Body.String())
}

// TestMetricsEmptyIsValid — an untouched registry still renders a valid page
// (declarations only, no samples), matching the runtime's own contract.
func TestMetricsEmptyIsValid(t *testing.T) {
	p := parsePromText(t, obs.NewMetrics().Render())
	for fam, series := range p.series {
		if len(series) != 0 {
			t.Errorf("family %q has samples before any activity: %v", fam, series)
		}
	}
	if len(p.order) == 0 {
		t.Error("empty page declared no families")
	}
}

// TestMetricsSinkClosesOverIdentity proves the workaround for the upstream gap:
// runtime MetricEvents carry no agent identity, so the sink closes over it.
func TestMetricsSinkClosesOverIdentity(t *testing.T) {
	m := obs.NewMetrics()
	alpha := m.Sink(obs.Labels{Agent: "alpha", Tenant: "acme"})
	beta := m.Sink(obs.Labels{Agent: "beta", Tenant: "acme"})
	alpha(obs.MetricSample{Event: "run", Model: "gpt-x", TotalTokens: 10})
	beta(obs.MetricSample{Event: "run", Model: "gpt-x", TotalTokens: 20})

	p := parsePromText(t, m.Render())
	if got := len(p.series["nexus_runs_total"]); got != 2 {
		t.Errorf("want one series per agent, got %d: %v", got, p.series["nexus_runs_total"])
	}
}

func TestMetricsConcurrentObserve(t *testing.T) {
	m := obs.NewMetrics()
	m.AddSource(func() string { return toolnexusText("gpt-x", 1) })
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			m.Observe(obs.Labels{Agent: "a" + strconv.Itoa(i%4)},
				obs.MetricSample{Event: "run", Model: "gpt-x", TotalTokens: 1})
			_ = m.Render()
		}(i)
	}
	wg.Wait()
	p := parsePromText(t, m.Render())
	var total int
	for _, v := range p.series["nexus_runs_total"] {
		n, _ := strconv.Atoi(v)
		total += n
	}
	if total != 32 {
		t.Errorf("runs summed = %d, want 32", total)
	}
}

// TestMetricsLabelValuesEscaped — a label value with quotes/newlines/backslashes
// must not break the exposition format.
func TestMetricsLabelValuesEscaped(t *testing.T) {
	m := obs.NewMetrics()
	m.Observe(obs.Labels{Agent: "we\"ird\\agent\nx"}, obs.MetricSample{Event: "run", Model: "gpt-x"})
	out := m.Render()
	if strings.Contains(out, "\nx\"") {
		t.Errorf("newline not escaped in output:\n%s", out)
	}
	parsePromText(t, out)
}
