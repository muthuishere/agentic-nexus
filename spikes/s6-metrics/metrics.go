// Spike S6 — a platform /metrics endpoint (Prometheus text format, stdlib
// only) merging toolnexus's own metrics with platform counters.
//
// The two toolnexus seams (both discovered, both used):
//   - ClientOptions.OnMetric (client.go:66) delivers semantic MetricEvents
//     ("llm" / "tool" / "run"). The events carry model/tokens/turns but NO
//     agent identity — the platform must close over the agent name (and the
//     gateway node token) when wiring each client's sink. That closure is
//     what makes per-agent series possible.
//   - Client.Metrics() (client.go:376) renders toolnexus's built-in
//     cumulative registry as Prometheus text. The registry is PER CLIENT and
//     unlabeled by agent, so naively concatenating N clients' text would emit
//     duplicate metric families — the platform therefore appends exactly one
//     designated source (or would need to re-aggregate events itself).
package platformmetrics

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"

	tn "github.com/muthuishere/toolnexus/golang"
)

// Platform accumulates platform-level counters from toolnexus MetricEvents and
// serves a merged /metrics page.
type Platform struct {
	mu     sync.Mutex
	runs   map[string]int64 // agent name → completed runs
	tokens map[string]int64 // gateway node token label → total LLM tokens
	// sources render extra Prometheus text appended verbatim after the
	// platform families (e.g. ONE toolnexus Client.Metrics).
	sources []func() string
}

// New builds an empty Platform.
func New() *Platform {
	return &Platform{runs: map[string]int64{}, tokens: map[string]int64{}}
}

// Sink returns an OnMetric callback for one agent's client, closing over the
// agent name and the gateway token label (toolnexus events carry neither).
func (p *Platform) Sink(agent, token string) func(tn.MetricEvent) {
	return func(ev tn.MetricEvent) {
		if ev.Event != "run" {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.runs[agent]++
		p.tokens[token] += int64(ev.TotalTokens)
	}
}

// AddSource registers an extra Prometheus-text renderer appended to the page
// (use exactly one toolnexus client's Metrics to avoid duplicate families).
func (p *Platform) AddSource(render func() string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sources = append(p.sources, render)
}

// Handler serves the merged metrics page.
func (p *Platform) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(p.Render()))
	})
}

// Render produces the full page: platform families first, then each source.
func (p *Platform) Render() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var b strings.Builder
	writeCounter(&b, "platform_runs_total", "Total agent runs.", "agent", p.runs)
	writeCounter(&b, "platform_gateway_tokens_total", "Total LLM tokens spent, per gateway node token.", "token", p.tokens)
	for _, src := range p.sources {
		b.WriteString(src())
	}
	return b.String()
}

// writeCounter hand-renders one single-label counter family, series sorted by
// label value (stdlib only — the text format is plain text).
func writeCounter(b *strings.Builder, name, help, label string, m map[string]int64) {
	b.WriteString("# HELP " + name + " " + help + "\n")
	b.WriteString("# TYPE " + name + " counter\n")
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(name + `{` + label + `="` + escape(k) + `"} ` + strconv.FormatInt(m[k], 10) + "\n")
	}
}

// escape escapes a Prometheus label value (backslash, quote, newline).
func escape(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `"`, `\"`)
	v = strings.ReplaceAll(v, "\n", `\n`)
	return v
}
