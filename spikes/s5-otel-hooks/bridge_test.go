package otelhooks

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// fakeUpstream scripts an OpenAI-shaped two-turn conversation: turn 0 asks for
// one "add" tool call, turn 1 answers. Both replies carry usage.
func fakeUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	turn := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if turn == 0 {
			turn++
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[
				{"id":"call-1","type":"function","function":{"name":"add","arguments":"{\"a\":2,\"b\":3}"}}
			]}}],"usage":{"prompt_tokens":12,"completion_tokens":7,"total_tokens":19}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"the sum is 5"}}],"usage":{"prompt_tokens":30,"completion_tokens":4,"total_tokens":34}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// runTracedTurn wires a Bridge into a real toolnexus client, runs one full
// agent turn (LLM → tool → LLM) against the fake upstream, and returns the
// recorded spans.
func runTracedTurn(t *testing.T, toolErr error) []sdktrace.ReadOnlySpan {
	t.Helper()

	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	b := New(tp.Tracer("s5"))

	add := tn.NativeTool("add", "add two numbers",
		tn.JSONSchema{"type": "object", "properties": map[string]any{
			"a": map[string]any{"type": "number"},
			"b": map[string]any{"type": "number"},
		}},
		func(_ context.Context, args map[string]any) (string, error) {
			if toolErr != nil {
				return "", toolErr
			}
			return "5", nil
		})
	tk, err := tn.CreateToolkit(context.Background(), tn.Options{ExtraTools: []tn.Tool{add}})
	if err != nil {
		t.Fatal(err)
	}

	c := tn.CreateClient(tn.ClientOptions{
		BaseURL: fakeUpstream(t).URL,
		Style:   tn.StyleOpenAI,
		Model:   "gpt-fake-4",
		APIKey:  "test-key",
		Hooks:   b.Hooks(),
	})

	ctx, root := b.StartTurn(context.Background(), "support-bot")
	res, err := c.Run(ctx, "what is 2+3?", tk)
	root.End()
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Text != "the sum is 5" {
		t.Fatalf("text = %q", res.Text)
	}
	return sr.Ended()
}

func spansNamed(spans []sdktrace.ReadOnlySpan, name string) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, s := range spans {
		if s.Name() == name {
			out = append(out, s)
		}
	}
	return out
}

func attrOf(s sdktrace.ReadOnlySpan, key attribute.Key) (attribute.Value, bool) {
	for _, kv := range s.Attributes() {
		if kv.Key == key {
			return kv.Value, true
		}
	}
	return attribute.Value{}, false
}

// TestTraceShape is the spike proof: one agent turn yields a coherent span
// tree — root agent.turn, two llm.call children (with model + token attrs),
// one tool.call child (with name + status) — from the four hooks alone.
func TestTraceShape(t *testing.T) {
	cases := []struct {
		name           string
		toolErr        error
		wantToolStatus codes.Code
	}{
		{name: "tool succeeds", toolErr: nil, wantToolStatus: codes.Ok},
		{name: "tool errors", toolErr: errors.New("adder exploded"), wantToolStatus: codes.Error},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spans := runTracedTurn(t, tc.toolErr)

			roots := spansNamed(spans, "agent.turn")
			if len(roots) != 1 {
				t.Fatalf("agent.turn spans = %d, want 1", len(roots))
			}
			root := roots[0]
			if v, ok := attrOf(root, "agent.name"); !ok || v.AsString() != "support-bot" {
				t.Fatalf("agent.name attr = %v (present=%v)", v.Emit(), ok)
			}
			rootID := root.SpanContext().SpanID()
			rootTrace := root.SpanContext().TraceID()

			// Every non-root span parents under agent.turn, same trace.
			assertChild := func(s sdktrace.ReadOnlySpan) {
				t.Helper()
				if s.Parent().SpanID() != rootID {
					t.Fatalf("%s parent = %s, want root %s", s.Name(), s.Parent().SpanID(), rootID)
				}
				if s.SpanContext().TraceID() != rootTrace {
					t.Fatalf("%s trace = %s, want %s", s.Name(), s.SpanContext().TraceID(), rootTrace)
				}
			}

			llms := spansNamed(spans, "llm.call")
			if len(llms) != 2 {
				t.Fatalf("llm.call spans = %d, want 2", len(llms))
			}
			wantTokens := map[int][2]int64{0: {12, 7}, 1: {30, 4}} // turn → prompt, completion
			for _, s := range llms {
				assertChild(s)
				if v, ok := attrOf(s, "llm.model"); !ok || v.AsString() != "gpt-fake-4" {
					t.Fatalf("llm.model attr = %v (present=%v)", v.Emit(), ok)
				}
				turnV, ok := attrOf(s, "llm.turn")
				if !ok {
					t.Fatal("llm.turn attr missing")
				}
				want := wantTokens[int(turnV.AsInt64())]
				p, pok := attrOf(s, "llm.prompt_tokens")
				c, cok := attrOf(s, "llm.completion_tokens")
				if !pok || !cok || p.AsInt64() != want[0] || c.AsInt64() != want[1] {
					t.Fatalf("turn %d tokens = %v/%v, want %d/%d", turnV.AsInt64(), p.Emit(), c.Emit(), want[0], want[1])
				}
			}

			tools := spansNamed(spans, "tool.call")
			if len(tools) != 1 {
				t.Fatalf("tool.call spans = %d, want 1", len(tools))
			}
			tool := tools[0]
			assertChild(tool)
			if v, ok := attrOf(tool, "tool.name"); !ok || v.AsString() != "add" {
				t.Fatalf("tool.name attr = %v (present=%v)", v.Emit(), ok)
			}
			if _, ok := attrOf(tool, "tool.duration_ms"); !ok {
				t.Fatal("tool.duration_ms attr missing")
			}
			if tool.Status().Code != tc.wantToolStatus {
				t.Fatalf("tool status = %v, want %v", tool.Status().Code, tc.wantToolStatus)
			}

			// No stray spans, and nothing left open in the bridge's maps.
			if got := len(spans); got != 4 {
				for _, s := range spans {
					t.Logf("span: %s", s.Name())
				}
				t.Fatalf("total ended spans = %d, want 4", got)
			}
		})
	}
}

// TestNoOpenSpansLeak asserts the keyed maps drain — every Before has been
// paired with its After by the end of the run.
func TestNoOpenSpansLeak(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	b := New(tp.Tracer("s5"))

	// Drive the hooks directly, as toolnexus would.
	ctx, root := b.StartTurn(context.Background(), "a")
	h := b.Hooks()
	if _, err := h.BeforeLLM(ctx, tn.BeforeLLMEvent{Model: "m", Turn: 0}); err != nil {
		t.Fatal(err)
	}
	if err := h.AfterLLM(ctx, tn.AfterLLMEvent{Response: map[string]any{}, Model: "m", Turn: 0}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.BeforeTool(ctx, tn.BeforeToolEvent{Name: "t", ID: "id-1", Turn: 0}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.AfterTool(ctx, tn.AfterToolEvent{Name: "t", ID: "id-1", Turn: 0}); err != nil {
		t.Fatal(err)
	}
	root.End()

	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.llmSpans) != 0 || len(b.toolSpans) != 0 {
		t.Fatalf("leaked spans: llm=%d tool=%d", len(b.llmSpans), len(b.toolSpans))
	}
	if got := len(sr.Ended()); got != 3 {
		t.Fatalf("ended spans = %d, want 3", got)
	}
}
