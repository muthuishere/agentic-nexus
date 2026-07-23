// Package scheduler is the host-side cron scheduler (ADR 0001 decision 7 —
// toolnexus doctrine keeps cron out of the library, so the platform ships
// it): manifest `schedule:` entries synced into the durable schedules
// partition, one tick loop firing due schedules as fresh agent turns, and an
// agent-callable cron tool (openclaw's pattern).
//
// Durability rules (design D7): next_run persisted; a tick is recorded
// BEFORE the turn runs (RecordTick is the restart no-double-fire guarantee);
// ticks missed while the process was down are skipped and logged, never
// replayed.
package scheduler

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

// Clock is the injectable time source.
type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// RunFunc executes one scheduled agent turn.
type RunFunc func(ctx context.Context, agent, prompt string) error

// Scheduler drives durable schedules.
type Scheduler struct {
	Store *store.Store
	Run   RunFunc
	Clock Clock
	// Logf sinks skip/error logs (default log.Printf).
	Logf func(format string, args ...any)
}

func (s *Scheduler) clock() Clock {
	if s.Clock == nil {
		return realClock{}
	}
	return s.Clock
}

func (s *Scheduler) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// SyncManifest replaces an agent's manifest-sourced schedules with the
// entries currently declared (tool-created schedules survive).
func (s *Scheduler) SyncManifest(m *manifest.Manifest) error {
	if err := s.Store.DeleteManifestSchedules(m.Name); err != nil {
		return err
	}
	now := s.clock().Now().UTC()
	for _, entry := range m.Schedule {
		sched, err := manifest.CronParser.Parse(entry.Cron)
		if err != nil {
			return fmt.Errorf("agent %s: invalid cron %q: %w", m.Name, entry.Cron, err)
		}
		_, err = s.Store.CreateSchedule(store.Schedule{
			Agent:     m.Name,
			Cron:      entry.Cron,
			Prompt:    entry.Prompt,
			Source:    store.ScheduleSourceManifest,
			NextRun:   sched.Next(now),
			CreatedAt: now,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// RemoveAgent drops an agent's manifest schedules (folder deleted).
func (s *Scheduler) RemoveAgent(agent string) error {
	return s.Store.DeleteManifestSchedules(agent)
}

// TickOnce fires every schedule due at or before now, advancing next_run.
// Missed due times (more than one period behind) are skipped: next_run is
// recomputed from now, and the skip is logged.
func (s *Scheduler) TickOnce(ctx context.Context) error {
	now := s.clock().Now().UTC()
	schedules, err := s.Store.ListSchedules("")
	if err != nil {
		return err
	}
	for _, sc := range schedules {
		if sc.NextRun.After(now) {
			continue
		}
		sched, err := manifest.CronParser.Parse(sc.Cron)
		if err != nil {
			s.logf("scheduler: schedule %d has invalid cron %q: %v", sc.ID, sc.Cron, err)
			continue
		}
		due := sc.NextRun
		next := sched.Next(now)
		// Catch-up policy: if more than one due time passed while down, only
		// the OLDEST recorded due fires; the rest are skipped by advancing
		// next_run straight to the future.
		if skippedNext := sched.Next(due); skippedNext.Before(now) {
			s.logf("scheduler: schedule %d (agent %s) missed ticks between %s and %s — skipped", sc.ID, sc.Agent, due, now)
		}
		if err := s.Store.SetScheduleNextRun(sc.ID, next); err != nil {
			return err
		}
		fired, err := s.Store.RecordTick(sc.ID, due)
		if err != nil {
			return err
		}
		if !fired {
			continue // already fired for this due time (restart race)
		}
		if s.Run != nil {
			if err := s.Run(ctx, sc.Agent, sc.Prompt); err != nil {
				s.logf("scheduler: schedule %d (agent %s) run failed: %v", sc.ID, sc.Agent, err)
			}
		}
	}
	return nil
}

// Loop ticks every interval until ctx ends.
func (s *Scheduler) Loop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.TickOnce(ctx); err != nil {
				s.logf("scheduler: tick failed: %v", err)
			}
		}
	}
}
