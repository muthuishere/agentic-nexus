// Package kernel is spike S8: a minimal durable workflow engine.
//
// A workflow is a named sequential flow of nodes. Each node is exactly one of:
//   - a step (id + uses + with) — run a registered Go func,
//   - parallel: [ids]          — run def'd steps concurrently,
//   - branch: [{if, then}]     — run the first def'd step whose condition matches,
//   - foreach: {items, step}   — run a def'd step once per item,
//   - wait (id + wait: event)  — park the run until ResumeEvent supplies a payload.
//
// Steps referenced by control nodes (parallel/branch/foreach) live in defs.
// Input mapping uses ${steps.X.output.field} refs (and ${item} inside foreach).
package kernel

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// StepDef is a runnable unit: a registered func name plus its input mapping.
type StepDef struct {
	Uses string         `yaml:"uses"`
	With map[string]any `yaml:"with,omitempty"`
}

// Cond is the spike's one condition kind: resolved ref equals a literal.
type Cond struct {
	Ref    string `yaml:"ref"`
	Equals string `yaml:"equals"`
}

// BranchCase is one arm of a branch node.
type BranchCase struct {
	If   Cond   `yaml:"if"`
	Then string `yaml:"then"`
}

// Foreach fans a def'd step out over a resolved list.
type Foreach struct {
	Items string `yaml:"items"`
	Step  string `yaml:"step"`
}

// FlowNode is one entry in the sequential flow. Exactly one kind is set.
type FlowNode struct {
	ID       string         `yaml:"id,omitempty"`
	Uses     string         `yaml:"uses,omitempty"`
	With     map[string]any `yaml:"with,omitempty"`
	Wait     string         `yaml:"wait,omitempty"`
	Parallel []string       `yaml:"parallel,omitempty"`
	Branch   []BranchCase   `yaml:"branch,omitempty"`
	Foreach  *Foreach       `yaml:"foreach,omitempty"`
}

// Graph is the one internal step graph both authoring tiers compile to.
type Graph struct {
	Name string             `yaml:"name"`
	Defs map[string]StepDef `yaml:"defs,omitempty"`
	Flow []FlowNode         `yaml:"flow"`
}

// CompileYAML parses and validates a workflow.yaml into the internal graph.
func CompileYAML(src []byte) (*Graph, error) {
	var g Graph
	if err := yaml.Unmarshal(src, &g); err != nil {
		return nil, fmt.Errorf("parse yaml: %w", err)
	}
	if err := Validate(&g); err != nil {
		return nil, err
	}
	return &g, nil
}

// Validate checks structural integrity of a graph (from any authoring tier).
func Validate(g *Graph) error {
	if g.Name == "" {
		return fmt.Errorf("workflow name is required")
	}
	if len(g.Flow) == 0 {
		return fmt.Errorf("workflow %q has no flow", g.Name)
	}
	seen := map[string]bool{}
	defRef := func(where, id string) error {
		if _, ok := g.Defs[id]; !ok {
			return fmt.Errorf("%s references undefined step %q", where, id)
		}
		return nil
	}
	for i, n := range g.Flow {
		kinds := 0
		if n.Uses != "" {
			kinds++
		}
		if n.Wait != "" {
			kinds++
		}
		if len(n.Parallel) > 0 {
			kinds++
		}
		if len(n.Branch) > 0 {
			kinds++
		}
		if n.Foreach != nil {
			kinds++
		}
		if kinds != 1 {
			return fmt.Errorf("flow[%d]: exactly one of uses/wait/parallel/branch/foreach required", i)
		}
		switch {
		case n.Uses != "":
			if n.ID == "" {
				return fmt.Errorf("flow[%d]: step needs an id", i)
			}
			if seen[n.ID] {
				return fmt.Errorf("duplicate step id %q", n.ID)
			}
			seen[n.ID] = true
		case n.Wait != "":
			if n.ID == "" {
				return fmt.Errorf("flow[%d]: wait node needs an id", i)
			}
			if seen[n.ID] {
				return fmt.Errorf("duplicate step id %q", n.ID)
			}
			seen[n.ID] = true
		case len(n.Parallel) > 0:
			for _, id := range n.Parallel {
				if err := defRef(fmt.Sprintf("flow[%d] parallel", i), id); err != nil {
					return err
				}
			}
		case len(n.Branch) > 0:
			for _, c := range n.Branch {
				if err := defRef(fmt.Sprintf("flow[%d] branch", i), c.Then); err != nil {
					return err
				}
			}
		case n.Foreach != nil:
			if err := defRef(fmt.Sprintf("flow[%d] foreach", i), n.Foreach.Step); err != nil {
				return err
			}
		}
	}
	return nil
}
