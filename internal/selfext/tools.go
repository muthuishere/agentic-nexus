package selfext

import (
	"fmt"
	"os"
	"path"
	"path/filepath"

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

func (s *Session) writeAgentManifest(kind string, args map[string]any, mustExist bool) runtime.ToolResult {
	name, _ := args["name"].(string)
	content, _ := args["manifest"].(string)
	if err := safeSegment("agent", name); err != nil {
		return runtime.ErrorResult(kind + ": " + err.Error())
	}
	if content == "" {
		return runtime.ErrorResult(kind + ": manifest is required")
	}
	agentDir := filepath.Join(s.mgr.agentsRoot, name)
	dest, err := resolveInTree(s.mgr.agentsRoot, path.Join(name, "agent.yaml"))
	if err != nil {
		return runtime.ErrorResult(kind + ": " + err.Error())
	}
	if err := checkTextContent("agent.yaml", []byte(content)); err != nil {
		return runtime.ErrorResult(kind + ": " + err.Error())
	}
	_, statErr := os.Stat(dest)
	switch {
	case mustExist && statErr != nil:
		return runtime.ErrorResult(fmt.Sprintf("%s: agent %q not found under the agents tree", kind, name))
	case !mustExist && statErr == nil:
		return runtime.ErrorResult(fmt.Sprintf("%s: agent %q already exists; use agent_edit to change it", kind, name))
	}
	return s.result(kind, write{
		kind: kind, dest: dest, content: []byte(content),
		agentDir: agentDir, overlayRel: "agent.yaml", agentName: name,
	})
}

func (s *Session) writeSkill(args map[string]any) runtime.ToolResult {
	const kind = "skill_write"
	target, _ := args["agent"].(string)
	if target == "" {
		target = s.manifest.Name
	}
	rel, _ := args["path"].(string)
	content, _ := args["content"].(string)
	if err := safeSegment("agent", target); err != nil {
		return runtime.ErrorResult(kind + ": " + err.Error())
	}
	agentDir := filepath.Join(s.mgr.agentsRoot, target)
	if _, err := os.Stat(filepath.Join(agentDir, "agent.yaml")); err != nil {
		return runtime.ErrorResult(fmt.Sprintf("%s: agent %q not found under the agents tree", kind, target))
	}
	if err := validateRelPath(rel); err != nil {
		return runtime.ErrorResult(kind + ": " + err.Error())
	}
	overlayRel := path.Join("skills", filepath.ToSlash(filepath.Clean(rel)))
	dest, err := resolveInTree(s.mgr.agentsRoot, path.Join(target, overlayRel))
	if err != nil {
		return runtime.ErrorResult(kind + ": " + err.Error())
	}
	if err := checkTextContent(rel, []byte(content)); err != nil {
		return runtime.ErrorResult(kind + ": " + err.Error())
	}
	return s.result(kind, write{
		kind: kind, dest: dest, content: []byte(content),
		agentDir: agentDir, overlayRel: overlayRel, agentName: target,
	})
}

func (s *Session) writeWiki(args map[string]any) runtime.ToolResult {
	const kind = "wiki_write"
	rel, _ := args["path"].(string)
	content, _ := args["content"].(string)
	if err := validateRelPath(rel); err != nil {
		return runtime.ErrorResult(kind + ": " + err.Error())
	}
	dest, err := resolveInTree(s.mgr.wikiRoot, rel)
	if err != nil {
		return runtime.ErrorResult(kind + ": " + err.Error())
	}
	if err := checkTextContent(rel, []byte(content)); err != nil {
		return runtime.ErrorResult(kind + ": " + err.Error())
	}
	return s.result(kind, write{kind: kind, dest: dest, content: []byte(content)})
}

// result runs the pipeline and renders the outcome for the calling agent: the
// error text on failure (so it can self-correct), the recorded mutation on
// success.
func (s *Session) result(kind string, w write) runtime.ToolResult {
	mut, err := s.apply(w)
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
