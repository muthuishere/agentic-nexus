// Package gojawf is spike S9: the JS authoring tier for workflows.
//
// A workflow.js script is evaluated in a sandboxed goja runtime — a fresh VM
// with NOTHING injected except the `workflow` builder function (goja itself
// exposes no fs/net/process, so the sandbox holds by construction). The
// builder compiles the script to the SAME internal graph (kernel.Graph) that
// S8's yaml compiler produces, so one engine runs both tiers.
//
// Builder API (Mastra-style chain):
//
//	workflow("review")
//	  .step("fetch", "fetchFn", {url: "..."})            // sequential step
//	  .then("classify", "classifyFn", {text: "${steps.fetch.output.body}"})
//	  .def("a", "fnA", {...}).def("b", "fnB", {...})     // defs for control nodes
//	  .parallel("a", "b")
//	  .branch({ref: "${steps.classify.output.kind}", equals: "big", then: "notify"})
//	  .foreach("${steps.fetch.output.items}", "proc")
//	  .wait("gate", "approval")
package gojawf

import (
	"fmt"
	"time"

	"github.com/dop251/goja"
	kernel "github.com/muthuishere/agentic-nexus/spikes/s8-workflow-kernel"
)

// CompileJS evaluates a workflow.js script in a sandboxed goja VM and returns
// the compiled internal graph plus the total eval time (VM construction +
// script evaluation + validation).
func CompileJS(script string) (*kernel.Graph, time.Duration, error) {
	start := time.Now()
	vm := goja.New()

	var g *kernel.Graph
	builder := vm.NewObject()
	mustSet := func(name string, fn any) {
		if err := builder.Set(name, fn); err != nil {
			panic(fmt.Sprintf("set builder.%s: %v", name, err))
		}
	}

	addStep := func(id, uses string, with map[string]any) goja.Value {
		g.Flow = append(g.Flow, kernel.FlowNode{ID: id, Uses: uses, With: with})
		return builder
	}
	mustSet("step", addStep)
	mustSet("then", addStep) // alias: reads naturally after the first step
	mustSet("def", func(id, uses string, with map[string]any) goja.Value {
		g.Defs[id] = kernel.StepDef{Uses: uses, With: with}
		return builder
	})
	mustSet("parallel", func(ids ...string) goja.Value {
		g.Flow = append(g.Flow, kernel.FlowNode{Parallel: ids})
		return builder
	})
	mustSet("branch", func(cases ...map[string]any) goja.Value {
		node := kernel.FlowNode{}
		for _, c := range cases {
			node.Branch = append(node.Branch, kernel.BranchCase{
				If: kernel.Cond{
					Ref:    str(c["ref"]),
					Equals: str(c["equals"]),
				},
				Then: str(c["then"]),
			})
		}
		g.Flow = append(g.Flow, node)
		return builder
	})
	mustSet("foreach", func(items, step string) goja.Value {
		g.Flow = append(g.Flow, kernel.FlowNode{Foreach: &kernel.Foreach{Items: items, Step: step}})
		return builder
	})
	mustSet("wait", func(id, event string) goja.Value {
		g.Flow = append(g.Flow, kernel.FlowNode{ID: id, Wait: event})
		return builder
	})

	if err := vm.Set("workflow", func(name string) goja.Value {
		g = &kernel.Graph{Name: name, Defs: map[string]kernel.StepDef{}}
		return builder
	}); err != nil {
		return nil, 0, err
	}

	if _, err := vm.RunString(script); err != nil {
		return nil, time.Since(start), fmt.Errorf("eval workflow.js: %w", err)
	}
	if g == nil {
		return nil, time.Since(start), fmt.Errorf("script never called workflow(name)")
	}
	if err := kernel.Validate(g); err != nil {
		return nil, time.Since(start), err
	}
	return g, time.Since(start), nil
}

func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
