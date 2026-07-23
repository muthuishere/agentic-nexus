package s4gatehook

import (
	"context"
	"strings"

	"github.com/muthuishere/citenexus/golang/result"
)

// AfterLLMEvent mirrors toolnexus/golang client.go:204 exactly (field-for-field)
// so the hook below is drop-in shape-compatible with toolnexus
// Hooks.AfterLLM: func(ctx context.Context, ev AfterLLMEvent) error
// (client.go:184). We deliberately do NOT import toolnexus — the spike proves
// shape compatibility only.
//
// SHAPE-COMPATIBILITY FINDINGS (the point of the spike):
//  1. The gate itself is trivially usable from this signature — it needs only
//     the answer text and the evidence strings, both available (answer from
//     ev.Response, evidence via closure/context).
//  2. BUT toolnexus AfterLLM is observe-only: it returns just error, with no
//     override struct (contrast BeforeLLM's *LLMOverride and Before/AfterTool's
//     *ToolOverride). Worse, the engine builds a FRESH map per hook call
//     (decodeResponse(raw) at client.go:874/1135) and keeps working from raw
//     bytes, so in-place mutation of ev.Response is discarded. Annotate/replace
//     therefore does NOT reach the conversation in real toolnexus today —
//     upstream needs an *AfterLLMOverride return (or the gate must sit at a
//     different seam, e.g. wrapping Run's final answer).
//  3. Streaming paths pass Response={"streamed": true} (client.go:1483/1738) —
//     no answer text at all; the gate cannot run there without a buffer seam.
//
// The hook below performs the pass/annotate/refuse logic against this local
// shape by mutating ev.Response in place, which works here (and would be the
// natural semantics for an AfterLLMOverride upstream).
type AfterLLMEvent struct {
	Response map[string]any
	Model    string
	Turn     int
}

// AfterLLMHook matches toolnexus Hooks.AfterLLM's signature (client.go:184).
type AfterLLMHook func(ctx context.Context, ev AfterLLMEvent) error

// GateHook returns an AfterLLM-shaped hook that checks the model's answer
// against the given evidence: pass through when every claim is supported,
// annotate with unsupported-claim flags when some are not, and replace the
// answer with the citenexus pinned refusal when no evidence is relevant at all.
func GateHook(evidence []string) AfterLLMHook {
	return func(ctx context.Context, ev AfterLLMEvent) error {
		answer, ok := extractContent(ev.Response)
		if !ok || strings.TrimSpace(answer) == "" {
			return nil // nothing to verify (e.g. tool-call turn, streamed stub)
		}
		if !hasRelevantEvidence(answer, evidence) {
			setContent(ev.Response, result.RefusalAnswer)
			return nil
		}
		v := Verify(answer, evidence)
		if v.Supported {
			return nil
		}
		var flagged []string
		for _, c := range v.Claims {
			if !c.Supported {
				flagged = append(flagged, c.Text)
			}
		}
		setContent(ev.Response, answer+"\n\n[unsupported claims: "+strings.Join(flagged, " | ")+"]")
		return nil
	}
}

// extractContent pulls the assistant text from an OpenAI-dialect response map
// (choices[0].message.content), falling back to a flat "content" key.
func extractContent(resp map[string]any) (string, bool) {
	if msg, ok := firstChoiceMessage(resp); ok {
		if s, ok := msg["content"].(string); ok {
			return s, true
		}
		return "", false
	}
	s, ok := resp["content"].(string)
	return s, ok
}

// setContent writes text back into the same slot extractContent read from.
// Works via map reference semantics on this local event shape; in real
// toolnexus the engine discards this map (see findings above).
func setContent(resp map[string]any, text string) {
	if msg, ok := firstChoiceMessage(resp); ok {
		msg["content"] = text
		return
	}
	resp["content"] = text
}

func firstChoiceMessage(resp map[string]any) (map[string]any, bool) {
	choices, ok := resp["choices"].([]any)
	if !ok || len(choices) == 0 {
		return nil, false
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		return nil, false
	}
	msg, ok := choice["message"].(map[string]any)
	return msg, ok
}
