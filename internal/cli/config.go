package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"gopkg.in/yaml.v3"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/workflow"
)

// ConfigFileName is the project config, resolved relative to the project dir.
const ConfigFileName = "nexus.yaml"

// TokenConfig declares one API token. The secret VALUE never lives in the file:
// `env` names the environment variable holding it (global secret rule; ADR 0002
// keeps credentials out of stores and configs).
type TokenConfig struct {
	Env    string   `yaml:"env"`
	Tenant string   `yaml:"tenant"`
	Scopes []string `yaml:"scopes"`
	Agents []string `yaml:"agents"`
}

// Provider is the LLM endpoint wiring. APIKeyEnv is a variable NAME.
type Provider struct {
	BaseURL   string `yaml:"base_url"`
	APIKeyEnv string `yaml:"api_key_env"`
}

// Config is the resolved platform configuration.
type Config struct {
	Agents    string        `yaml:"agents"`
	Workflows string        `yaml:"workflows"`
	DB        string        `yaml:"db"`
	Host      string        `yaml:"host"`
	Port      int           `yaml:"port"`
	Provider  Provider      `yaml:"provider"`
	Tokens    []TokenConfig `yaml:"tokens"`

	// Dir is the project directory the config was resolved against.
	Dir string `yaml:"-"`
}

// Defaults are the built-in configuration — the bottom of the precedence chain
// and the whole point of zero-config (ADR 0001 decision 5).
func Defaults() Config {
	return Config{
		Agents:    "agents",
		Workflows: workflow.DefaultDir,
		DB:        filepath.Join(".nexus", "nexus.db"),
		Host:      "127.0.0.1",
		Port:      4321,
		Provider: Provider{
			BaseURL:   "https://api.openai.com/v1",
			APIKeyEnv: "OPENAI_API_KEY",
		},
	}
}

// Overrides carries command-line flag values; only set fields win.
type Overrides struct {
	Agents  string
	DB      string
	Host    string
	BaseURL string
	Port    int
}

// Addr is the host:port the server binds.
func (c Config) Addr() string { return fmt.Sprintf("%s:%d", c.Host, c.Port) }

// AgentsRoot is the absolute agents directory.
func (c Config) AgentsRoot() string { return c.abs(c.Agents) }

// WorkflowsRoot is the absolute workflows directory.
func (c Config) WorkflowsRoot() string { return c.abs(c.Workflows) }

// DBPath is the absolute database path.
func (c Config) DBPath() string { return c.abs(c.DB) }

func (c Config) abs(p string) string {
	if p == "" || filepath.IsAbs(p) || p == ":memory:" {
		return p
	}
	return filepath.Join(c.Dir, p)
}

// TokenStore resolves the declared tokens from the environment. Entries whose
// variable is unset are skipped (reported in skipped) — an unset token must not
// become an empty-string credential.
func (c Config) TokenStore() (st *authz.Store, skipped []string) {
	st = authz.NewStore()
	for _, t := range c.Tokens {
		value := os.Getenv(t.Env)
		if t.Env == "" || value == "" {
			skipped = append(skipped, t.Env)
			continue
		}
		scopes := make([]authz.Scope, 0, len(t.Scopes))
		for _, s := range t.Scopes {
			scopes = append(scopes, authz.Scope(s))
		}
		agents := t.Agents
		if len(agents) == 0 {
			agents = []string{"*"}
		}
		st.Put(authz.Token{Token: value, Tenant: t.Tenant, Scopes: scopes, Agents: agents})
	}
	return st, skipped
}

// Resolve builds the effective config for a project dir with the precedence
// flags > env (NEXUS_*) > nexus.yaml > defaults.
func Resolve(dir string, ov Overrides) (Config, error) {
	cfg := Defaults()
	cfg.Dir = dir

	path := filepath.Join(dir, ConfigFileName)
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		// Strict decode: a typo in nexus.yaml must fail loudly, like agent.yaml.
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		dec.KnownFields(true)
		file := Config{}
		if err := dec.Decode(&file); err != nil {
			return Config{}, fmt.Errorf("%s: %w", path, err)
		}
		mergeFile(&cfg, file)
	case !os.IsNotExist(err):
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}

	if v := os.Getenv("NEXUS_AGENTS"); v != "" {
		cfg.Agents = v
	}
	if v := os.Getenv("NEXUS_WORKFLOWS"); v != "" {
		cfg.Workflows = v
	}
	if v := os.Getenv("NEXUS_DB"); v != "" {
		cfg.DB = v
	}
	if v := os.Getenv("NEXUS_HOST"); v != "" {
		cfg.Host = v
	}
	if v := os.Getenv("NEXUS_PORT"); v != "" {
		p, err := strconv.Atoi(v)
		if err != nil {
			return Config{}, fmt.Errorf("NEXUS_PORT=%q: not a number", v)
		}
		cfg.Port = p
	}
	if v := os.Getenv("NEXUS_BASE_URL"); v != "" {
		cfg.Provider.BaseURL = v
	}
	if v := os.Getenv("NEXUS_API_KEY_ENV"); v != "" {
		cfg.Provider.APIKeyEnv = v
	}

	if ov.Agents != "" {
		cfg.Agents = ov.Agents
	}
	if ov.DB != "" {
		cfg.DB = ov.DB
	}
	if ov.Host != "" {
		cfg.Host = ov.Host
	}
	if ov.BaseURL != "" {
		cfg.Provider.BaseURL = ov.BaseURL
	}
	if ov.Port != 0 {
		cfg.Port = ov.Port
	}
	return cfg, nil
}

// mergeFile layers non-zero file values over the defaults.
func mergeFile(dst *Config, file Config) {
	if file.Agents != "" {
		dst.Agents = file.Agents
	}
	if file.Workflows != "" {
		dst.Workflows = file.Workflows
	}
	if file.DB != "" {
		dst.DB = file.DB
	}
	if file.Host != "" {
		dst.Host = file.Host
	}
	if file.Port != 0 {
		dst.Port = file.Port
	}
	if file.Provider.BaseURL != "" {
		dst.Provider.BaseURL = file.Provider.BaseURL
	}
	if file.Provider.APIKeyEnv != "" {
		dst.Provider.APIKeyEnv = file.Provider.APIKeyEnv
	}
	if len(file.Tokens) > 0 {
		dst.Tokens = file.Tokens
	}
}
