package obs_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/muthuishere/agentic-nexus/internal/obs"
)

// recorder builds a Bridge writing into an in-memory span recorder (the spans
// are asserted directly — never through exported output).
func recorder(t *testing.T) (*obs.Bridge, *tracetest.SpanRecorder) {
	t.Helper()
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	return obs.NewBridge(tp), sr
}

// spanByName finds exactly one ended span with the given name.
func spanByName(t *testing.T, sr *tracetest.SpanRecorder, name string) sdktrace.ReadOnlySpan {
	t.Helper()
	var found []sdktrace.ReadOnlySpan
	for _, s := range sr.Ended() {
		if s.Name() == name {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly 1 %q span, got %d (%v)", name, len(found), names(sr.Ended()))
	}
	return found[0]
}

func names(spans []sdktrace.ReadOnlySpan) []string {
	out := make([]string, 0, len(spans))
	for _, s := range spans {
		out = append(out, s.Name())
	}
	return out
}

// attrs flattens a span's attributes into a comparable map.
func attrs(s sdktrace.ReadOnlySpan) map[string]any {
	out := map[string]any{}
	for _, kv := range s.Attributes() {
		out[string(kv.Key)] = kv.Value.AsInterface()
	}
	return out
}

// openaiUsage is the raw decoded provider payload shape AfterLLM carries.
func openaiUsage(prompt, completion int) map[string]any {
	return map[string]any{"usage": map[string]any{
		"prompt_tokens":     float64(prompt),
		"completion_tokens": float64(completion),
	}}
}

func TestTurnSpanTree(t *testing.T) {
	b, sr := recorder(t)

	ctx, turn := b.StartTurn(context.Background(), obs.TurnInfo{
		Agent: "researcher", RunID: "run-1", Tenant: "acme", Model: "gpt-x",
	})
	b.BeforeLLM(ctx, obs.LLMStart{Model: "gpt-x", Turn: 1})
	b.AfterLLM(ctx, obs.LLMEnd{Model: "gpt-x", Turn: 1, Response: openaiUsage(3, 2)})
	b.BeforeTool(ctx, obs.ToolStart{Name: "add", CallID: "c1", Turn: 1})
	b.AfterTool(ctx, obs.ToolEnd{Name: "add", CallID: "c1", Turn: 1})
	turn.End(obs.TurnOutcome{Turns: 1, Tokens: 5, Status: "succeeded"})

	if got := len(sr.Ended()); got != 3 {
		t.Fatalf("want 3 spans, got %d (%v)", got, names(sr.Ended()))
	}
	root := spanByName(t, sr, "agent.turn")
	llm := spanByName(t, sr, "llm.call")
	tool := spanByName(t, sr, "tool.call")

	for _, child := range []sdktrace.ReadOnlySpan{llm, tool} {
		if child.Parent().SpanID() != root.SpanContext().SpanID() {
			t.Errorf("%s is not parented under agent.turn", child.Name())
		}
		if child.SpanContext().TraceID() != root.SpanContext().TraceID() {
			t.Errorf("%s has a different trace id than agent.turn", child.Name())
		}
	}

	rootAttrs := attrs(root)
	for k, want := range map[string]any{
		"agent.name":   "researcher",
		"agent.run_id": "run-1",
		"agent.tenant": "acme",
		"agent.turns":  int64(1),
		"agent.tokens": int64(5),
		"agent.status": "succeeded",
	} {
		if rootAttrs[k] != want {
			t.Errorf("agent.turn attr %s = %v, want %v", k, rootAttrs[k], want)
		}
	}

	llmAttrs := attrs(llm)
	for k, want := range map[string]any{
		"llm.model":             "gpt-x",
		"llm.turn":              int64(1),
		"llm.prompt_tokens":     int64(3),
		"llm.completion_tokens": int64(2),
	} {
		if llmAttrs[k] != want {
			t.Errorf("llm.call attr %s = %v, want %v", k, llmAttrs[k], want)
		}
	}
	if _, ok := llmAttrs["llm.duration_ms"]; !ok {
		t.Error("llm.call missing llm.duration_ms")
	}
	toolAttrs := attrs(tool)
	if toolAttrs["tool.name"] != "add" || toolAttrs["tool.call_id"] != "c1" {
		t.Errorf("tool.call attrs = %v", toolAttrs)
	}
	if _, ok := toolAttrs["tool.duration_ms"]; !ok {
		t.Error("tool.call missing tool.duration_ms")
	}
	if llm.EndTime().Before(llm.StartTime()) || tool.EndTime().Before(tool.StartTime()) {
		t.Error("child spans are not correctly timed")
	}
}

func TestBridgeCases(t *testing.T) {
	tests := []struct {
		name  string
		drive func(b *obs.Bridge, ctx context.Context)
		// wantSpans counts ended spans EXCLUDING the root agent.turn.
		wantSpans int
		check     func(t *testing.T, sr *tracetest.SpanRecorder)
	}{
		{
			name: "llm error records error status",
			drive: func(b *obs.Bridge, ctx context.Context) {
				b.BeforeLLM(ctx, obs.LLMStart{Model: "gpt-x", Turn: 1})
				b.AfterLLM(ctx, obs.LLMEnd{Model: "gpt-x", Turn: 1, Err: errors.New("upstream 500")})
			},
			wantSpans: 1,
			check: func(t *testing.T, sr *tracetest.SpanRecorder) {
				s := spanByName(t, sr, "llm.call")
				if s.Status().Code.String() != "Error" {
					t.Errorf("status = %v, want Error", s.Status().Code)
				}
				if s.Status().Description != "upstream 500" {
					t.Errorf("description = %q", s.Status().Description)
				}
			},
		},
		{
			name: "tool error records error status",
			drive: func(b *obs.Bridge, ctx context.Context) {
				b.BeforeTool(ctx, obs.ToolStart{Name: "add", CallID: "c1", Turn: 1})
				b.AfterTool(ctx, obs.ToolEnd{Name: "add", CallID: "c1", Turn: 1, IsError: true, Output: "boom"})
			},
			wantSpans: 1,
			check: func(t *testing.T, sr *tracetest.SpanRecorder) {
				s := spanByName(t, sr, "tool.call")
				if s.Status().Code.String() != "Error" || s.Status().Description != "boom" {
					t.Errorf("status = %v/%q", s.Status().Code, s.Status().Description)
				}
			},
		},
		{
			name: "unpaired after hooks are ignored",
			drive: func(b *obs.Bridge, ctx context.Context) {
				b.AfterLLM(ctx, obs.LLMEnd{Model: "gpt-x", Turn: 7})
				b.AfterTool(ctx, obs.ToolEnd{Name: "add", CallID: "nope", Turn: 7})
			},
			wantSpans: 0,
		},
		{
			name: "unclosed spans do not leak into the recorder",
			drive: func(b *obs.Bridge, ctx context.Context) {
				b.BeforeLLM(ctx, obs.LLMStart{Model: "gpt-x", Turn: 1})
				b.BeforeTool(ctx, obs.ToolStart{Name: "add", CallID: "c1", Turn: 1})
			},
			wantSpans: 0,
		},
		{
			name: "concurrent tool calls in one turn are keyed by call id",
			drive: func(b *obs.Bridge, ctx context.Context) {
				var wg sync.WaitGroup
				for _, id := range []string{"c1", "c2", "c3", "c4"} {
					wg.Add(1)
					go func(id string) {
						defer wg.Done()
						b.BeforeTool(ctx, obs.ToolStart{Name: "add", CallID: id, Turn: 1})
						b.AfterTool(ctx, obs.ToolEnd{Name: "add", CallID: id, Turn: 1})
					}(id)
				}
				wg.Wait()
			},
			wantSpans: 4,
			check: func(t *testing.T, sr *tracetest.SpanRecorder) {
				seen := map[string]bool{}
				for _, s := range sr.Ended() {
					if s.Name() != "tool.call" {
						continue
					}
					id, _ := attrs(s)["tool.call_id"].(string)
					if seen[id] {
						t.Errorf("duplicate tool.call for id %q", id)
					}
					seen[id] = true
				}
				if len(seen) != 4 {
					t.Errorf("want 4 distinct call ids, got %d", len(seen))
				}
			},
		},
		{
			name: "one llm call per turn across many turns",
			drive: func(b *obs.Bridge, ctx context.Context) {
				for turn := 1; turn <= 3; turn++ {
					b.BeforeLLM(ctx, obs.LLMStart{Model: "gpt-x", Turn: turn})
					b.AfterLLM(ctx, obs.LLMEnd{Model: "gpt-x", Turn: turn, Response: openaiUsage(turn, turn)})
				}
			},
			wantSpans: 3,
			check: func(t *testing.T, sr *tracetest.SpanRecorder) {
				var total int64
				for _, s := range sr.Ended() {
					if s.Name() != "llm.call" {
						continue
					}
					if v, ok := attrs(s)["llm.prompt_tokens"].(int64); ok {
						total += v
					}
				}
				if total != 6 {
					t.Errorf("prompt tokens summed = %d, want 6", total)
				}
			},
		},
		{
			name: "explicit token counts win over the raw response",
			drive: func(b *obs.Bridge, ctx context.Context) {
				b.BeforeLLM(ctx, obs.LLMStart{Model: "gpt-x", Turn: 1})
				b.AfterLLM(ctx, obs.LLMEnd{
					Model: "gpt-x", Turn: 1,
					PromptTokens: 11, CompletionTokens: 12,
					Response: openaiUsage(3, 2),
				})
			},
			wantSpans: 1,
			check: func(t *testing.T, sr *tracetest.SpanRecorder) {
				a := attrs(spanByName(t, sr, "llm.call"))
				if a["llm.prompt_tokens"] != int64(11) || a["llm.completion_tokens"] != int64(12) {
					t.Errorf("attrs = %v", a)
				}
			},
		},
		{
			name: "streamed response without usage omits token attributes",
			drive: func(b *obs.Bridge, ctx context.Context) {
				b.BeforeLLM(ctx, obs.LLMStart{Model: "gpt-x", Turn: 1})
				b.AfterLLM(ctx, obs.LLMEnd{Model: "gpt-x", Turn: 1, Response: map[string]any{"streamed": true}})
			},
			wantSpans: 1,
			check: func(t *testing.T, sr *tracetest.SpanRecorder) {
				a := attrs(spanByName(t, sr, "llm.call"))
				if _, ok := a["llm.prompt_tokens"]; ok {
					t.Errorf("unexpected token attr: %v", a)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, sr := recorder(t)
			ctx, turn := b.StartTurn(context.Background(), obs.TurnInfo{Agent: "a", RunID: "r"})
			tc.drive(b, ctx)
			turn.End(obs.TurnOutcome{Status: "succeeded"})

			if got := len(sr.Ended()) - 1; got != tc.wantSpans {
				t.Fatalf("child spans = %d, want %d (%v)", got, tc.wantSpans, names(sr.Ended()))
			}
			if tc.check != nil {
				tc.check(t, sr)
			}
		})
	}
}

// TestNoopProviderIsSilent proves a Bridge over a nil/noop provider records
// nothing and never panics — the shape a disabled OTLP config produces.
func TestNoopProviderIsSilent(t *testing.T) {
	for _, tp := range []trace.TracerProvider{nil, nil} {
		b := obs.NewBridge(tp)
		ctx, turn := b.StartTurn(context.Background(), obs.TurnInfo{Agent: "a"})
		b.BeforeLLM(ctx, obs.LLMStart{Model: "m", Turn: 1})
		b.AfterLLM(ctx, obs.LLMEnd{Model: "m", Turn: 1})
		b.BeforeTool(ctx, obs.ToolStart{Name: "t", CallID: "c"})
		b.AfterTool(ctx, obs.ToolEnd{Name: "t", CallID: "c"})
		turn.End(obs.TurnOutcome{Status: "succeeded"})
		if trace.SpanFromContext(ctx).IsRecording() {
			t.Error("noop provider produced a recording span")
		}
	}
}
