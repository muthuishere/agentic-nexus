package scheduler

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/runtime"
	"github.com/muthuishere/agentic-nexus/internal/store"
)

// CronTools builds the agent-callable cron tools scoped to agent: schedules
// created here are tagged source=tool and keyed to the calling agent, so an
// agent manages only its own jobs (openclaw's agents-create-their-own-jobs
// pattern, ADR 0001 decision 7).
func CronTools(st *store.Store, agent string, clock Clock) []runtime.Tool {
	if clock == nil {
		clock = realClock{}
	}
	create := runtime.Tool{
		Name:        "cron_create",
		Description: "Create a recurring schedule for yourself: at each cron tick you receive the prompt as a fresh turn. 5-field cron (minute hour dom month dow).",
		InputSchema: runtime.ObjectSchema(map[string]any{
			"cron":   map[string]any{"type": "string", "description": "5-field cron expression"},
			"prompt": map[string]any{"type": "string", "description": "the prompt delivered at each tick"},
		}, []string{"cron", "prompt"}),
		Execute: func(args map[string]any, _ *runtime.ToolContext) (runtime.ToolResult, error) {
			cronExpr, _ := args["cron"].(string)
			prompt, _ := args["prompt"].(string)
			if prompt == "" {
				return runtime.ErrorResult("cron_create: prompt is required"), nil
			}
			sched, err := manifest.CronParser.Parse(cronExpr)
			if err != nil {
				return runtime.ErrorResult(fmt.Sprintf("cron_create: invalid cron %q: %v", cronExpr, err)), nil
			}
			now := clock.Now().UTC()
			id, err := st.CreateSchedule(store.Schedule{
				Agent:     agent,
				Cron:      cronExpr,
				Prompt:    prompt,
				Source:    store.ScheduleSourceTool,
				NextRun:   sched.Next(now),
				CreatedAt: now,
			})
			if err != nil {
				return runtime.ErrorResult("cron_create: " + err.Error()), nil
			}
			return runtime.TextResult(fmt.Sprintf("schedule %d created: %q -> %q (next run %s)", id, cronExpr, prompt, sched.Next(now).Format(time.RFC3339))), nil
		},
	}
	list := runtime.Tool{
		Name:        "cron_list",
		Description: "List your schedules (id, cron, prompt, next run).",
		InputSchema: runtime.ObjectSchema(map[string]any{}, nil),
		Execute: func(_ map[string]any, _ *runtime.ToolContext) (runtime.ToolResult, error) {
			schedules, err := st.ListSchedules(agent)
			if err != nil {
				return runtime.ErrorResult("cron_list: " + err.Error()), nil
			}
			raw, err := json.Marshal(schedules)
			if err != nil {
				return runtime.ErrorResult("cron_list: " + err.Error()), nil
			}
			return runtime.TextResult(string(raw)), nil
		},
	}
	del := runtime.Tool{
		Name:        "cron_delete",
		Description: "Delete one of your schedules by id.",
		InputSchema: runtime.ObjectSchema(map[string]any{
			"id": map[string]any{"type": "integer", "description": "schedule id"},
		}, []string{"id"}),
		Execute: func(args map[string]any, _ *runtime.ToolContext) (runtime.ToolResult, error) {
			idf, ok := args["id"].(float64)
			if !ok {
				return runtime.ErrorResult("cron_delete: id is required"), nil
			}
			id := int64(idf)
			schedules, err := st.ListSchedules(agent)
			if err != nil {
				return runtime.ErrorResult("cron_delete: " + err.Error()), nil
			}
			owned := false
			for _, sc := range schedules {
				if sc.ID == id {
					owned = true
					break
				}
			}
			if !owned {
				return runtime.ErrorResult(fmt.Sprintf("cron_delete: schedule %d not found for this agent", id)), nil
			}
			if err := st.DeleteSchedule(id); err != nil {
				return runtime.ErrorResult("cron_delete: " + err.Error()), nil
			}
			return runtime.TextResult(fmt.Sprintf("schedule %d deleted", id)), nil
		},
	}
	return []runtime.Tool{create, list, del}
}
