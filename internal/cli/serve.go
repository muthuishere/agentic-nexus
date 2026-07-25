package cli

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/gateway"
	"github.com/muthuishere/agentic-nexus/internal/hub"
	"github.com/muthuishere/agentic-nexus/internal/notify"
	"github.com/muthuishere/agentic-nexus/internal/obs"
	"github.com/muthuishere/agentic-nexus/internal/selfext"
	"github.com/muthuishere/agentic-nexus/internal/steps"
	"github.com/muthuishere/agentic-nexus/internal/storebind"
	"github.com/muthuishere/agentic-nexus/internal/workflow"

	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/runtime"
	"github.com/muthuishere/agentic-nexus/internal/server"
	"github.com/muthuishere/agentic-nexus/internal/stream"
)

const (
	watchInterval = time.Second
	tickInterval  = 15 * time.Second
)

// serve runs the platform server. dev enables hot reload and the loopback-only
// auth bypass; serve mode reloads nothing and requires tokens.
func (a *App) serve(ctx context.Context, args []string, dev bool) error {
	name := "serve"
	if dev {
		name = "dev"
	}
	_, cfg, err := a.config(name, args, nil)
	if err != nil {
		return err
	}

	// --worker short-circuits before anything is built that could listen: the
	// worker profile is a different program, not a server with its routes off.
	if cfg.Worker {
		return a.runWorker(ctx, cfg)
	}

	p, err := a.open(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()

	tokens, skipped := cfg.TokenStore()
	for _, env := range skipped {
		a.logf("token %q skipped: environment variable is unset", env)
	}

	// A2A/MCP passthrough: the shipped toolnexus Serve on loopback, which the
	// platform server reverse-proxies (ADR 0001 decision 3 — wrap, never replace).
	compiled := make([]*runtime.Compiled, 0, len(p.registry.Agents()))
	for _, e := range p.registry.Agents() {
		compiled = append(compiled, e.Compiled)
	}
	var passthroughURL string
	if len(compiled) > 0 {
		pt, err := runtime.StartPassthrough(compiled, p.executor.RunConfig, "agentic-nexus", a.version())
		if err != nil {
			a.logf("A2A/MCP passthrough unavailable: %v", err)
		} else {
			defer pt.Stop()
			passthroughURL = pt.URL
		}
	}

	// Notifications. A nil dispatcher is the "nothing configured" state and has
	// no-op methods, so nothing downstream needs a nil check.
	dispatcher, err := notify.New(cfg.Notify, a.logf)
	if err != nil {
		return fmt.Errorf("notifications: %w", err)
	}
	defer dispatcher.Close()
	if dispatcher != nil {
		a.logf("notifications: %d subscription(s) over %v", len(dispatcher.Subscriptions()), dispatcher.Adapters())
	}
	// Dispatch is nil-safe, so these are assigned unconditionally rather than
	// guarded — one fewer branch that could drift.
	p.executor.Notify = dispatcher.Dispatch

	// Workflows: one durable engine over the real store, shared by the API and
	// the CLI (task 7.1 needs all three of these or the routes answer 503).
	wfReg, err := workflow.LoadDir(cfg.WorkflowsRoot())
	if err != nil {
		return err
	}
	for _, le := range wfReg.Errors() {
		a.logf("workflow %s skipped: %v", le.File, le.Err)
	}
	runner := &steps.Runner{
		Agents: p.registry, Executor: p.executor, Workflows: wfReg, Root: a.Dir,
	}
	engine := workflow.NewEngine(&storebind.WorkflowStore{Store: p.store}, runner.Invoke)
	runner.Engine = engine
	engine.Notify = dispatcher.Dispatch

	// Telemetry. OTLP is off unless the environment configures it, and a disabled
	// config never builds an exporter.
	otelCfg := obs.ConfigFromEnv(os.Getenv)
	provider, err := obs.Setup(ctx, otelCfg)
	if err != nil {
		return fmt.Errorf("telemetry: %w", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = provider.Shutdown(shutCtx)
	}()
	if otelCfg.Enabled {
		// Say this out loud rather than let an operator infer working traces from
		// a configured endpoint: the bridge cannot attach yet (toolnexus exposes
		// no Hooks/OnMetric on agents.Options — tasks.md 5.5).
		a.logf("telemetry: OTLP configured, but agent runs do not emit spans yet (blocked upstream, see tasks.md 5.5)")
	}

	srv := &server.Server{
		Registry:    p.registry,
		Executor:    p.executor,
		Store:       p.store,
		Streams:     stream.NewRegistry(),
		Tokens:      tokens,
		DevMode:     dev,
		Passthrough: passthroughURL,
		Workflows:   wfReg,
		Engine:      engine,
		Steps:       runner,
		Metrics:     obs.NewMetrics(),
		Dashboard:   cfg.DashboardEnabled(dev),
		Version:     a.version(),
		Logf:        a.logf,
	}

	// Agent FOLDER writes (M2): the dashboard's create/edit routes go through the
	// living layer (internal/selfext), which validates a proposed manifest with the
	// real parser in a temp overlay before anything touches the project, and commits
	// the applied file when the project is a git repo. A tree that cannot be managed
	// is reported and the write routes simply answer 503 — the rest of the API is
	// unaffected.
	agentsRoot := cfg.AgentsRoot()
	if mgr, err := selfext.NewManager(selfext.Config{
		Root:      filepath.Dir(agentsRoot),
		AgentsDir: filepath.Base(agentsRoot),
	}); err != nil {
		a.logf("agent folder writes unavailable: %v", err)
	} else {
		srv.SelfExt = mgr
	}

	// Hub mode: this server serves the fleet (ADR 0002).
	if cfg.HubMode {
		h, err := a.buildHub(cfg, tokens, p)
		if err != nil {
			return err
		}
		srv.Hub = h
		a.logf("hub mode: enrollment, ingest and fleet routes mounted")
	}

	// LLM gateway: provider keys stay server-side, budgets and audit apply.
	if cfg.Gateway.Enabled {
		g, err := a.buildGateway(cfg, tokens, p, dispatcher)
		if err != nil {
			return err
		}
		srv.Gateway = g
		a.logf("llm gateway: dialect endpoints mounted (keys read from the environment by name)")
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Hot reload (dev only): rescan the folders and re-sync their schedules.
	if dev {
		p.registry.OnChange = func(added, updated, removed []string) {
			for _, name := range append(append([]string{}, added...), updated...) {
				if e, ok := p.registry.Get(name); ok {
					if err := p.sched.SyncManifest(e.Manifest); err != nil {
						a.logf("reload %s: schedule sync failed: %v", name, err)
					}
				}
			}
			for _, name := range removed {
				if err := p.sched.RemoveAgent(name); err != nil {
					a.logf("reload %s: schedule removal failed: %v", name, err)
				}
			}
			a.logf("reloaded: +%v ~%v -%v", added, updated, removed)
		}
		go p.registry.Watch(ctx, watchInterval)
	}
	go p.sched.Loop(ctx, a.tickInterval())

	if srv.Dashboard {
		a.logf("dashboard: enabled")
	}
	a.logf("%s: %d agent(s) discovered [%s]", name, len(p.registry.Agents()), strings.Join(agentNames(p.registry.Agents()), " "))

	// Bind first so the caller (and tests) can learn the real port.
	if err := srv.Validate(cfg.Addr()); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Addr())
	if err != nil {
		return err
	}
	fmt.Fprintf(a.Stdout, "agentic-nexus %s on http://%s\n", name, ln.Addr().String())
	if a.Ready != nil {
		a.Ready(ln.Addr().String())
	}
	return srv.ServeListener(ctx, ln)
}

func agentNames(entries []*discovery.Entry) []string {
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name)
	}
	return names
}

// buildHub assembles hub mode over the durable fleet partition. Enrollment
// secrets are resolved from the environment by NAME; a minted per-node token is
// admitted to the platform token store so the node can immediately use it as its
// API and gateway credential (ADR 0002 decision 1).
func (a *App) buildHub(cfg Config, tokens *authz.Store, p *platform) (*hub.Hub, error) {
	secrets := hub.NewSecrets()
	for _, es := range cfg.EnrollSecrets {
		value := os.Getenv(es.Env)
		if es.Env == "" || value == "" {
			a.logf("enrollment secret %q skipped: environment variable is unset", es.Env)
			continue
		}
		tenant := es.Tenant
		if tenant == "" {
			tenant = "default"
		}
		secrets.Add(tenant, value)
	}
	if secrets.Len() == 0 {
		// Refuse rather than serve an enrollment endpoint nobody can pass and,
		// worse, one an operator believes is protecting something.
		return nil, fmt.Errorf("hub mode needs at least one enroll_secrets entry whose environment variable is set")
	}
	return hub.New(&storebind.HubRegistry{Store: p.store}, secrets, tokens,
		hub.WithTokenIssuer(func(t authz.Token) { tokens.Put(t) }),
	)
}

// buildGateway assembles the LLM gateway. Upstreams carry env var NAMES only.
func (a *App) buildGateway(cfg Config, tokens *authz.Store, p *platform, dispatcher *notify.Dispatcher) (*gateway.Gateway, error) {
	upstreams := map[string]gateway.Upstream{
		gateway.DialectOpenAI: {BaseURL: cfg.Provider.BaseURL, KeyEnv: cfg.Provider.APIKeyEnv},
	}
	if cfg.Gateway.Anthropic != "" {
		upstreams[gateway.DialectAnthropic] = gateway.Upstream{
			BaseURL: cfg.Gateway.Anthropic, KeyEnv: cfg.Gateway.AnthropicKeyEnv,
		}
	}
	for dialect, u := range upstreams {
		if u.KeyEnv == "" {
			return nil, fmt.Errorf("gateway %s upstream needs the NAME of the env var holding its key", dialect)
		}
		if os.Getenv(u.KeyEnv) == "" {
			// Fail at startup, not on the first call: a gateway that cannot
			// authenticate upstream is a broken promise to every enrolled node.
			return nil, fmt.Errorf("gateway %s upstream: %s is not set in the environment", dialect, u.KeyEnv)
		}
	}
	// An empty policy store fails closed, so a gateway with no policies is a wall
	// that answers 403 to everyone. Say so at startup rather than let an operator
	// debug it from the outside.
	policies, noAccess, err := cfg.GatewayPolicies()
	if err != nil {
		return nil, err
	}
	for _, env := range noAccess {
		a.logf("gateway: token %q has no models: listed, so it cannot call the gateway", env)
	}
	if len(policies) == 0 {
		return nil, fmt.Errorf("gateway is enabled but no token declares a models: allowlist, so every call would be denied")
	}
	return gateway.New(gateway.Config{
		Tokens:    tokens,
		Policies:  gateway.NewMemoryPolicies(policies...),
		Upstreams: upstreams,
		Audit:     &storebind.GatewayAudit{Store: p.store},
		Ledger:    &storebind.GatewayLedger{Store: p.store},
		Budgets:   &storebind.GatewayBudgets{Store: p.store},
		Cache:     &storebind.GatewayCache{Store: p.store},
		Notify:    dispatcher.Dispatch,
		Logf:      a.logf,
	})
}
