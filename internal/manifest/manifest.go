// Package manifest parses and validates agent.yaml (ADR 0001 decision 2).
// Pure data — no toolnexus imports; compilation to a runnable agent lives in
// internal/runtime (the single toolnexus choke point).
//
// Decoding is strict: unknown keys are rejected so typos fail loudly.
package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"github.com/robfig/cron/v3"
	"gopkg.in/yaml.v3"
)

// VerifyMode is the verifier-gate mode (design D3).
type VerifyMode string

const (
	VerifyOff      VerifyMode = "off"
	VerifyAnnotate VerifyMode = "annotate"
	VerifyRefuse   VerifyMode = "refuse"
)

// Model selects provider + model name; provider is a runtime concern
// (S2 friction: one toolnexus Runtime = one provider endpoint).
type Model struct {
	Provider string `yaml:"provider"` // "" | openai | anthropic
	Name     string `yaml:"name"`
}

// Budget caps the agent subtree.
type Budget struct {
	MaxTurns int `yaml:"maxTurns"`
}

// Grounding declares the agent's grounding sources and verifier mode.
type Grounding struct {
	Docs   bool       `yaml:"docs"`   // citenexus over <dir>/docs
	Code   string     `yaml:"code"`   // ctx-optimize target repo path
	Verify VerifyMode `yaml:"verify"` // off | annotate | refuse
}

// ScheduleEntry is one manifest cron job.
type ScheduleEntry struct {
	Cron   string `yaml:"cron"`
	Prompt string `yaml:"prompt"`
}

// Tools toggles platform-provided tools.
type Tools struct {
	Cron bool `yaml:"cron"` // agent-callable cron tool
}

// ManageCapability is one self-extension capability an agent may declare
// (M1 design D8). Absent `manage:` means the agent gets NO mutation tools.
type ManageCapability string

const (
	ManageAgents ManageCapability = "agents"
	ManageSkills ManageCapability = "skills"
	ManageWiki   ManageCapability = "wiki"
)

// Manifest is the parsed agent.yaml plus derived fields (Dir, Hash).
type Manifest struct {
	Name      string             `yaml:"name"`
	Does      string             `yaml:"does"`
	Model     Model              `yaml:"model"`
	Budget    Budget             `yaml:"budget"`
	Grounding Grounding          `yaml:"grounding"`
	Schedule  []ScheduleEntry    `yaml:"schedule"`
	Tools     Tools              `yaml:"tools"`
	Manage    []ManageCapability `yaml:"manage"`

	// Dir is the agent folder the manifest was loaded from.
	Dir string `yaml:"-"`
	// Hash is the sha256 of the raw agent.yaml bytes (change detection).
	Hash string `yaml:"-"`
}

// CronParser validates the 5-field cron dialect used across the platform.
var CronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// Load reads and validates dir/agent.yaml.
func Load(dir string) (*Manifest, error) {
	path := filepath.Join(dir, "agent.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read agent.yaml: %w", err)
	}
	var m Manifest
	dec := yaml.NewDecoder(newBytesReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if m.Name == "" {
		m.Name = filepath.Base(dir)
	}
	if m.Does == "" {
		return nil, fmt.Errorf("%s: does is required (it is the routing description)", path)
	}
	switch m.Model.Provider {
	case "", "openai", "anthropic":
	default:
		return nil, fmt.Errorf("%s: unknown model provider %q (want openai or anthropic)", path, m.Model.Provider)
	}
	switch m.Grounding.Verify {
	case "":
		if m.Grounding.Docs || m.Grounding.Code != "" {
			m.Grounding.Verify = VerifyAnnotate
		} else {
			m.Grounding.Verify = VerifyOff
		}
	case VerifyOff, VerifyAnnotate, VerifyRefuse:
	default:
		return nil, fmt.Errorf("%s: unknown grounding verify mode %q (want off, annotate, or refuse)", path, m.Grounding.Verify)
	}
	for i, sc := range m.Schedule {
		if sc.Prompt == "" {
			return nil, fmt.Errorf("%s: schedule[%d]: prompt is required", path, i)
		}
		if _, err := CronParser.Parse(sc.Cron); err != nil {
			return nil, fmt.Errorf("%s: schedule[%d]: invalid cron %q: %v", path, i, sc.Cron, err)
		}
	}
	seen := map[ManageCapability]bool{}
	for i, c := range m.Manage {
		switch c {
		case ManageAgents, ManageSkills, ManageWiki:
		default:
			return nil, fmt.Errorf("%s: manage[%d]: unknown capability %q (want agents, skills, or wiki)", path, i, c)
		}
		if seen[c] {
			return nil, fmt.Errorf("%s: manage[%d]: duplicate capability %q", path, i, c)
		}
		seen[c] = true
	}
	sum := sha256.Sum256(raw)
	m.Dir = dir
	m.Hash = hex.EncodeToString(sum[:])
	return &m, nil
}

// Manages reports whether the manifest declares the given self-extension
// capability. A manifest with no `manage:` key manages nothing.
func (m *Manifest) Manages(c ManageCapability) bool {
	for _, have := range m.Manage {
		if have == c {
			return true
		}
	}
	return false
}
