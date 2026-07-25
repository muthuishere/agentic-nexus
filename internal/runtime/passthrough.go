package runtime

import (
	"context"
	"fmt"

	tn "github.com/muthuishere/toolnexus/golang"
)

// Passthrough is a running loopback toolnexus Serve instance exposing the
// registered agents over A2A (JSON-RPC + agent card) and MCP — the platform
// server reverse-proxies to it (ADR 0001 decision 3: wrap, never replace).
type Passthrough struct {
	URL    string
	handle *tn.ServeHandle
	tk     *tn.Toolkit
}

// Stop shuts the passthrough down.
func (p *Passthrough) Stop() {
	if p.handle != nil {
		_ = p.handle.Stop()
	}
	if p.tk != nil {
		p.tk.Close()
	}
}

// StartPassthrough serves the compiled agents as tools of one toolkit over
// A2A + MCP on a loopback ephemeral port. cfg supplies the LLM wiring used
// to fulfil inbound A2A tasks.
func StartPassthrough(compiled []*Compiled, cfg RunConfig, platformName, version string) (*Passthrough, error) {
	var tools []tn.Tool
	for _, c := range compiled {
		opts, err := c.Options(cfg)
		if err != nil {
			return nil, fmt.Errorf("agent %s: %w", c.Agent.Name, err)
		}
		tools = append(tools, c.Agent.AsTool(opts))
	}
	tk, err := tn.CreateToolkit(context.Background(), tn.Options{Builtins: false, ExtraTools: tools})
	if err != nil {
		return nil, fmt.Errorf("passthrough toolkit: %w", err)
	}
	client := tn.CreateClient(tn.ClientOptions{
		BaseURL: cfg.BaseURL,
		Style:   tn.StyleOpenAI,
		APIKey:  cfg.APIKey,
	})
	handle, err := tk.Serve("127.0.0.1:0", tn.ServeOptions{
		Client: client,
		A2A: &tn.A2AConfig{
			Name:        platformName,
			Description: "agentic-nexus platform node",
			Version:     version,
		},
		MCP: &tn.MCPServeConfig{},
	})
	if err != nil {
		tk.Close()
		return nil, fmt.Errorf("passthrough serve: %w", err)
	}
	return &Passthrough{URL: handle.URL, handle: handle, tk: tk}, nil
}
