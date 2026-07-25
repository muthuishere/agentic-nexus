package workflow

import (
	"fmt"

	"github.com/dop251/goja"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
)

// CompileJS evaluates a `workflow.js` script in a sandboxed goja VM and returns
// the compiled Graph (S9 ported). The VM is fresh, has NOTHING injected but the
// builder, and is discarded before the run begins: goja exposes no fs, net, or
// process bindings of its own, so the sandbox holds by construction and the
// interpreter never touches a hot path (design D1).
//
// Builder API — chainable, and deliberately isomorphic to the yaml tier:
//
//	workflow("review")
//	  .step("fetch", "http", {url: "https://…"})
//	  .then("triage", "agent:triage", {prompt: "${steps.fetch.output.body}"})
//	  .def("a", "agent:a", {}).def("b", "agent:b", {})
//	  .parallel("a", "b")
//	  .branch({ref: "steps.triage.output.kind", equals: "bug", then: "a"})
//	  .foreach("steps.fetch.output.items", "a")
//	  .wait("gate", "approval")
//
// Optional per-step options (4th argument to step/then/def): {on_error, retries,
// verify} — the same keys the yaml tier uses.
func CompileJS(src []byte, defaultName string) (*Graph, error) {
	vm := goja.New()
	var g *Graph

	builder := vm.NewObject()
	set := func(name string, fn any) error { return builder.Set(name, fn) }

	opts := func(o map[string]any) (FailurePolicy, int, manifest.VerifyMode) {
		if o == nil {
			return "", 0, ""
		}
		retries := 0
		if r, ok := o["retries"]; ok {
			retries = int(toFloat(r))
		}
		return FailurePolicy(str(o["on_error"])), retries, manifest.VerifyMode(str(o["verify"]))
	}

	addStep := func(id, uses string, with map[string]any, o map[string]any) goja.Value {
		policy, retries, verify := opts(o)
		g.Flow = append(g.Flow, FlowNode{ID: id, Uses: uses, With: with, OnError: policy, Retries: retries, Verify: verify})
		return builder
	}

	fns := map[string]any{
		"step": addStep,
		"then": addStep, // alias: reads naturally after the first step
		"def": func(id, uses string, with map[string]any, o map[string]any) goja.Value {
			policy, retries, verify := opts(o)
			g.Defs[id] = StepDef{Uses: uses, With: with, OnError: policy, Retries: retries, Verify: verify}
			return builder
		},
		"parallel": func(ids ...string) goja.Value {
			g.Flow = append(g.Flow, FlowNode{Parallel: ids})
			return builder
		},
		"branch": func(cases ...map[string]any) goja.Value {
			node := FlowNode{}
			for _, c := range cases {
				node.Branch = append(node.Branch, BranchCase{
					If:   Cond{Ref: str(c["ref"]), Equals: str(c["equals"])},
					Then: str(c["then"]),
				})
			}
			g.Flow = append(g.Flow, node)
			return builder
		},
		"foreach": func(items, step string) goja.Value {
			g.Flow = append(g.Flow, FlowNode{Foreach: &Foreach{Items: items, Step: step}})
			return builder
		},
		"wait": func(id, event string) goja.Value {
			g.Flow = append(g.Flow, FlowNode{ID: id, Wait: event})
			return builder
		},
	}
	for name, fn := range fns {
		if err := set(name, fn); err != nil {
			return nil, fmt.Errorf("wire builder.%s: %w", name, err)
		}
	}

	if err := vm.Set("workflow", func(name string) goja.Value {
		if name == "" {
			name = defaultName
		}
		g = &Graph{Name: name, Defs: map[string]StepDef{}}
		return builder
	}); err != nil {
		return nil, err
	}

	if _, err := vm.RunString(string(src)); err != nil {
		return nil, fmt.Errorf("eval workflow.js: %w", err)
	}
	if g == nil {
		return nil, fmt.Errorf("workflow.js never called workflow(name)")
	}
	if err := Validate(g); err != nil {
		return nil, err
	}
	return g, nil
}

func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func toFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int64:
		return float64(t)
	case int:
		return float64(t)
	default:
		return 0
	}
}
