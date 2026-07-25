package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/store"
)

func nowUTC() time.Time { return time.Now().UTC() }

// ---- 4.1 agents ----

func TestAgentsListAndShow(t *testing.T) {
	llm := fakeLLMServer(t, "hello")
	a, out, errBuf := newApp(t)
	scaffold(t, a, llm)

	if code := a.Main(context.Background(), []string{"agents"}); code != 0 {
		t.Fatalf("agents exit %d; stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "example") {
		t.Fatalf("scaffolded agent not listed: %q", out.String())
	}

	out.Reset()
	if code := a.Main(context.Background(), []string{"agents", "--json"}); code != 0 {
		t.Fatalf("agents --json exit %d", code)
	}
	var list []agentSummary
	if err := json.Unmarshal(out.Bytes(), &list); err != nil {
		t.Fatalf("agents --json is not a JSON array: %v (%s)", err, out.String())
	}
	if len(list) == 0 || list[0].Name != "example" || list[0].Does == "" {
		t.Fatalf("unexpected agent list: %+v", list)
	}

	out.Reset()
	// The flag AFTER the positional must still be honoured.
	if code := a.Main(context.Background(), []string{"agents", "example", "--json"}); code != 0 {
		t.Fatalf("agents example --json exit %d; stderr=%s", code, errBuf.String())
	}
	var detail agentDetail
	if err := json.Unmarshal(out.Bytes(), &detail); err != nil {
		t.Fatalf("agent detail is not JSON: %v (%s)", err, out.String())
	}
	if detail.Agent.Name != "example" {
		t.Fatalf("wrong agent: %+v", detail)
	}
	if detail.Dir == "" {
		t.Fatal("detail must carry the agent folder")
	}
	if detail.Verify == "" {
		t.Fatal("detail must carry the grounding verify mode (the API's `verify`)")
	}
	if detail.SoulFiles == nil || detail.Schedule == nil {
		t.Fatalf("soul_files and schedule must be present (empty, not null): %s", out.String())
	}

	out.Reset()
	if code := a.Main(context.Background(), []string{"agents", "example"}); code != 0 {
		t.Fatalf("agents example exit %d", code)
	}
	for _, want := range []string{"does:", "model:", "grounding:", "soul:", "schedule:"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("human detail is missing %q: %s", want, out.String())
		}
	}
}

func TestAgentsUnknownNameFails(t *testing.T) {
	llm := fakeLLMServer(t, "hello")
	a, _, errBuf := newApp(t)
	scaffold(t, a, llm)

	if code := a.Main(context.Background(), []string{"agents", "nope"}); code == 0 {
		t.Fatal("unknown agent must exit non-zero")
	}
	if !strings.Contains(errBuf.String(), "nope") {
		t.Fatalf("stderr should name the unknown agent: %q", errBuf.String())
	}
}

// ---- 4.2 runs ----

// seedRuns writes runs straight into the project database, so the listing is
// tested independently of the executor.
func seedRuns(t *testing.T, a *App) {
	t.Helper()
	cfg, err := Resolve(a.Dir, Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	st, err := a.openStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	seed := []struct {
		id, agent, status, verdict string
	}{
		{"run-support-1", "support", store.RunSucceeded, "grounded"},
		{"run-support-2", "support", store.RunFailed, "ungrounded"},
		{"run-other-1", "other", store.RunSucceeded, "grounded"},
	}
	for _, s := range seed {
		if err := st.CreateRun(store.Run{ID: s.id, Agent: s.agent, Prompt: "why?", Status: store.RunRunning, StartedAt: nowUTC()}); err != nil {
			t.Fatal(err)
		}
		if err := st.FinishRun(s.id, s.status, "because", 12, 1, s.verdict, nowUTC()); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SaveScore(store.Score{
		RunID: "run-support-1", Agent: "support", Scorer: "grounding",
		Value: 1, Verdict: "grounded", Reason: "every claim cited", CreatedAt: nowUTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRunsListFiltersAndJSON(t *testing.T) {
	a, out, errBuf := newApp(t)
	seedRuns(t, a)

	if code := a.Main(context.Background(), []string{"runs"}); code != 0 {
		t.Fatalf("runs exit %d; stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "run-support-1") || !strings.Contains(out.String(), "run-other-1") {
		t.Fatalf("all runs should be listed: %s", out.String())
	}

	// The cli spec scenario verbatim: a JSON ARRAY of that agent's runs with
	// their verdicts.
	out.Reset()
	if code := a.Main(context.Background(), []string{"runs", "--agent", "support", "--json"}); code != 0 {
		t.Fatalf("runs --agent --json exit %d; stderr=%s", code, errBuf.String())
	}
	var runs []store.Run
	if err := json.Unmarshal(out.Bytes(), &runs); err != nil {
		t.Fatalf("runs --json must be a JSON array: %v (%s)", err, out.String())
	}
	if len(runs) != 2 {
		t.Fatalf("want 2 support runs, got %d: %+v", len(runs), runs)
	}
	for _, r := range runs {
		if r.Agent != "support" {
			t.Fatalf("--agent filter leaked %s", r.Agent)
		}
		if r.Verdict == "" {
			t.Fatalf("run %s has no verdict in the JSON", r.ID)
		}
	}

	out.Reset()
	if code := a.Main(context.Background(), []string{"runs", "--status", store.RunFailed, "--json"}); code != 0 {
		t.Fatalf("runs --status exit %d", code)
	}
	runs = nil
	if err := json.Unmarshal(out.Bytes(), &runs); err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].ID != "run-support-2" {
		t.Fatalf("--status filter wrong: %+v", runs)
	}

	out.Reset()
	if code := a.Main(context.Background(), []string{"runs", "--limit", "1", "--json"}); code != 0 {
		t.Fatalf("runs --limit exit %d", code)
	}
	runs = nil
	if err := json.Unmarshal(out.Bytes(), &runs); err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("--limit 1 returned %d runs", len(runs))
	}

	if code := a.Main(context.Background(), []string{"runs", "--status", "weird"}); code == 0 {
		t.Fatal("an unknown --status must exit non-zero")
	}
}

func TestRunsShowIncludesVerdictAndScores(t *testing.T) {
	a, out, errBuf := newApp(t)
	seedRuns(t, a)

	if code := a.Main(context.Background(), []string{"runs", "run-support-1", "--json"}); code != 0 {
		t.Fatalf("runs show exit %d; stderr=%s", code, errBuf.String())
	}
	var detail runDetail
	if err := json.Unmarshal(out.Bytes(), &detail); err != nil {
		t.Fatalf("run detail is not JSON: %v (%s)", err, out.String())
	}
	if detail.Run.ID != "run-support-1" || detail.Run.Verdict != "grounded" {
		t.Fatalf("run detail wrong: %+v", detail.Run)
	}
	if len(detail.Scores) != 1 || detail.Scores[0].Scorer != "grounding" {
		t.Fatalf("scores missing from the run detail: %+v", detail.Scores)
	}

	out.Reset()
	if code := a.Main(context.Background(), []string{"runs", "run-support-1"}); code != 0 {
		t.Fatalf("runs show (human) exit %d", code)
	}
	for _, want := range []string{"verdict:", "grounded", "scores:", "grounding"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("human run detail missing %q: %s", want, out.String())
		}
	}

	if code := a.Main(context.Background(), []string{"runs", "no-such-run"}); code == 0 {
		t.Fatal("an unknown run id must exit non-zero")
	}
	if !strings.Contains(errBuf.String(), "no-such-run") {
		t.Fatalf("stderr should name the missing run: %q", errBuf.String())
	}
}
