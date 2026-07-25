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
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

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
	Cron   string `yaml:"cron" json:"cron"`
	Prompt string `yaml:"prompt" json:"prompt"`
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

// Managed declares WHO OWNS this agent folder (M2). It is an ownership label,
// not a permission: the platform's write scope still decides who may call a
// write route at all. What this changes is whether the folder is a legitimate
// TARGET for one.
//
// Absent (the default) means the folder is editable: every agent written before
// this key existed keeps working exactly as it did, and a folder does not have to
// opt in to being manageable. `managed: code` is the explicit opt-OUT — the folder
// is owned by the repository (a human, a template, a generator), so the API
// refuses to modify it and the dashboard renders it without edit controls.
// `managed: ui` states the opposite intention out loud, and is what the write
// routes stamp into a manifest they create.
type Managed string

const (
	// ManagedUI marks a folder the dashboard/API owns and may rewrite.
	ManagedUI Managed = "ui"
	// ManagedCode marks a folder the repository owns: read-only over the API.
	ManagedCode Managed = "code"
)

// APIAuth is how a folder-declared route authenticates its caller (M1 design
// D7). A route is never trusted: it always declares one of these explicitly,
// and the default is the same auth the platform's own routes use.
type APIAuth string

const (
	// APIAuthToken applies the platform's existing scopes and per-agent ACLs.
	APIAuthToken APIAuth = "token"
	// APIAuthWebhook verifies a shared-secret HMAC header BEFORE any run starts.
	APIAuthWebhook APIAuth = "webhook"
	// APIAuthPublic is unauthenticated and therefore explicit + rate-limited.
	APIAuthPublic APIAuth = "public"
)

// APIRoute is one folder-declared HTTP route, mounted by the platform under the
// reserved `/x/<folder>/<path>` namespace (design D7).
type APIRoute struct {
	// Path is the route's path WITHIN the folder's namespace ("/ask").
	Path string `yaml:"path"`
	// Method defaults to POST (invoking an agent or workflow is a mutation).
	Method string `yaml:"method,omitempty"`
	// Exactly one of Agent / Workflow names what the route runs.
	Agent    string `yaml:"agent,omitempty"`
	Workflow string `yaml:"workflow,omitempty"`
	// Event, with Workflow, makes this a resume route: the body is delivered to
	// a suspended run's wait step instead of starting a new run.
	Event string  `yaml:"event,omitempty"`
	Auth  APIAuth `yaml:"auth,omitempty"`
	// SecretEnv is the NAME of the environment variable holding the webhook's
	// shared secret. A secret VALUE never appears in a manifest.
	SecretEnv string `yaml:"secretEnv,omitempty"`
	// Async answers 202 + run id instead of waiting for the run outcome.
	Async bool `yaml:"async,omitempty"`
	// RatePerMinute caps a public route (0 ⇒ the platform default).
	RatePerMinute int `yaml:"ratePerMinute,omitempty"`
}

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
	API       []APIRoute         `yaml:"api"`
	// Managed is the folder's ownership label ("" ⇒ editable; see Managed).
	Managed Managed `yaml:"managed"`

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
	// managed: is validated as strictly as every other closed set here — a typo
	// like `managed: cod` must fail the folder loudly, not silently make it
	// editable (which is the dangerous direction of that mistake).
	switch m.Managed {
	case "", ManagedUI, ManagedCode:
	default:
		return nil, fmt.Errorf("%s: unknown managed owner %q (want ui or code; omit the key for an editable folder)", path, m.Managed)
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
	if err := validateAPI(path, m.API); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	m.Dir = dir
	m.Hash = hex.EncodeToString(sum[:])
	return &m, nil
}

// apiMethods is the closed set a folder route may declare.
var apiMethods = map[string]bool{
	http.MethodGet: true, http.MethodPost: true, http.MethodPut: true,
	http.MethodPatch: true, http.MethodDelete: true,
}

// envVarName matches a conventional environment variable NAME. It exists so a
// manifest can only ever point AT a secret, never carry one.
var envVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// validAPIPath validates a declared route path hard, because this string is
// concatenated into a mount point: it must be one rooted, already-clean path
// with no traversal, no scheme, no wildcard, and no way out of the namespace.
func validAPIPath(p string) error {
	switch {
	case p == "":
		return fmt.Errorf("path is required")
	case !strings.HasPrefix(p, "/"):
		return fmt.Errorf("path %q must start with /", p)
	case p == "/":
		return fmt.Errorf("path %q must name a route below the folder namespace", p)
	case strings.Contains(p, ".."):
		return fmt.Errorf("path %q contains .. (a route may not escape its namespace)", p)
	case strings.Contains(p, "://"), strings.HasPrefix(p, "//"):
		return fmt.Errorf("path %q must be a path, not a URL", p)
	case strings.ContainsAny(p, "{}*?#% \t\\"):
		return fmt.Errorf("path %q may only contain literal path segments", p)
	case path.Clean(p) != p:
		return fmt.Errorf("path %q is not a clean path (want %q)", p, path.Clean(p))
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("path %q contains a control character", p)
		}
	}
	return nil
}

// validateAPI normalizes and validates the folder's route declarations. Any
// problem fails the WHOLE folder: discovery then isolates it and reports it,
// exactly as it does for a broken agent, and every other folder keeps working.
func validateAPI(file string, routes []APIRoute) error {
	seen := map[string]bool{}
	for i := range routes {
		r := &routes[i]
		where := fmt.Sprintf("%s: api[%d]", file, i)
		if err := validAPIPath(r.Path); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		if r.Method == "" {
			r.Method = http.MethodPost
		}
		r.Method = strings.ToUpper(r.Method)
		if !apiMethods[r.Method] {
			return fmt.Errorf("%s: unknown method %q (want GET, POST, PUT, PATCH or DELETE)", where, r.Method)
		}
		switch {
		case r.Agent == "" && r.Workflow == "":
			return fmt.Errorf("%s: needs a target (agent: <name> or workflow: <name>)", where)
		case r.Agent != "" && r.Workflow != "":
			return fmt.Errorf("%s: exactly one of agent or workflow may be set", where)
		}
		if r.Event != "" && r.Workflow == "" {
			return fmt.Errorf("%s: event is only meaningful with workflow (it resumes a suspended run)", where)
		}
		if r.Auth == "" {
			r.Auth = APIAuthToken
		}
		switch r.Auth {
		case APIAuthToken, APIAuthPublic:
			if r.SecretEnv != "" {
				return fmt.Errorf("%s: secretEnv only applies to auth: webhook", where)
			}
		case APIAuthWebhook:
			if r.SecretEnv == "" {
				return fmt.Errorf("%s: auth: webhook needs secretEnv (the NAME of the env var holding the shared secret)", where)
			}
			if !envVarName.MatchString(r.SecretEnv) {
				return fmt.Errorf("%s: secretEnv %q is not an environment variable name", where, r.SecretEnv)
			}
		default:
			return fmt.Errorf("%s: unknown auth %q (want token, webhook or public)", where, r.Auth)
		}
		if r.RatePerMinute != 0 && r.Auth != APIAuthPublic {
			return fmt.Errorf("%s: ratePerMinute only applies to auth: public", where)
		}
		if r.RatePerMinute < 0 {
			return fmt.Errorf("%s: ratePerMinute must be positive", where)
		}
		key := r.Method + " " + r.Path
		if seen[key] {
			return fmt.Errorf("%s: duplicate route %s", where, key)
		}
		seen[key] = true
	}
	return nil
}

// CodeManaged reports whether the repository owns this folder, i.e. whether an
// API write route must refuse to modify it.
func (m *Manifest) CodeManaged() bool { return m.Managed == ManagedCode }

// Editable is the inverse of CodeManaged, spelled the way a UI asks the question.
// An absent `managed:` key is editable — the default is deliberately permissive
// so that pre-existing folders keep behaving as they always did.
func (m *Manifest) Editable() bool { return !m.CodeManaged() }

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
