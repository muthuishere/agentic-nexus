package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/gateway"
	"github.com/muthuishere/agentic-nexus/internal/notify"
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

	// ---- LLM gateway policy for this token (hub mode) ----

	// Models is the gateway model allowlist. `["*"]` allows any model. An empty
	// allowlist FAILS CLOSED — a token with no models listed cannot call the
	// gateway at all, which is why hub mode warns about it at startup rather
	// than letting an operator discover it from a 403.
	Models []string `yaml:"models"`
	// CacheTTL opts this token into the gateway response cache ("5m", "1h").
	CacheTTL string `yaml:"cache_ttl"`
	// BudgetUSD / BudgetRequests / BudgetTokens cap spend over BudgetWindow
	// (default 24h). Zero means that dimension is unlimited.
	BudgetUSD      float64 `yaml:"budget_usd"`
	BudgetRequests int     `yaml:"budget_requests"`
	BudgetTokens   int     `yaml:"budget_tokens"`
	BudgetWindow   string  `yaml:"budget_window"`
}

// GatewayPolicy renders this token's gateway policy. value is the resolved token
// (never stored in config), and ok is false when the token grants no gateway
// access at all.
func (t TokenConfig) GatewayPolicy(value string) (gateway.Policy, bool, error) {
	if len(t.Models) == 0 {
		return gateway.Policy{}, false, nil
	}
	p := gateway.Policy{Token: value, Models: t.Models}
	if t.CacheTTL != "" {
		d, err := time.ParseDuration(t.CacheTTL)
		if err != nil {
			return gateway.Policy{}, false, fmt.Errorf("token %s: cache_ttl %q: %w", t.Env, t.CacheTTL, err)
		}
		p.CacheTTL = d
	}
	if t.BudgetUSD > 0 || t.BudgetRequests > 0 || t.BudgetTokens > 0 {
		window := 24 * time.Hour
		if t.BudgetWindow != "" {
			d, err := time.ParseDuration(t.BudgetWindow)
			if err != nil {
				return gateway.Policy{}, false, fmt.Errorf("token %s: budget_window %q: %w", t.Env, t.BudgetWindow, err)
			}
			window = d
		}
		p.TokenBudget = &gateway.BudgetLimit{
			MaxRequests: t.BudgetRequests,
			MaxTokens:   t.BudgetTokens,
			MaxCostUSD:  t.BudgetUSD,
			Window:      window,
		}
	}
	return p, true, nil
}

// Provider is the LLM endpoint wiring. APIKeyEnv is a variable NAME.
type Provider struct {
	BaseURL   string `yaml:"base_url"`
	APIKeyEnv string `yaml:"api_key_env"`
}

// HubConfig is this node's enterprise-hub wiring (ADR 0002 decision 2: one verb
// joins, deleting the config leaves). It holds NO secret values: SecretEnv is
// the NAME of the variable carrying the shared enrollment secret, and the
// per-node token minted at enrollment lives in TokenFile, written 0600 by
// `join` — never in nexus.yaml, never in a command line.
type HubConfig struct {
	// URL is the hub base URL; empty means this node is not hub-attached and
	// everything local (dev/run/workflow) works exactly as before.
	URL string `yaml:"url"`
	// Node is this node's name in the fleet; empty falls back to the hostname.
	Node string `yaml:"node"`
	// SecretEnv names the environment variable holding the enrollment secret.
	SecretEnv string `yaml:"enroll_secret_env"`
	// TokenFile is where the per-node credential is persisted (mode 0600).
	TokenFile string `yaml:"token_file"`
}

// EnrollSecretConfig declares one enrollment secret for HUB MODE. As everywhere
// else, Env is the NAME of the variable holding the secret — never the secret.
type EnrollSecretConfig struct {
	Env    string `yaml:"env"`
	Tenant string `yaml:"tenant"`
}

// GatewayConfig turns on the LLM gateway (ADR 0002 decision 1). Upstreams name
// the env var holding each provider credential; no value lives here.
type GatewayConfig struct {
	Enabled   bool   `yaml:"enabled"`
	Anthropic string `yaml:"anthropic_base_url"`
	// AnthropicKeyEnv is the NAME of the variable holding the anthropic key.
	AnthropicKeyEnv string `yaml:"anthropic_api_key_env"`
}

// Config is the resolved platform configuration.
type Config struct {
	Agents    string `yaml:"agents"`
	Workflows string `yaml:"workflows"`
	DB        string `yaml:"db"`
	Host      string `yaml:"host"`
	Port      int    `yaml:"port"`
	// APIURL is the platform API base URL the CLIENT verbs talk to (`logs`).
	// Empty means "the address this project would serve on", which is right for
	// a laptop and wrong for a remote node — hence the explicit key.
	APIURL string `yaml:"api_url"`
	// Worker makes `serve`/`dev` run the scheduler and hub reporting with NO
	// HTTP listener bound (M2 task 4.5).
	Worker   bool          `yaml:"worker"`
	Provider Provider      `yaml:"provider"`
	Hub      HubConfig     `yaml:"hub"`
	Tokens   []TokenConfig `yaml:"tokens"`

	// HubMode makes THIS server the hub: enrollment, ingest and fleet routes.
	// (Config.Hub above is the node-side "which hub do I join" setting — the two
	// are deliberately separate: a node joins a hub, a hub serves nodes.)
	HubMode bool `yaml:"hub_mode"`
	// EnrollSecrets are the enrollment secrets hub mode accepts.
	EnrollSecrets []EnrollSecretConfig `yaml:"enroll_secrets"`
	// Gateway configures the LLM gateway (hub mode's reason for existing).
	Gateway GatewayConfig `yaml:"gateway"`
	// Dashboard serves the embedded UI. Nil means "on for dev, off for serve":
	// a local UI is the point of dev, while exposing one publicly is a decision
	// an operator should make on purpose.
	Dashboard *bool `yaml:"dashboard"`
	// Notify routes platform events (failed run, budget breach, workflow
	// awaiting approval) to a human. Absent ⇒ nothing is sent and no run
	// behaves differently.
	Notify notify.Config `yaml:"notify"`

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
		Hub: HubConfig{
			// No URL by default: zero-config stays hub-free.
			SecretEnv: "NEXUS_ENROLL_SECRET",
			TokenFile: filepath.Join(".nexus", "hub.json"),
		},
	}
}

// Overrides carries command-line flag values; only set fields win.
type Overrides struct {
	Agents  string
	DB      string
	Host    string
	BaseURL string
	APIURL  string
	Port    int
	// Worker runs the scheduler + hub reporting without binding a listener.
	Worker       bool
	HubURL       string
	HubNode      string
	HubSecretEnv string
	HubTokenFile string
	// HubMode / Gateway are SERVER-side roles (serve --hub-mode --gateway),
	// distinct from the node-side Hub* fields above which say which hub to join.
	HubMode bool
	Gateway bool
}

// Addr is the host:port the server binds.
func (c Config) Addr() string { return fmt.Sprintf("%s:%d", c.Host, c.Port) }

// APIBase is the platform API base URL the client verbs call: the configured
// api_url when set, otherwise the address this project's own server binds.
func (c Config) APIBase() string {
	if u := strings.TrimSpace(c.APIURL); u != "" {
		return strings.TrimRight(u, "/")
	}
	return "http://" + c.Addr()
}

// AgentsRoot is the absolute agents directory.
func (c Config) AgentsRoot() string { return c.abs(c.Agents) }

// WorkflowsRoot is the absolute workflows directory.
func (c Config) WorkflowsRoot() string { return c.abs(c.Workflows) }

// DBPath is the absolute database path.
func (c Config) DBPath() string { return c.abs(c.DB) }

// HubTokenPath is the absolute path of the per-node credential file.
func (c Config) HubTokenPath() string {
	if strings.TrimSpace(c.Hub.TokenFile) == "" {
		return c.abs(Defaults().Hub.TokenFile)
	}
	return c.abs(c.Hub.TokenFile)
}

// NodeName is this node's fleet name: configured value, else the hostname, else
// a last-resort constant so enrollment never fails on a nameless machine.
func (c Config) NodeName() string {
	if n := strings.TrimSpace(c.Hub.Node); n != "" {
		return n
	}
	if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
		return h
	}
	return "node"
}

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

// DashboardEnabled resolves the dashboard setting for a mode: on by default in
// dev, off by default in serve, and explicit configuration wins either way.
func (c Config) DashboardEnabled(dev bool) bool {
	if c.Dashboard != nil {
		return *c.Dashboard
	}
	return dev
}

// GatewayPolicies resolves the gateway policies declared alongside the tokens.
// Tokens whose variable is unset are skipped (the same rule TokenStore uses);
// tokens with no `models:` grant no gateway access and are reported.
func (c Config) GatewayPolicies() (policies []gateway.Policy, noAccess []string, err error) {
	for _, t := range c.Tokens {
		value := os.Getenv(t.Env)
		if t.Env == "" || value == "" {
			continue
		}
		p, ok, err := t.GatewayPolicy(value)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			noAccess = append(noAccess, t.Env)
			continue
		}
		policies = append(policies, p)
	}
	return policies, noAccess, nil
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
	if v := os.Getenv("NEXUS_API_URL"); v != "" {
		cfg.APIURL = v
	}
	if v := os.Getenv("NEXUS_WORKER"); v != "" {
		cfg.Worker = v == "1" || strings.EqualFold(v, "true")
	}
	if v := os.Getenv("NEXUS_HUB_MODE"); v != "" {
		cfg.HubMode = v == "1" || strings.EqualFold(v, "true")
	}
	if v := os.Getenv("NEXUS_GATEWAY"); v != "" {
		cfg.Gateway.Enabled = v == "1" || strings.EqualFold(v, "true")
	}
	if v := os.Getenv("NEXUS_DASHBOARD"); v != "" {
		on := v == "1" || strings.EqualFold(v, "true")
		cfg.Dashboard = &on
	}
	if v := os.Getenv("NEXUS_API_KEY_ENV"); v != "" {
		cfg.Provider.APIKeyEnv = v
	}
	// NEXUS_HUB_SECRET_ENV carries a variable NAME, like every other *_ENV key.
	if v := os.Getenv("NEXUS_HUB_URL"); v != "" {
		cfg.Hub.URL = v
	}
	if v := os.Getenv("NEXUS_HUB_NODE"); v != "" {
		cfg.Hub.Node = v
	}
	if v := os.Getenv("NEXUS_HUB_SECRET_ENV"); v != "" {
		cfg.Hub.SecretEnv = v
	}
	if v := os.Getenv("NEXUS_HUB_TOKEN_FILE"); v != "" {
		cfg.Hub.TokenFile = v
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
	if ov.APIURL != "" {
		cfg.APIURL = ov.APIURL
	}
	if ov.Worker {
		cfg.Worker = true
	}
	if ov.Port != 0 {
		cfg.Port = ov.Port
	}
	if ov.HubMode {
		cfg.HubMode = true
	}
	if ov.Gateway {
		cfg.Gateway.Enabled = true
	}
	if ov.HubURL != "" {
		cfg.Hub.URL = ov.HubURL
	}
	if ov.HubNode != "" {
		cfg.Hub.Node = ov.HubNode
	}
	if ov.HubSecretEnv != "" {
		cfg.Hub.SecretEnv = ov.HubSecretEnv
	}
	if ov.HubTokenFile != "" {
		cfg.Hub.TokenFile = ov.HubTokenFile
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
	if file.APIURL != "" {
		dst.APIURL = file.APIURL
	}
	if file.Worker {
		dst.Worker = true
	}
	if file.Provider.BaseURL != "" {
		dst.Provider.BaseURL = file.Provider.BaseURL
	}
	if file.Provider.APIKeyEnv != "" {
		dst.Provider.APIKeyEnv = file.Provider.APIKeyEnv
	}
	if file.Hub.URL != "" {
		dst.Hub.URL = file.Hub.URL
	}
	if file.Hub.Node != "" {
		dst.Hub.Node = file.Hub.Node
	}
	if file.Hub.SecretEnv != "" {
		dst.Hub.SecretEnv = file.Hub.SecretEnv
	}
	if file.Hub.TokenFile != "" {
		dst.Hub.TokenFile = file.Hub.TokenFile
	}
	if len(file.Tokens) > 0 {
		dst.Tokens = file.Tokens
	}
	if file.HubMode {
		dst.HubMode = true
	}
	if len(file.EnrollSecrets) > 0 {
		dst.EnrollSecrets = file.EnrollSecrets
	}
	if file.Gateway.Enabled {
		dst.Gateway.Enabled = true
	}
	// A nested block merges wholesale: half a notification config is worse than
	// none, because it would deliver some kinds and silently drop others.
	if file.Notify.Messenger != nil || len(file.Notify.Subscriptions) > 0 {
		dst.Notify = file.Notify
	}
	if file.Dashboard != nil {
		dst.Dashboard = file.Dashboard
	}
	if file.Gateway.Anthropic != "" {
		dst.Gateway.Anthropic = file.Gateway.Anthropic
	}
	if file.Gateway.AnthropicKeyEnv != "" {
		dst.Gateway.AnthropicKeyEnv = file.Gateway.AnthropicKeyEnv
	}
}
