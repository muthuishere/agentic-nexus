package platformmetrics

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// fakeUpstream scripts a per-request OpenAI-shaped upstream: the first call
// asks for one "add" tool call, every later call answers plainly. Usage totals
// are fixed so token counters are assertable.
func fakeUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		calls++
		if calls == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[
				{"id":"c1","type":"function","function":{"name":"add","arguments":"{\"a\":1,\"b\":2}"}}
			]}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"done"}}],"usage":{"prompt_tokens":20,"completion_tokens":2,"total_tokens":22}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func toolkit(t *testing.T) *tn.Toolkit {
	t.Helper()
	add := tn.NativeTool("add", "add two numbers",
		tn.JSONSchema{"type": "object", "properties": map[string]any{
			"a": map[string]any{"type": "number"},
			"b": map[string]any{"type": "number"},
		}},
		func(_ context.Context, _ map[string]any) (string, error) { return "3", nil })
	tk, err := tn.CreateToolkit(context.Background(), tn.Options{ExtraTools: []tn.Tool{add}})
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

// scrape GETs the platform's /metrics endpoint over real HTTP.
func scrape(t *testing.T, p *Platform) string {
	t.Helper()
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("content-type = %q", ct)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// TestMergedMetricsEndpoint is the spike proof: run agent turns through real
// toolnexus clients, scrape /metrics, and see BOTH families — the platform's
// per-agent/per-token counters (from OnMetric closures) and toolnexus's own
// Prometheus text (from Client.Metrics()) — with correct labels and values.
func TestMergedMetricsEndpoint(t *testing.T) {
	upstream := fakeUpstream(t)
	tk := toolkit(t)
	p := New()

	// Agent A: full turn with a tool call (2 LLM calls, 15+22 = 37 tokens).
	clientA := tn.CreateClient(tn.ClientOptions{
		BaseURL: upstream.URL, Style: tn.StyleOpenAI, Model: "gpt-fake-4", APIKey: "k",
		OnMetric: p.Sink("support-bot", "node-alpha"),
	})
	// Agent B: plain turn, same shared upstream (1 LLM call, 22 tokens),
	// separate gateway token.
	clientB := tn.CreateClient(tn.ClientOptions{
		BaseURL: upstream.URL, Style: tn.StyleOpenAI, Model: "gpt-fake-4", APIKey: "k",
		OnMetric: p.Sink("research-bot", "node-beta"),
	})
	// Exactly ONE toolnexus registry feeds the page (see metrics.go header).
	p.AddSource(clientA.Metrics)

	if _, err := clientA.Run(context.Background(), "1+2?", tk); err != nil {
		t.Fatalf("agent A run: %v", err)
	}
	if _, err := clientB.Run(context.Background(), "hi", tk); err != nil {
		t.Fatalf("agent B run: %v", err)
	}

	page := scrape(t, p)

	wantLines := []string{
		// (a) platform families, per-agent and per-token labels.
		`platform_runs_total{agent="research-bot"} 1`,
		`platform_runs_total{agent="support-bot"} 1`,
		`platform_gateway_tokens_total{token="node-alpha"} 37`,
		`platform_gateway_tokens_total{token="node-beta"} 22`,
		// (b) toolnexus's own registry (client A: 2 ok LLM calls, 1 tool call).
		`toolnexus_llm_requests_total{model="gpt-fake-4",status="ok"} 2`,
		`toolnexus_llm_tokens_total{type="prompt"} 30`,
		`toolnexus_llm_tokens_total{type="completion"} 7`,
		`toolnexus_tool_calls_total{tool="add",source="native",is_error="false",pending="false"} 1`,
	}
	for _, line := range wantLines {
		if !strings.Contains(page, line) {
			t.Errorf("metrics page missing line %q\n--- page ---\n%s", line, page)
		}
	}
	// Each family must be declared exactly once (no duplicate # TYPE blocks).
	for _, fam := range []string{"platform_runs_total", "platform_gateway_tokens_total", "toolnexus_llm_requests_total"} {
		if n := strings.Count(page, "# TYPE "+fam+" "); n != 1 {
			t.Errorf("# TYPE %s appears %d times, want 1", fam, n)
		}
	}
}

// TestSinkAccumulation table-drives the OnMetric → counter fold: only "run"
// events count, values accumulate per label, labels stay isolated.
func TestSinkAccumulation(t *testing.T) {
	cases := []struct {
		name   string
		events []struct {
			agent, token string
			ev           tn.MetricEvent
		}
		wantRuns   map[string]int64
		wantTokens map[string]int64
	}{
		{
			name: "llm and tool events are ignored",
			events: []struct {
				agent, token string
				ev           tn.MetricEvent
			}{
				{"a", "t1", tn.MetricEvent{Event: "llm", Model: "m", PromptTokens: 9}},
				{"a", "t1", tn.MetricEvent{Event: "tool", Tool: "x"}},
			},
			wantRuns:   map[string]int64{},
			wantTokens: map[string]int64{},
		},
		{
			name: "runs accumulate per agent, tokens per node token",
			events: []struct {
				agent, token string
				ev           tn.MetricEvent
			}{
				{"a", "t1", tn.MetricEvent{Event: "run", TotalTokens: 10}},
				{"a", "t1", tn.MetricEvent{Event: "run", TotalTokens: 5}},
				{"b", "t1", tn.MetricEvent{Event: "run", TotalTokens: 7}},
				{"c", "t2", tn.MetricEvent{Event: "run", TotalTokens: 1}},
			},
			wantRuns:   map[string]int64{"a": 2, "b": 1, "c": 1},
			wantTokens: map[string]int64{"t1": 22, "t2": 1},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := New()
			for _, e := range tc.events {
				p.Sink(e.agent, e.token)(e.ev)
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			if len(p.runs) != len(tc.wantRuns) {
				t.Fatalf("runs = %v, want %v", p.runs, tc.wantRuns)
			}
			for k, v := range tc.wantRuns {
				if p.runs[k] != v {
					t.Errorf("runs[%s] = %d, want %d", k, p.runs[k], v)
				}
			}
			if len(p.tokens) != len(tc.wantTokens) {
				t.Fatalf("tokens = %v, want %v", p.tokens, tc.wantTokens)
			}
			for k, v := range tc.wantTokens {
				if p.tokens[k] != v {
					t.Errorf("tokens[%s] = %d, want %d", k, p.tokens[k], v)
				}
			}
		})
	}
}

// TestRenderEscaping pins the hand-rendered exposition format details.
func TestRenderEscaping(t *testing.T) {
	p := New()
	p.Sink(`we"ird\agent`, "t")(tn.MetricEvent{Event: "run", TotalTokens: 1})
	page := p.Render()
	if !strings.Contains(page, `platform_runs_total{agent="we\"ird\\agent"} 1`) {
		t.Fatalf("escaping wrong:\n%s", page)
	}
	if !strings.HasSuffix(page, "\n") {
		t.Fatal("page must end with a newline")
	}
}
