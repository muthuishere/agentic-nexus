package cli

// The `--worker` profile (M2 task 4.5): a node that PROCESSES work without
// EXPOSING any of it. It runs exactly two loops — the durable scheduler and, when
// this node has joined a hub, the hub reporter's heartbeat/backlog loop — and
// binds no listener at all.
//
// "No listener" is a property of the code path, not a configuration: this
// function never calls net.Listen and never constructs a server.Server, so there
// is no port to accidentally leave open, no auth surface, and no dashboard on a
// machine whose only job is to run cron work.

import (
	"context"
	"strings"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/hub"
)

// workerReportInterval is how often a worker heartbeats the hub and drains its
// receipt backlog. Well inside the hub's default liveness window.
const workerReportInterval = 30 * time.Second

// runWorker runs the scheduler (and hub reporting) until ctx is done.
func (a *App) runWorker(ctx context.Context, cfg Config) error {
	p, err := a.open(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	names := agentNames(p.registry.Agents())
	a.logf("worker: %d agent(s) discovered [%s]", len(names), strings.Join(names, " "))
	a.logf("worker: no HTTP listener bound — scheduler only (API, dashboard and A2A/MCP are off)")

	// Hub reporting is best-effort by construction: a node with no credential is
	// a perfectly good standalone worker, and a hub outage must never stop the
	// scheduler (hub.Reporter.Loop never returns an error for that reason).
	if nc, err := hub.LoadConfig(cfg.HubTokenPath()); err == nil && nc.Token != "" && nc.HubURL != "" {
		reporter := hub.NewReporter(nc, hub.WithReportHook(func(err error) {
			if err != nil {
				a.logf("worker: hub report failed (retrying): %v", err)
			}
		}))
		go reporter.Loop(ctx, workerReportInterval)
		a.logf("worker: reporting to hub %s as node %q every %s", nc.HubURL, nc.Node, workerReportInterval)
	} else {
		a.logf("worker: not hub-attached (no credential at %s) — running standalone", cfg.HubTokenPath())
	}

	// Ready with an empty address: there is no address. Tests and supervisors
	// still get the "up" signal they need.
	if a.Ready != nil {
		a.Ready("")
	}

	go p.sched.Loop(ctx, a.tickInterval())
	<-ctx.Done()
	return nil
}

// tickInterval is the scheduler cadence, overridable as a test seam.
func (a *App) tickInterval() time.Duration {
	if a.TickInterval > 0 {
		return a.TickInterval
	}
	return tickInterval
}
