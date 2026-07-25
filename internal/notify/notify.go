// Package notify is the platform's outbound human channel: the three moments
// where a machine needs a person — a run failed, a budget breached, a workflow
// is parked waiting for approval — turned into notifications through ONE
// adapter interface, with what-goes-where held as configuration rather than
// hard-coded channels.
//
// The load-bearing property is structural, not careful: notification can never
// be on the critical path of a run. Callers hand an Event to a *Dispatcher and
// get nothing back — no error, no wait. The dispatcher owns a goroutine and a
// bounded queue; a slow or dead adapter fills the queue and events are DROPPED
// with a log line, because losing a notification is always cheaper than
// stalling a run. And "no adapter configured" is represented by a NIL
// dispatcher whose every method is a no-op, so the wiring in serve never grows
// an `if notifier != nil` branch that could behave differently.
//
// Secrets follow the platform rule: config carries the NAME of an environment
// variable, never a value, and a notification body carries only the fields of
// Event — never a credential, never file contents.
package notify

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Kind enumerates the notifiable moments. These strings are contract: they
// appear in nexus.yaml and in the dashboard's subscription list.
type Kind string

const (
	// KindRunFailed — an agent run reached a terminal failed status.
	KindRunFailed Kind = "run_failed"
	// KindBudgetBreached — the gateway terminally denied a call because a
	// budget for the window is exhausted.
	KindBudgetBreached Kind = "budget_breached"
	// KindWorkflowAwaitingApproval — a workflow run suspended on a wait step
	// and needs a human to deliver the event that resumes it.
	KindWorkflowAwaitingApproval Kind = "workflow_awaiting_approval"
)

// Kinds is every valid kind, in declaration order (the dashboard renders this).
func Kinds() []Kind {
	return []Kind{KindRunFailed, KindBudgetBreached, KindWorkflowAwaitingApproval}
}

// Valid reports whether k is a known kind.
func (k Kind) Valid() bool {
	for _, v := range Kinds() {
		if k == v {
			return true
		}
	}
	return false
}

// MaxDetailRunes bounds the free-text Detail carried into a message body. A
// notification is a nudge, not a log shipper: a provider error page or a model
// answer must not become a 2 MiB WhatsApp message.
const MaxDetailRunes = 400

const ellipsis = "…"

// Event is one notifiable moment, carrying enough to ACT on it: which run,
// which agent or workflow, whose tenant, why — and, for a suspended workflow,
// the event name needed to resume it.
//
// It deliberately carries no credential, no request body and no file contents.
type Event struct {
	Kind   Kind      `json:"kind"`
	At     time.Time `json:"at"`
	Tenant string    `json:"tenant,omitempty"`
	// RunID is the agent run id, or the workflow run id for a suspended run.
	RunID string `json:"run_id,omitempty"`
	// Agent is the agent involved (empty for a tenant-level budget breach).
	Agent string `json:"agent,omitempty"`
	// Workflow is the workflow definition name (suspended runs).
	Workflow string `json:"workflow,omitempty"`
	// Step is the waiting step id (suspended runs).
	Step string `json:"step,omitempty"`
	// ResumeEvent is the event name a human must deliver to continue the run —
	// exactly what workflow.Engine.ResumeEvent expects.
	ResumeEvent string `json:"resume_event,omitempty"`
	// Reason is the machine-readable/short cause (e.g. gateway's
	// ReasonBudgetExceeded, or a run's failure reason).
	Reason string `json:"reason,omitempty"`
	// Detail is short human context. Truncated on render.
	Detail string `json:"detail,omitempty"`
}

// RunFailed builds the event for a terminally failed agent run.
func RunFailed(runID, agent, tenant, detail string) Event {
	return Event{
		Kind: KindRunFailed, At: time.Now().UTC(),
		RunID: runID, Agent: agent, Tenant: tenant,
		Reason: "run_failed", Detail: detail,
	}
}

// BudgetBreached builds the event for a terminal over-budget denial. subject is
// the budget subject the gateway blew (tenant / token / agent).
func BudgetBreached(tenant, agent, subject, detail string) Event {
	return Event{
		Kind: KindBudgetBreached, At: time.Now().UTC(),
		Tenant: tenant, Agent: agent,
		Reason: "budget_exceeded:" + subject, Detail: detail,
	}
}

// WorkflowAwaitingApproval builds the event for a workflow run parked on a wait
// step. resumeEvent is the event name that continues the run.
func WorkflowAwaitingApproval(workflow, runID, step, resumeEvent, tenant string) Event {
	return Event{
		Kind: KindWorkflowAwaitingApproval, At: time.Now().UTC(),
		Workflow: workflow, RunID: runID, Step: step, ResumeEvent: resumeEvent,
		Tenant: tenant, Reason: "awaiting_event:" + resumeEvent,
	}
}

// Subject is the one-line headline.
func (e Event) Subject() string {
	switch e.Kind {
	case KindRunFailed:
		return fmt.Sprintf("run failed: %s (%s)", clean(e.Agent), clean(e.RunID))
	case KindBudgetBreached:
		return fmt.Sprintf("budget breached: %s", clean(firstNonEmpty(e.Tenant, e.Agent, e.Reason)))
	case KindWorkflowAwaitingApproval:
		return fmt.Sprintf("workflow awaiting approval: %s (%s)", clean(e.Workflow), clean(e.RunID))
	default:
		return "nexus notification: " + clean(string(e.Kind))
	}
}

// Text renders the message body: bounded, control-character free, and made of
// nothing but this event's own fields.
func (e Event) Text() string {
	var b strings.Builder
	b.WriteString("nexus · ")
	b.WriteString(e.Subject())
	line := func(label, value string) {
		if strings.TrimSpace(value) == "" {
			return
		}
		b.WriteString("\n")
		b.WriteString(label)
		b.WriteString(": ")
		b.WriteString(clean(value))
	}
	line("tenant", e.Tenant)
	line("agent", e.Agent)
	line("workflow", e.Workflow)
	line("run", e.RunID)
	line("step", e.Step)
	if e.ResumeEvent != "" {
		line("resume with event", e.ResumeEvent)
	}
	line("reason", e.Reason)
	if d := truncate(clean(e.Detail), MaxDetailRunes); d != "" {
		b.WriteString("\n")
		b.WriteString(d)
	}
	at := e.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	b.WriteString("\nat: ")
	b.WriteString(at.UTC().Format(time.RFC3339))
	return b.String()
}

// clean strips control characters (a message body must not carry raw bytes from
// a provider error page or a model answer).
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + ellipsis
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// Notifier is THE adapter interface. One method, one event, an error the
// dispatcher logs and swallows — an adapter is never given a way to affect a
// run. Implementations must honor ctx (it carries the delivery timeout).
type Notifier interface {
	// Name is the adapter name used by subscriptions (e.g. "messenger").
	Name() string
	// Notify delivers one event.
	Notify(ctx context.Context, e Event) error
}

// Subscription is what-goes-where, as data: one adapter, the kinds it receives,
// and optional tenant/agent filters. An empty list means "all"; "*" is an
// explicit wildcard.
type Subscription struct {
	Adapter string   `yaml:"adapter" json:"adapter"`
	Kinds   []Kind   `yaml:"kinds" json:"kinds,omitempty"`
	Tenants []string `yaml:"tenants" json:"tenants,omitempty"`
	Agents  []string `yaml:"agents" json:"agents,omitempty"`
}

// Matches reports whether this subscription covers e.
func (s Subscription) Matches(e Event) bool {
	if len(s.Kinds) > 0 && !containsKind(s.Kinds, e.Kind) {
		return false
	}
	return matchFilter(s.Tenants, e.Tenant) && matchFilter(s.Agents, e.Agent)
}

func containsKind(list []Kind, k Kind) bool {
	for _, v := range list {
		if v == k {
			return true
		}
	}
	return false
}

// matchFilter: empty filter matches anything; "*" matches anything; otherwise
// the value must be listed. An event with no value for a filtered dimension
// (e.g. a tenant-level breach with no agent) does not match a specific filter.
func matchFilter(filter []string, value string) bool {
	if len(filter) == 0 {
		return true
	}
	for _, v := range filter {
		if v == "*" {
			return true
		}
		if v == value {
			return true
		}
	}
	return false
}
