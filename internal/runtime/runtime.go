// Package runtime is the platform's SINGLE toolnexus choke point (ADR 0001
// consequences): every toolnexus symbol the platform touches lives here, so a
// pre-1.0 upstream change has exactly one place to land.
//
// It compiles a validated manifest (internal/manifest) into a runnable
// toolnexus agent: agents.ComposeSoul for the persona (the shipped §7E
// composer — never reimplemented), agents.New for construction, and a
// toolkit built from the folder's skills/ plus platform-injected tools.
package runtime

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/agents"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
)

// Tool aliases the toolnexus tool type for platform packages that inject
// tools (grounding, scheduler) without importing toolnexus themselves.
type Tool = tn.Tool

// ToolResult aliases the toolnexus tool result.
type ToolResult = tn.ToolResult

// ToolContext aliases the toolnexus tool context.
type ToolContext = tn.ToolContext

// ConversationStore aliases the toolnexus conversation seam so the store
// package's implementation can be passed through without a toolnexus import
// on the caller side.
type ConversationStore = tn.ConversationStore

// Compiled is a folder compiled into a runnable agent plus the wiring facts
// the platform needs (provider is runtime- not Spec-level — S2 friction #1).
type Compiled struct {
	Agent     *agents.Agent
	Manifest  *manifest.Manifest
	SoulFiles []string

	toolkit *tn.Toolkit // nil when the folder has no skills
	tools   []tn.Tool   // the agent's full tool set, in Spec order
}

// Compile builds a toolnexus agent from a validated manifest. extraTools are
// platform-injected tools (grounding adapters, the cron tool); when the
// folder has a skills/ directory its SKILL.md skills load verbatim through
// the toolnexus skill source.
func Compile(ctx context.Context, m *manifest.Manifest, extraTools []Tool) (*Compiled, error) {
	soul, found := agents.ComposeSoul(m.Dir)

	var tools []tn.Tool
	var tk *tn.Toolkit
	skillsDir := filepath.Join(m.Dir, "skills")
	if fi, err := os.Stat(skillsDir); err == nil && fi.IsDir() {
		var err error
		tk, err = tn.CreateToolkit(ctx, tn.Options{
			SkillsDir: []string{skillsDir},
			Builtins:  false,
		})
		if err != nil {
			return nil, fmt.Errorf("load skills from %s: %w", skillsDir, err)
		}
		tools = append(tools, tk.Tools()...)
	}
	tools = append(tools, extraTools...)

	spec := agents.Spec{
		Does:  m.Does,
		Soul:  soul,
		Model: m.Model.Name,
		Tools: tools,
	}
	if m.Budget.MaxTurns > 0 {
		spec.Budget = &agents.Budget{MaxTurns: m.Budget.MaxTurns}
	}
	return &Compiled{
		Agent:     agents.New(m.Name, spec),
		Manifest:  m,
		SoulFiles: found,
		toolkit:   tk,
		tools:     tools,
	}, nil
}

// Tools returns the agent's tool set. Workflow `tool:` steps address a tool
// through the agent whose toolkit holds it, so the tool runs with that agent's
// scoping (an agent's cron tools manage that agent's schedules, never another's).
func (c *Compiled) Tools() []Tool {
	return append([]Tool(nil), c.tools...)
}

// Close releases the compiled agent's toolkit resources (skill sources).
func (c *Compiled) Close() {
	if c.toolkit != nil {
		c.toolkit.Close()
	}
}

// RunConfig carries the runtime-level (non-Spec) wiring for a run.
type RunConfig struct {
	// BaseURL/APIKey point at the live provider (or a hub gateway / fake).
	BaseURL string
	APIKey  string
	// Transport overrides the LLM HTTP transport (hermetic tests).
	Transport http.RoundTripper
	// Store persists conversation transcripts across processes.
	Store ConversationStore
}

// Options maps the manifest's provider onto toolnexus runtime options.
func (c *Compiled) Options(cfg RunConfig) (agents.Options, error) {
	var style tn.ClientStyle
	switch c.Manifest.Model.Provider {
	case "openai", "":
		style = tn.StyleOpenAI
	case "anthropic":
		style = tn.StyleAnthropic
	default:
		return agents.Options{}, fmt.Errorf("unknown provider %q", c.Manifest.Model.Provider)
	}
	return agents.Options{
		Transport: cfg.Transport,
		Store:     cfg.Store,
		LLM: &agents.LLMOptions{
			BaseURL: cfg.BaseURL,
			Style:   style,
			APIKey:  cfg.APIKey,
			Model:   c.Manifest.Model.Name,
		},
	}, nil
}

// Result is one completed turn, decoupled from the toolnexus TaskResult shape.
type Result struct {
	Text    string
	IsError bool
	Status  string
	Turns   int
	Tokens  int
}

// Run executes one prompt to completion against the compiled agent.
func (c *Compiled) Run(cfg RunConfig, prompt string) (Result, error) {
	opts, err := c.Options(cfg)
	if err != nil {
		return Result{}, err
	}
	r, _ := c.Agent.Run(opts, prompt)
	return Result{
		Text:    r.Text,
		IsError: r.IsError,
		Status:  r.Status,
		Turns:   r.Turns,
		Tokens:  r.TotalTokens,
	}, nil
}

// ErrorResult builds a tool error result (helper for platform tools).
func ErrorResult(msg string) ToolResult {
	return tn.ToolResult{Output: msg, IsError: true}
}

// TextResult builds a plain text tool result.
func TextResult(text string) ToolResult {
	return tn.ToolResult{Output: text}
}

// ObjectSchema builds a JSON schema for a tool's input object.
func ObjectSchema(props map[string]any, required []string) tn.JSONSchema {
	// Both members must marshal as empty JSON containers, never null: OpenAI
	// rejects a function schema whose "required" is null with a 400
	// (invalid_function_parameters) — found by a real end-to-end call.
	if props == nil {
		props = map[string]any{}
	}
	if required == nil {
		required = []string{}
	}
	return tn.JSONSchema{
		"type":       "object",
		"properties": props,
		"required":   required,
	}
}
