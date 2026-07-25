package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/executor"
	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/runtime"
	"github.com/muthuishere/agentic-nexus/internal/scheduler"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

// platform is the assembled node: store, discovered agents, executor, and the
// scheduler that fires their `schedule:` entries.
type platform struct {
	cfg      Config
	store    *store.Store
	registry *discovery.Registry
	executor *executor.Executor
	sched    *scheduler.Scheduler
}

// openStore opens just the database — enough for the read-only verbs (`runs`,
// `db`) that must work in a project with no agents folder and no server.
// store.Open applies the migrations, so these verbs never meet an old schema.
func (a *App) openStore(cfg Config) (*store.Store, error) {
	dbPath := cfg.DBPath()
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, err
		}
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("open store %s: %w", dbPath, err)
	}
	return st, nil
}

// open assembles the platform and performs the first discovery scan.
func (a *App) open(ctx context.Context, cfg Config) (*platform, error) {
	st, err := a.openStore(cfg)
	if err != nil {
		return nil, err
	}

	runCfg := runtime.RunConfig{
		BaseURL: cfg.Provider.BaseURL,
		// Only the NAME of the variable is configured; the value is read here
		// at the point of use and never logged or persisted.
		APIKey:    os.Getenv(cfg.Provider.APIKeyEnv),
		Transport: a.Transport,
	}
	// Every agent gets the cron tools scoped to itself (ADR 0001 decision 7).
	cronTools := func(m *manifest.Manifest) []runtime.Tool {
		return scheduler.CronTools(st, m.Name, nil)
	}

	p := &platform{cfg: cfg, store: st}
	p.registry = discovery.NewRegistry(cfg.AgentsRoot(), cronTools)
	p.executor = &executor.Executor{Store: st, RunConfig: runCfg, ExtraTools: cronTools}
	p.sched = &scheduler.Scheduler{
		Store: st,
		Run: func(ctx context.Context, agent, prompt string) error {
			entry, ok := p.registry.Get(agent)
			if !ok {
				return fmt.Errorf("scheduled agent %q is no longer discovered", agent)
			}
			_, err := p.executor.Execute(ctx, entry, executor.NewRunID(), prompt, nil)
			return err
		},
		Logf: a.logf,
	}

	if _, _, _, err := p.registry.Scan(ctx); err != nil {
		st.Close()
		return nil, fmt.Errorf("scan %s: %w", cfg.AgentsRoot(), err)
	}
	for _, e := range p.registry.Agents() {
		if err := p.sched.SyncManifest(e.Manifest); err != nil {
			st.Close()
			return nil, fmt.Errorf("sync schedules for %s: %w", e.Name, err)
		}
	}
	for _, le := range p.registry.Errors() {
		a.logf("agent %s skipped: %v", le.Dir, le.Err)
	}
	return p, nil
}

func (p *platform) Close() { p.store.Close() }

func (a *App) logf(format string, args ...any) {
	fmt.Fprintf(a.Stderr, format+"\n", args...)
}
