package selfext

import (
	"fmt"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/runtime"
)

// Tools returns the mutation tools this session's agent is allowed to use.
// The gate is the manifest's `manage:` list: an agent with no `manage:` key
// gets NO mutation tools at all (M1 design D8). There is deliberately no tool
// here that reads or writes a verifier verdict — verification stays outside the
// agent's loop.
func (s *Session) Tools() []runtime.Tool {
	var out []runtime.Tool
	if s.manifest.Manages(manifest.ManageAgents) {
		out = append(out, s.agentCreateTool(), s.agentEditTool())
	}
	if s.manifest.Manages(manifest.ManageSkills) {
		out = append(out, s.skillWriteTool())
	}
	if s.manifest.Manages(manifest.ManageWiki) {
		out = append(out, s.wikiWriteTool())
	}
	return out
}

func (s *Session) agentCreateTool() runtime.Tool {
	return runtime.Tool{
		Name:        "agent_create",
		Description: "Create a NEW agent folder with its agent.yaml. The manifest is parsed and compiled in a temporary overlay first: if it is not valid nothing is written and you get the error back to fix. Fails if the agent already exists (use agent_edit).",
		InputSchema: runtime.ObjectSchema(map[string]any{
			"name":     map[string]any{"type": "string", "description": "agent folder name (letters, digits, dot, dash, underscore)"},
			"manifest": map[string]any{"type": "string", "description": "full agent.yaml content"},
		}, []string{"name", "manifest"}),
		Execute: func(args map[string]any, _ *runtime.ToolContext) (runtime.ToolResult, error) {
			return s.writeAgentManifest("agent_create", args, false), nil
		},
	}
}

func (s *Session) agentEditTool() runtime.Tool {
	return runtime.Tool{
		Name:        "agent_edit",
		Description: "Replace an EXISTING agent's agent.yaml. The new manifest is parsed and compiled in a temporary overlay first: an invalid manifest changes nothing and the error comes back to you.",
		InputSchema: runtime.ObjectSchema(map[string]any{
			"name":     map[string]any{"type": "string", "description": "existing agent folder name"},
			"manifest": map[string]any{"type": "string", "description": "full replacement agent.yaml content"},
		}, []string{"name", "manifest"}),
		Execute: func(args map[string]any, _ *runtime.ToolContext) (runtime.ToolResult, error) {
			return s.writeAgentManifest("agent_edit", args, true), nil
		},
	}
}

func (s *Session) skillWriteTool() runtime.Tool {
	return runtime.Tool{
		Name:        "skill_write",
		Description: "Write a skill file under an agent's skills/ folder (for example greet/SKILL.md). Defaults to your own agent folder. The whole folder is recompiled in a temporary overlay first; if it stops compiling nothing is written.",
		InputSchema: runtime.ObjectSchema(map[string]any{
			"agent":   map[string]any{"type": "string", "description": "target agent folder (optional; defaults to you)"},
			"path":    map[string]any{"type": "string", "description": "path under skills/, e.g. greet/SKILL.md"},
			"content": map[string]any{"type": "string", "description": "full file content"},
		}, []string{"path", "content"}),
		Execute: func(args map[string]any, _ *runtime.ToolContext) (runtime.ToolResult, error) {
			return s.writeSkill(args), nil
		},
	}
}

func (s *Session) wikiWriteTool() runtime.Tool {
	return runtime.Tool{
		Name:        "wiki_write",
		Description: "Write a wiki file (markdown/text/yaml/json) under the project's wiki tree.",
		InputSchema: runtime.ObjectSchema(map[string]any{
			"path":    map[string]any{"type": "string", "description": "path under the wiki tree, e.g. notes/how-we-work.md"},
			"content": map[string]any{"type": "string", "description": "full file content"},
		}, []string{"path", "content"}),
		Execute: func(args map[string]any, _ *runtime.ToolContext) (runtime.ToolResult, error) {
			return s.writeWiki(args), nil
		},
	}
}

// --- tool bodies ------------------------------------------------------------

// The tool bodies are thin renderers over the shared pipeline in api.go: the
// tool surface and the HTTP write routes must not be able to drift apart in what
// they validate or refuse.

func (s *Session) writeAgentManifest(kind string, args map[string]any, mustExist bool) runtime.ToolResult {
	name, _ := args["name"].(string)
	content, _ := args["manifest"].(string)
	mut, err := s.writeAgent(kind, name, content, mustExist)
	if ReasonOf(err) == ReasonExists {
		// The tool surface says which tool to reach for instead.
		return runtime.ErrorResult(fmt.Sprintf("%s: agent %q already exists; use agent_edit to change it", kind, name))
	}
	return s.render(kind, mut, err)
}

func (s *Session) writeSkill(args map[string]any) runtime.ToolResult {
	const kind = "skill_write"
	target, _ := args["agent"].(string)
	rel, _ := args["path"].(string)
	content, _ := args["content"].(string)
	mut, err := s.WriteSkill(target, rel, content)
	return s.render(kind, mut, err)
}

func (s *Session) writeWiki(args map[string]any) runtime.ToolResult {
	const kind = "wiki_write"
	rel, _ := args["path"].(string)
	content, _ := args["content"].(string)
	mut, err := s.WriteWiki(rel, content)
	return s.render(kind, mut, err)
}

// render turns a pipeline outcome into a tool result for the calling agent: the
// error text on failure (so it can self-correct), the recorded mutation on
// success.
func (s *Session) render(kind string, mut Mutation, err error) runtime.ToolResult {
	if err != nil && mut.Path == "" {
		return runtime.ErrorResult(kind + ": " + err.Error())
	}
	msg := fmt.Sprintf("%s applied: %s (run %s)", kind, mut.Path, mut.RunID)
	if mut.Commit != "" {
		msg += fmt.Sprintf("\ncommitted as %s", mut.Commit)
	} else if err != nil {
		msg += fmt.Sprintf("\napplied but not committed: %v", err)
	} else {
		msg += "\nnot a git project: applied without a commit"
	}
	return runtime.TextResult(msg + "\n\n" + mut.Diff)
}
