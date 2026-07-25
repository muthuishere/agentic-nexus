// Package workflow is the platform's durable workflow layer (ADR 0001 decision
// 6): a workflow is a FILE, authored either declaratively (`workflow.yaml`) or
// in JavaScript (`workflow.js`, goja). Both tiers compile to the one Graph in
// this file, and the engine executes only a Graph — so durability, resume, and
// verification are implemented exactly once (design D1).
package workflow

import (
	"fmt"
	"strings"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
)

// StepKind is what a step actually does.
type StepKind string

const (
	// KindAgent runs one agent turn: `uses: agent:<name>`.
	KindAgent StepKind = "agent"
	// KindTool calls a platform tool: `uses: tool:<name>`.
	KindTool StepKind = "tool"
	// KindHTTP calls an HTTP endpoint: `uses: http`.
	KindHTTP StepKind = "http"
	// KindFile reads a file from inside the project: `uses: file`.
	KindFile StepKind = "file"
	// KindWorkflow runs another workflow: `uses: workflow:<name>`.
	KindWorkflow StepKind = "workflow"
)

// FailurePolicy is what the engine does when a step fails.
type FailurePolicy string

const (
	// PolicyFail aborts the run (default).
	PolicyFail FailurePolicy = "fail"
	// PolicyContinue records the failure and proceeds to the next node.
	PolicyContinue FailurePolicy = "continue"
	// PolicyRetry retries up to Retries times before applying PolicyFail.
	PolicyRetry FailurePolicy = "retry"
)

// StepDef is a runnable unit: what it uses, its input mapping, its failure
// policy, and optionally the grounding verifier applied to its output.
type StepDef struct {
	Uses    string              `yaml:"uses"`
	With    map[string]any      `yaml:"with,omitempty"`
	OnError FailurePolicy       `yaml:"on_error,omitempty"`
	Retries int                 `yaml:"retries,omitempty"`
	Verify  manifest.VerifyMode `yaml:"verify,omitempty"`
}

// Kind splits Uses into its kind and target ("agent:support" → agent, support).
func (s StepDef) Kind() (StepKind, string) {
	kind, target, found := strings.Cut(s.Uses, ":")
	if !found {
		return StepKind(kind), ""
	}
	return StepKind(kind), target
}

// Cond is the one condition kind: a resolved ref compared to a literal.
type Cond struct {
	Ref    string `yaml:"ref"`
	Equals string `yaml:"equals"`
}

// BranchCase is one arm of a branch node.
type BranchCase struct {
	If   Cond   `yaml:"if"`
	Then string `yaml:"then"`
}

// Foreach fans a defined step out over a resolved list.
type Foreach struct {
	Items string `yaml:"items"`
	Step  string `yaml:"step"`
}

// FlowNode is one entry in the sequential flow; exactly one kind is set.
type FlowNode struct {
	ID       string              `yaml:"id,omitempty"`
	Uses     string              `yaml:"uses,omitempty"`
	With     map[string]any      `yaml:"with,omitempty"`
	OnError  FailurePolicy       `yaml:"on_error,omitempty"`
	Retries  int                 `yaml:"retries,omitempty"`
	Verify   manifest.VerifyMode `yaml:"verify,omitempty"`
	Wait     string              `yaml:"wait,omitempty"`
	Parallel []string            `yaml:"parallel,omitempty"`
	Branch   []BranchCase        `yaml:"branch,omitempty"`
	Foreach  *Foreach            `yaml:"foreach,omitempty"`
}

// Step returns the inline step definition carried by this node.
func (n FlowNode) Step() StepDef {
	return StepDef{Uses: n.Uses, With: n.With, OnError: n.OnError, Retries: n.Retries, Verify: n.Verify}
}

// Graph is the single internal representation both authoring tiers produce.
type Graph struct {
	Name string             `yaml:"name"`
	Defs map[string]StepDef `yaml:"defs,omitempty"`
	Flow []FlowNode         `yaml:"flow"`
}

// validKind reports whether uses names a supported step kind.
func validKind(uses string) error {
	kind, target, found := strings.Cut(uses, ":")
	switch StepKind(kind) {
	case KindHTTP, KindFile:
		if found {
			return fmt.Errorf("uses %q: %s takes no target", uses, kind)
		}
		return nil
	case KindAgent, KindTool, KindWorkflow:
		if !found || target == "" {
			return fmt.Errorf("uses %q: %s needs a target (%s:<name>)", uses, kind, kind)
		}
		return nil
	default:
		return fmt.Errorf("uses %q: unknown step kind (want agent:<name>, tool:<name>, workflow:<name>, http or file)", uses)
	}
}

func validPolicy(p FailurePolicy, retries int) error {
	switch p {
	case "", PolicyFail, PolicyContinue:
		if retries != 0 {
			return fmt.Errorf("retries set without on_error: retry")
		}
		return nil
	case PolicyRetry:
		if retries < 1 {
			return fmt.Errorf("on_error: retry needs retries >= 1")
		}
		return nil
	default:
		return fmt.Errorf("unknown on_error %q (want fail, continue or retry)", p)
	}
}

func validVerify(m manifest.VerifyMode) error {
	switch m {
	case "", manifest.VerifyOff, manifest.VerifyAnnotate, manifest.VerifyRefuse:
		return nil
	default:
		return fmt.Errorf("unknown verify %q (want off, annotate or refuse)", m)
	}
}

func validateStep(where string, s StepDef, g *Graph) error {
	if err := validKind(s.Uses); err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	if err := validPolicy(s.OnError, s.Retries); err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	if err := validVerify(s.Verify); err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	// A workflow that runs itself is the one cycle this model can express.
	if kind, target := s.Kind(); kind == KindWorkflow && target == g.Name {
		return fmt.Errorf("%s: workflow %q runs itself (cycle)", where, g.Name)
	}
	return nil
}

// Validate checks structural integrity of a graph from ANY authoring tier: one
// kind per node, unique ids, every referenced def defined, no self-recursion.
func Validate(g *Graph) error {
	if g.Name == "" {
		return fmt.Errorf("workflow name is required")
	}
	if len(g.Flow) == 0 {
		return fmt.Errorf("workflow %q has no flow", g.Name)
	}
	for id, def := range g.Defs {
		if id == "" {
			return fmt.Errorf("defs contains an empty step id")
		}
		if err := validateStep("defs."+id, def, g); err != nil {
			return err
		}
	}

	seen := map[string]bool{}
	claim := func(where, id string) error {
		if id == "" {
			return fmt.Errorf("%s: needs an id", where)
		}
		if seen[id] {
			return fmt.Errorf("duplicate step id %q", id)
		}
		seen[id] = true
		return nil
	}
	defRef := func(where, id string) error {
		if _, ok := g.Defs[id]; !ok {
			return fmt.Errorf("%s references undefined step %q", where, id)
		}
		return nil
	}

	for i, n := range g.Flow {
		where := fmt.Sprintf("flow[%d]", i)
		kinds := 0
		for _, set := range []bool{n.Uses != "", n.Wait != "", len(n.Parallel) > 0, len(n.Branch) > 0, n.Foreach != nil} {
			if set {
				kinds++
			}
		}
		if kinds != 1 {
			return fmt.Errorf("%s: exactly one of uses/wait/parallel/branch/foreach required", where)
		}
		switch {
		case n.Uses != "":
			if err := claim(where, n.ID); err != nil {
				return err
			}
			if err := validateStep(where, n.Step(), g); err != nil {
				return err
			}
		case n.Wait != "":
			if err := claim(where, n.ID); err != nil {
				return err
			}
		case len(n.Parallel) > 0:
			for _, id := range n.Parallel {
				if err := defRef(where+" parallel", id); err != nil {
					return err
				}
			}
		case len(n.Branch) > 0:
			for _, c := range n.Branch {
				if c.If.Ref == "" {
					return fmt.Errorf("%s branch: case needs an if.ref", where)
				}
				if err := defRef(where+" branch", c.Then); err != nil {
					return err
				}
			}
		case n.Foreach != nil:
			if n.Foreach.Items == "" {
				return fmt.Errorf("%s foreach: items is required", where)
			}
			if err := defRef(where+" foreach", n.Foreach.Step); err != nil {
				return err
			}
		}
	}
	return nil
}
