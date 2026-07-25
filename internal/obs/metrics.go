package obs

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// contentType is the Prometheus text exposition content type.
const contentType = "text/plain; version=0.0.4; charset=utf-8"

// Labels is the identity the platform attaches to a metric event. The runtime's
// own events carry NO agent identity (see the package doc), so each sink closes
// over these. TokenID is an opaque token identifier, never a token value.
type Labels struct {
	Agent   string
	Tenant  string
	TokenID string
	Node    string
}

// MetricSample mirrors the runtime's semantic metric event. Event discriminates
// which fields are meaningful:
//
//	"llm"  → Model, Status, Ms, PromptTokens, CompletionTokens
//	"tool" → Tool, Source, IsError, Ms, Pending
//	"run"  → Model, Turns, ToolCalls, TotalTokens, Ms, Error (failure only)
type MetricSample struct {
	Event            string
	Model            string
	Status           string
	Ms               int64
	PromptTokens     int
	CompletionTokens int
	Tool             string
	Source           string
	IsError          bool
	Pending          bool
	Turns            int
	ToolCalls        int
	TotalTokens      int
	Error            string
}

// Metrics is the platform's counter registry plus the merged `/metrics` page.
//
// No Prometheus client library is used on purpose (proposal Impact): the text
// format is plain text, a single static binary stays a single static binary,
// and — the part a library could not do — foreign exposition text from the
// runtime's own registries is MERGED BY FAMILY NAME rather than concatenated.
// Concatenation was the known spike friction: N runtime clients each render the
// same `toolnexus_*` families, and a page that declares a family twice is not
// valid exposition text.
type Metrics struct {
	mu       sync.Mutex
	counters map[string]*counterFamily
	order    []string
	sources  []func() string
}

// counterFamily is one hand-rolled counter family.
type counterFamily struct {
	name   string
	help   string
	labels []string
	// series maps the ordered label values (joined by \x00) to the count.
	series map[string]int64
}

// The platform's own families. Declared up front so an untouched registry still
// renders a valid, empty-but-valid page (the runtime's contract too).
const (
	famRuns      = "nexus_runs_total"
	famRunErrors = "nexus_run_errors_total"
	famLLMReqs   = "nexus_llm_requests_total"
	famLLMTokens = "nexus_llm_tokens_total"
	famToolCalls = "nexus_tool_calls_total"
)

// NewMetrics builds an empty registry with every platform family declared.
func NewMetrics() *Metrics {
	m := &Metrics{counters: map[string]*counterFamily{}}
	m.declare(famRuns, "Total agent runs.", "agent", "tenant", "token_id", "node")
	m.declare(famRunErrors, "Total failed agent runs.", "agent", "tenant", "token_id", "node")
	m.declare(famLLMReqs, "Total LLM requests.", "agent", "model", "status")
	m.declare(famLLMTokens, "Total LLM tokens, by direction.", "agent", "model", "type")
	m.declare(famToolCalls, "Total tool calls.", "agent", "tool", "source", "is_error")
	return m
}

func (m *Metrics) declare(name, help string, labels ...string) {
	m.counters[name] = &counterFamily{name: name, help: help, labels: labels, series: map[string]int64{}}
	m.order = append(m.order, name)
}

// Sink returns a callback for one agent's runtime client, closing over the
// identity the runtime's events do not carry.
func (m *Metrics) Sink(l Labels) func(MetricSample) {
	return func(s MetricSample) { m.Observe(l, s) }
}

// Observe folds one metric sample into the platform counters.
func (m *Metrics) Observe(l Labels, s MetricSample) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch s.Event {
	case "run":
		m.add(famRuns, 1, l.Agent, l.Tenant, l.TokenID, l.Node)
		if s.Error != "" {
			m.add(famRunErrors, 1, l.Agent, l.Tenant, l.TokenID, l.Node)
		}
		if s.TotalTokens != 0 {
			m.add(famLLMTokens, int64(s.TotalTokens), l.Agent, s.Model, "total")
		}
	case "llm":
		status := s.Status
		if status == "" {
			status = "ok"
		}
		m.add(famLLMReqs, 1, l.Agent, s.Model, status)
		if s.PromptTokens != 0 {
			m.add(famLLMTokens, int64(s.PromptTokens), l.Agent, s.Model, "prompt")
		}
		if s.CompletionTokens != 0 {
			m.add(famLLMTokens, int64(s.CompletionTokens), l.Agent, s.Model, "completion")
		}
	case "tool":
		m.add(famToolCalls, 1, l.Agent, s.Tool, s.Source, strconv.FormatBool(s.IsError))
	}
}

// add increments one series of a family (caller holds the lock).
func (m *Metrics) add(family string, delta int64, values ...string) {
	f := m.counters[family]
	if f == nil {
		return
	}
	f.series[strings.Join(values, "\x00")] += delta
}

// AddSource registers a foreign Prometheus-text renderer (a runtime client's
// Metrics()). Any number may be added: families colliding with each other or
// with the platform's are merged, never duplicated.
func (m *Metrics) AddSource(render func() string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sources = append(m.sources, render)
}

// Handler serves the merged page.
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(m.Render()))
	})
}

// Render produces the whole page: platform families first, then every source,
// all merged by family name.
func (m *Metrics) Render() string {
	m.mu.Lock()
	chunks := []string{m.renderPlatformLocked()}
	sources := make([]func() string, len(m.sources))
	copy(sources, m.sources)
	m.mu.Unlock()

	// Sources render OUTSIDE our lock: a foreign renderer takes its own.
	for _, src := range sources {
		chunks = append(chunks, src())
	}
	return mergeFamilies(chunks)
}

// renderPlatformLocked renders the platform's own counters (caller holds lock).
func (m *Metrics) renderPlatformLocked() string {
	var b strings.Builder
	for _, name := range m.order {
		f := m.counters[name]
		b.WriteString("# HELP " + f.name + " " + f.help + "\n")
		b.WriteString("# TYPE " + f.name + " counter\n")
		keys := make([]string, 0, len(f.series))
		for k := range f.series {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString(f.name + "{")
			for i, v := range strings.Split(k, "\x00") {
				if i > 0 {
					b.WriteString(",")
				}
				b.WriteString(f.labels[i] + `="` + escapeLabel(v) + `"`)
			}
			b.WriteString("} " + strconv.FormatInt(f.series[k], 10) + "\n")
		}
	}
	return b.String()
}

// escapeLabel escapes a Prometheus label value (backslash, quote, newline).
func escapeLabel(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `"`, `\"`)
	v = strings.ReplaceAll(v, "\n", `\n`)
	return v
}

// mergedFamily accumulates one family across every chunk.
type mergedFamily struct {
	name  string
	help  string
	typ   string
	order []string // series identities, first-seen order
	vals  map[string]*mergedSample
}

// mergedSample keeps the verbatim first value so a single-source series is
// byte-preserved, and a numeric sum for the duplicate case.
type mergedSample struct {
	raw   string
	sum   float64
	count int
	numOK bool
}

// mergeFamilies merges Prometheus exposition chunks into ONE valid page:
// each family is declared exactly once, series keep first-seen order, and two
// chunks reporting the SAME series identity are summed (the runtime's
// registries are per-client cumulative counters over disjoint calls, so
// addition is the correct fold — and the only one that keeps histogram buckets
// cumulative).
func mergeFamilies(chunks []string) string {
	// Pass 1 — collect declarations so suffix folding (_bucket/_sum/_count)
	// can resolve a sample to its family even when the declaration lives in a
	// later chunk.
	typeOf := map[string]string{}
	helpOf := map[string]string{}
	var order []string
	seen := map[string]bool{}
	note := func(name string) {
		if !seen[name] {
			seen[name] = true
			order = append(order, name)
		}
	}
	for _, chunk := range chunks {
		for _, line := range splitLines(chunk) {
			switch {
			case strings.HasPrefix(line, "# HELP "):
				name, rest := cutWord(line[len("# HELP "):])
				note(name)
				if helpOf[name] == "" {
					helpOf[name] = rest
				}
			case strings.HasPrefix(line, "# TYPE "):
				name, rest := cutWord(line[len("# TYPE "):])
				note(name)
				if typeOf[name] == "" {
					typeOf[name] = rest
				}
			}
		}
	}

	fams := map[string]*mergedFamily{}
	get := func(name string) *mergedFamily {
		f := fams[name]
		if f == nil {
			typ := typeOf[name]
			if typ == "" {
				typ = "untyped"
			}
			f = &mergedFamily{name: name, help: helpOf[name], typ: typ, vals: map[string]*mergedSample{}}
			fams[name] = f
			note(name)
		}
		return f
	}

	// Pass 2 — fold the samples.
	for _, chunk := range chunks {
		for _, line := range splitLines(chunk) {
			if strings.HasPrefix(line, "#") {
				continue
			}
			ident, value, ok := cutSample(line)
			if !ok {
				continue
			}
			f := get(familyName(ident, typeOf))
			s := f.vals[ident]
			if s == nil {
				n, err := strconv.ParseFloat(value, 64)
				s = &mergedSample{raw: value, sum: n, numOK: err == nil}
				f.vals[ident] = s
				f.order = append(f.order, ident)
			} else if n, err := strconv.ParseFloat(value, 64); err == nil && s.numOK {
				s.sum += n
			}
			s.count++
		}
	}

	var b strings.Builder
	for _, name := range order {
		f := get(name)
		if f.help != "" {
			b.WriteString("# HELP " + f.name + " " + f.help + "\n")
		}
		b.WriteString("# TYPE " + f.name + " " + f.typ + "\n")
		for _, ident := range f.order {
			s := f.vals[ident]
			value := s.raw
			if s.count > 1 && s.numOK {
				value = strconv.FormatFloat(s.sum, 'g', -1, 64)
			}
			b.WriteString(ident + " " + value + "\n")
		}
	}
	return b.String()
}

// splitLines splits exposition text into non-empty lines (a missing trailing
// newline is tolerated).
func splitLines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimRight(line, "\r"); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// cutWord splits "word rest".
func cutWord(s string) (word, rest string) {
	if i := strings.IndexByte(s, ' '); i >= 0 {
		return s[:i], s[i+1:]
	}
	return s, ""
}

// cutSample splits a sample line into its identity ("name{labels}") and value.
func cutSample(line string) (ident, value string, ok bool) {
	i := strings.LastIndexByte(line, ' ')
	if i <= 0 {
		return "", "", false
	}
	return line[:i], line[i+1:], true
}

// familyName resolves a sample's metric name to its family, folding the
// histogram/summary suffixes onto the declared base family.
func familyName(ident string, typeOf map[string]string) string {
	name := ident
	if i := strings.IndexByte(name, '{'); i >= 0 {
		name = name[:i]
	}
	if _, declared := typeOf[name]; declared {
		return name
	}
	for _, sfx := range []string{"_bucket", "_sum", "_count"} {
		base := strings.TrimSuffix(name, sfx)
		if base == name {
			continue
		}
		if k := typeOf[base]; k == "histogram" || k == "summary" {
			return base
		}
	}
	return name
}
