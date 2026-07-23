// Spike S2 (ADR 0002): folder → agent compiler. A directory holding
// agent.yaml (+ SOUL.md and friends) compiles into a running toolnexus agent
// with NO toolnexus fork: agent.yaml drives the agents.Spec, and the soul is
// composed from the directory via the shipped agents.ComposeSoul (the §7E
// bootstrap-file convention — SOUL.md is one of its seven files).
package folderagent

import (
	"fmt"
	"os"
	"path/filepath"

	tn "github.com/muthuishere/toolnexus/golang"
	"github.com/muthuishere/toolnexus/golang/agents"
	"gopkg.in/yaml.v3"
)

// Manifest is the parsed agent.yaml.
type Manifest struct {
	Name  string `yaml:"name"`
	Does  string `yaml:"does"`
	Model struct {
		Provider string `yaml:"provider"` // openai | anthropic
		Name     string `yaml:"name"`
	} `yaml:"model"`
	Budget struct {
		MaxTurns int `yaml:"maxTurns"`
	} `yaml:"budget"`
}

// Compiled is the result of compiling a folder: the runnable agent plus the
// manifest facts the host needs for runtime wiring (provider → Style lives at
// the runtime level in toolnexus, not on the Spec).
type Compiled struct {
	Agent    *agents.Agent
	Manifest Manifest
	// SoulFiles are the bootstrap files ComposeSoul found in the folder.
	SoulFiles []string
}

// Compile parses dir/agent.yaml and composes the folder's soul into an
// agents.Spec — pure data in, agents.New out.
func Compile(dir string) (*Compiled, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		return nil, fmt.Errorf("read agent.yaml: %w", err)
	}
	var m Manifest
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse agent.yaml: %w", err)
	}
	if m.Name == "" {
		m.Name = filepath.Base(dir)
	}
	if m.Does == "" {
		return nil, fmt.Errorf("agent.yaml: does is required (it is the routing description)")
	}

	// SOUL.md (and any other §7E bootstrap files) feed the persona, via the
	// REAL toolnexus composer — not a reimplementation.
	soul, found := agents.ComposeSoul(dir)

	spec := agents.Spec{
		Does:  m.Does,
		Soul:  soul,
		Model: m.Model.Name,
	}
	if m.Budget.MaxTurns > 0 {
		spec.Budget = &agents.Budget{MaxTurns: m.Budget.MaxTurns}
	}
	return &Compiled{Agent: agents.New(m.Name, spec), Manifest: m, SoulFiles: found}, nil
}

// RunOptions maps the manifest's provider onto toolnexus runtime options — the
// one Spec-external piece: BaseURL/Style/key are runtime (LLMOptions) concerns.
func (c *Compiled) RunOptions(baseURL, apiKey string) (agents.Options, error) {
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
		LLM: &agents.LLMOptions{
			BaseURL: baseURL,
			Style:   style,
			APIKey:  apiKey,
			Model:   c.Manifest.Model.Name,
		},
	}, nil
}
