package cli

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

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

	srv := &server.Server{
		Registry:    p.registry,
		Executor:    p.executor,
		Store:       p.store,
		Streams:     stream.NewRegistry(),
		Tokens:      tokens,
		DevMode:     dev,
		Passthrough: passthroughURL,
		Logf:        a.logf,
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
	go p.sched.Loop(ctx, tickInterval)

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
