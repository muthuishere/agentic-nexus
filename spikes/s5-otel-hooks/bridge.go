// Spike S5 — an OTel tracing bridge fed ONLY by toolnexus's four lifecycle
// hooks (Hooks.BeforeLLM / AfterLLM / BeforeTool / AfterTool, client.go §8).
//
// Correlation strategy (the spike's core finding):
//   - PARENTING rides the context. The platform opens the root "agent.turn"
//     span before calling Client.Run and passes the span-carrying ctx in;
//     toolnexus forwards that same ctx to every hook, so tracer.Start(ctx, …)
//     inside a hook parents correctly for free.
//   - OPEN/CLOSE pairing CANNOT ride the context. A Before-hook has no way to
//     thread a derived ctx to its paired After-hook (hooks return overrides,
//     not contexts), so in-flight spans are held in keyed maps: LLM spans by
//     Turn (one LLM call per turn), tool spans by tool-call ID (unique per
//     call — required, because toolnexus executes a turn's tool calls
//     CONCURRENTLY, so a name-keyed map would collide).
package otelhooks

import (
	"context"
	"sync"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Bridge turns toolnexus hook callbacks into OTel spans.
type Bridge struct {
	tracer trace.Tracer

	mu        sync.Mutex
	llmSpans  map[int]trace.Span    // keyed by BeforeLLMEvent.Turn
	toolSpans map[string]activeTool // keyed by BeforeToolEvent.ID
}

type activeTool struct {
	span  trace.Span
	start time.Time
}

// New builds a Bridge over the given tracer.
func New(tracer trace.Tracer) *Bridge {
	return &Bridge{
		tracer:    tracer,
		llmSpans:  map[int]trace.Span{},
		toolSpans: map[string]activeTool{},
	}
}

// StartTurn opens the root "agent.turn" span. Pass the returned ctx to
// Client.Run so every hook-created span parents under it, and End() the
// returned span when Run returns.
func (b *Bridge) StartTurn(ctx context.Context, agent string) (context.Context, trace.Span) {
	return b.tracer.Start(ctx, "agent.turn",
		trace.WithAttributes(attribute.String("agent.name", agent)))
}

// Hooks returns the toolnexus lifecycle hooks that feed the bridge.
func (b *Bridge) Hooks() *tn.Hooks {
	return &tn.Hooks{
		BeforeLLM:  b.beforeLLM,
		AfterLLM:   b.afterLLM,
		BeforeTool: b.beforeTool,
		AfterTool:  b.afterTool,
	}
}

func (b *Bridge) beforeLLM(ctx context.Context, ev tn.BeforeLLMEvent) (*tn.LLMOverride, error) {
	_, span := b.tracer.Start(ctx, "llm.call", trace.WithAttributes(
		attribute.String("llm.model", ev.Model),
		attribute.Int("llm.turn", ev.Turn),
	))
	b.mu.Lock()
	b.llmSpans[ev.Turn] = span
	b.mu.Unlock()
	return nil, nil
}

func (b *Bridge) afterLLM(_ context.Context, ev tn.AfterLLMEvent) error {
	b.mu.Lock()
	span, ok := b.llmSpans[ev.Turn]
	delete(b.llmSpans, ev.Turn)
	b.mu.Unlock()
	if !ok {
		return nil // unpaired AfterLLM — nothing to close
	}
	if p, c, found := usageOf(ev.Response); found {
		span.SetAttributes(
			attribute.Int("llm.prompt_tokens", p),
			attribute.Int("llm.completion_tokens", c),
		)
	}
	span.SetStatus(codes.Ok, "")
	span.End()
	return nil
}

func (b *Bridge) beforeTool(ctx context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
	_, span := b.tracer.Start(ctx, "tool.call", trace.WithAttributes(
		attribute.String("tool.name", ev.Name),
		attribute.String("tool.call_id", ev.ID),
	))
	b.mu.Lock()
	b.toolSpans[ev.ID] = activeTool{span: span, start: time.Now()}
	b.mu.Unlock()
	return nil, nil
}

func (b *Bridge) afterTool(_ context.Context, ev tn.AfterToolEvent) (*tn.ToolOverride, error) {
	b.mu.Lock()
	at, ok := b.toolSpans[ev.ID]
	delete(b.toolSpans, ev.ID)
	b.mu.Unlock()
	if !ok {
		return nil, nil
	}
	at.span.SetAttributes(attribute.Int64("tool.duration_ms", time.Since(at.start).Milliseconds()))
	if ev.Result.IsError {
		at.span.SetStatus(codes.Error, ev.Result.Output)
	} else {
		at.span.SetStatus(codes.Ok, "")
	}
	at.span.End()
	return nil, nil
}

// usageOf pulls prompt/completion token counts out of the raw decoded provider
// payload carried by AfterLLMEvent.Response (OpenAI shape: usage.prompt_tokens
// / usage.completion_tokens as JSON numbers → float64).
func usageOf(resp map[string]any) (prompt, completion int, found bool) {
	u, ok := resp["usage"].(map[string]any)
	if !ok {
		return 0, 0, false
	}
	p, pok := u["prompt_tokens"].(float64)
	c, cok := u["completion_tokens"].(float64)
	if !pok && !cok {
		return 0, 0, false
	}
	return int(p), int(c), true
}
