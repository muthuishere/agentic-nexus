package obs

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// tracerName is the instrumentation scope for every span this package opens.
const tracerName = "github.com/muthuishere/agentic-nexus/internal/obs"

// TurnInfo identifies one agent turn. Every field is a label — TokenID is an
// opaque token identifier, NEVER a token value.
type TurnInfo struct {
	Agent   string
	RunID   string
	Tenant  string
	TokenID string
	Node    string
	Model   string
}

// TurnOutcome closes an agent.turn span.
type TurnOutcome struct {
	Turns  int
	Tokens int
	Status string
	Err    error
}

// LLMStart mirrors toolnexus BeforeLLMEvent (the fields obs needs).
type LLMStart struct {
	Model string
	Turn  int
}

// LLMEnd mirrors toolnexus AfterLLMEvent. PromptTokens/CompletionTokens win
// when non-zero; otherwise they are derived from Response (the raw decoded
// provider payload, which carries usage).
type LLMEnd struct {
	Model            string
	Turn             int
	PromptTokens     int
	CompletionTokens int
	Response         map[string]any
	Err              error
}

// ToolStart mirrors toolnexus BeforeToolEvent.
type ToolStart struct {
	Name   string
	CallID string
	Turn   int
}

// ToolEnd mirrors toolnexus AfterToolEvent.
type ToolEnd struct {
	Name    string
	CallID  string
	Turn    int
	IsError bool
	Output  string
}

// Bridge turns the runtime's lifecycle events into OTel spans.
//
// Correlation strategy (ported from spike S5):
//   - PARENTING rides the context: StartTurn opens the root agent.turn span and
//     returns a span-carrying ctx; the runtime forwards that same ctx to every
//     hook, so tracer.Start(ctx, …) inside a hook parents for free.
//   - OPEN/CLOSE PAIRING cannot ride the context — a Before hook has no way to
//     thread a derived ctx to its paired After hook. In-flight spans are held in
//     keyed maps: LLM spans by turn (one LLM call per turn) and tool spans by
//     call ID (a turn's tool calls execute CONCURRENTLY, so a name-keyed map
//     would collide).
//
// A Bridge is safe for concurrent use.
type Bridge struct {
	tracer trace.Tracer

	// Ledger, when set, receives one cost row per completed LLM call.
	Ledger *Ledger

	mu        sync.Mutex
	llmSpans  map[int]activeSpan
	toolSpans map[string]activeSpan
}

type activeSpan struct {
	span  trace.Span
	start time.Time
}

// NewBridge builds a Bridge over tp. A nil provider means no-op tracing, so a
// disabled OTLP configuration costs nothing and needs no branches at call
// sites.
func NewBridge(tp trace.TracerProvider) *Bridge {
	if tp == nil {
		tp = noop.NewTracerProvider()
	}
	return &Bridge{
		tracer:    tp.Tracer(tracerName),
		llmSpans:  map[int]activeSpan{},
		toolSpans: map[string]activeSpan{},
	}
}

// TurnSpan is the open root span of one agent turn.
type TurnSpan struct {
	span  trace.Span
	start time.Time
}

// StartTurn opens the root "agent.turn" span. Pass the returned ctx into the
// run so every hook-created span parents under it, and End the returned
// TurnSpan when the run returns.
func (b *Bridge) StartTurn(ctx context.Context, info TurnInfo) (context.Context, TurnSpan) {
	attrs := []attribute.KeyValue{attribute.String("agent.name", info.Agent)}
	attrs = appendIfSet(attrs, "agent.run_id", info.RunID)
	attrs = appendIfSet(attrs, "agent.tenant", info.Tenant)
	attrs = appendIfSet(attrs, "agent.token_id", info.TokenID)
	attrs = appendIfSet(attrs, "agent.node", info.Node)
	attrs = appendIfSet(attrs, "agent.model", info.Model)

	ctx, span := b.tracer.Start(ctx, "agent.turn", trace.WithAttributes(attrs...))
	ctx = withTurnInfo(ctx, info)
	return ctx, TurnSpan{span: span, start: time.Now()}
}

// End closes the agent.turn span with the run's outcome.
func (t TurnSpan) End(o TurnOutcome) {
	if t.span == nil {
		return
	}
	t.span.SetAttributes(
		attribute.Int("agent.turns", o.Turns),
		attribute.Int("agent.tokens", o.Tokens),
		attribute.String("agent.status", o.Status),
		attribute.Int64("agent.duration_ms", time.Since(t.start).Milliseconds()),
	)
	setStatus(t.span, o.Err, o.Err != nil, errText(o.Err))
	t.span.End()
}

// BeforeLLM opens an "llm.call" child span for the turn.
func (b *Bridge) BeforeLLM(ctx context.Context, ev LLMStart) {
	_, span := b.tracer.Start(ctx, "llm.call", trace.WithAttributes(
		attribute.String("llm.model", ev.Model),
		attribute.Int("llm.turn", ev.Turn),
	))
	b.mu.Lock()
	b.llmSpans[ev.Turn] = activeSpan{span: span, start: time.Now()}
	b.mu.Unlock()
}

// AfterLLM closes the turn's "llm.call" span and, when a Ledger is wired,
// writes the cost row for the call. An unpaired AfterLLM is ignored.
func (b *Bridge) AfterLLM(ctx context.Context, ev LLMEnd) {
	b.mu.Lock()
	as, ok := b.llmSpans[ev.Turn]
	delete(b.llmSpans, ev.Turn)
	b.mu.Unlock()
	if !ok {
		return
	}
	prompt, completion, found := ev.PromptTokens, ev.CompletionTokens, false
	if prompt != 0 || completion != 0 {
		found = true
	} else {
		prompt, completion, found = UsageFromResponse(ev.Response)
	}
	if found {
		as.span.SetAttributes(
			attribute.Int("llm.prompt_tokens", prompt),
			attribute.Int("llm.completion_tokens", completion),
			attribute.Int("llm.total_tokens", prompt+completion),
		)
	}
	as.span.SetAttributes(attribute.Int64("llm.duration_ms", time.Since(as.start).Milliseconds()))
	setStatus(as.span, ev.Err, ev.Err != nil, errText(ev.Err))
	as.span.End()

	if b.Ledger != nil {
		info, _ := turnInfoFrom(ctx)
		_ = b.Ledger.RecordCall(ctx, info, ev, prompt, completion)
	}
}

// BeforeTool opens a "tool.call" child span keyed by the call ID.
func (b *Bridge) BeforeTool(ctx context.Context, ev ToolStart) {
	_, span := b.tracer.Start(ctx, "tool.call", trace.WithAttributes(
		attribute.String("tool.name", ev.Name),
		attribute.String("tool.call_id", ev.CallID),
		attribute.Int("tool.turn", ev.Turn),
	))
	b.mu.Lock()
	b.toolSpans[ev.CallID] = activeSpan{span: span, start: time.Now()}
	b.mu.Unlock()
}

// AfterTool closes the "tool.call" span for the call ID. Unpaired ⇒ ignored.
func (b *Bridge) AfterTool(_ context.Context, ev ToolEnd) {
	b.mu.Lock()
	as, ok := b.toolSpans[ev.CallID]
	delete(b.toolSpans, ev.CallID)
	b.mu.Unlock()
	if !ok {
		return
	}
	as.span.SetAttributes(attribute.Int64("tool.duration_ms", time.Since(as.start).Milliseconds()))
	setStatus(as.span, nil, ev.IsError, ev.Output)
	as.span.End()
}

// UsageFromResponse pulls prompt/completion token counts out of the raw decoded
// provider payload (OpenAI shape: usage.prompt_tokens / usage.completion_tokens
// as JSON numbers; Anthropic shape: usage.input_tokens / usage.output_tokens).
func UsageFromResponse(resp map[string]any) (prompt, completion int, found bool) {
	u, ok := resp["usage"].(map[string]any)
	if !ok {
		return 0, 0, false
	}
	p, pok := numField(u, "prompt_tokens", "input_tokens")
	c, cok := numField(u, "completion_tokens", "output_tokens")
	if !pok && !cok {
		return 0, 0, false
	}
	return p, c, true
}

// numField reads the first present numeric field under any of the given names.
func numField(m map[string]any, names ...string) (int, bool) {
	for _, n := range names {
		switch v := m[n].(type) {
		case float64:
			return int(v), true
		case int:
			return v, true
		case int64:
			return int(v), true
		}
	}
	return 0, false
}

// setStatus records Ok, or Error with the given description.
func setStatus(span trace.Span, err error, isError bool, desc string) {
	if !isError {
		span.SetStatus(codes.Ok, "")
		return
	}
	if err != nil {
		span.RecordError(err)
	}
	span.SetStatus(codes.Error, desc)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func appendIfSet(attrs []attribute.KeyValue, key, val string) []attribute.KeyValue {
	if val == "" {
		return attrs
	}
	return append(attrs, attribute.String(key, val))
}

// turnInfoKey carries the turn's identity to the After hooks (which receive the
// run ctx but no per-call state) so the ledger row can be labelled.
type turnInfoKey struct{}

func withTurnInfo(ctx context.Context, info TurnInfo) context.Context {
	return context.WithValue(ctx, turnInfoKey{}, info)
}

func turnInfoFrom(ctx context.Context) (TurnInfo, bool) {
	info, ok := ctx.Value(turnInfoKey{}).(TurnInfo)
	return info, ok
}
