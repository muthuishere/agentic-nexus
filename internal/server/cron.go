package server

import (
	"fmt"

	"github.com/robfig/cron/v3"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
)

// parseCron validates a 5-field cron expression via the shared parser.
func parseCron(expr string) (cron.Schedule, error) {
	sched, err := manifest.CronParser.Parse(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid cron %q: %v", expr, err)
	}
	return sched, nil
}
