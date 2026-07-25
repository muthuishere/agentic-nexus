package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
)

const soulMarker = "SUNFLOWER-PROTOCOL"

func writeAgentFolder(t *testing.T, yaml string, withSkill bool) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	soul := "# Soul\nYou follow the " + soulMarker + ".\n"
	if err := os.WriteFile(filepath.Join(dir, "SOUL.md"), []byte(soul), 0o644); err != nil {
		t.Fatal(err)
	}
	if withSkill {
		sd := filepath.Join(dir, "skills", "greet")
		if err := os.MkdirAll(sd, 0o755); err != nil {
			t.Fatal(err)
		}
		skill := "---\nname: greet\ndescription: Greets people warmly\n---\n\nSay hello.\n"
		if err := os.WriteFile(filepath.Join(sd, "SKILL.md"), []byte(skill), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type capturedRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
}

type fakeLLM struct {
	mu   sync.Mutex
	reqs []capturedRequest
}

func (f *fakeLLM) server(t *testing.T, reply string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req capturedRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		f.reqs = append(f.reqs, req)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"` + reply + `"}}],"usage":{"total_tokens":9}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func compileDir(t *testing.T, dir string, extra []Tool) *Compiled {
	t.Helper()
	m, err := manifest.Load(dir)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	c, err := Compile(context.Background(), m, extra)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestCompileCarriesManifestAndSoul(t *testing.T) {
	dir := writeAgentFolder(t, "does: helps\nmodel:\n  name: gpt-fake\nbudget:\n  maxTurns: 3\n", false)
	c := compileDir(t, dir, nil)
	if c.Agent.Spec.Does != "helps" || c.Agent.Spec.Model != "gpt-fake" {
		t.Fatalf("spec: %+v", c.Agent.Spec)
	}
	if c.Agent.Spec.Budget == nil || c.Agent.Spec.Budget.MaxTurns != 3 {
		t.Fatalf("budget: %+v", c.Agent.Spec.Budget)
	}
	if !strings.Contains(c.Agent.Spec.Soul, soulMarker) {
		t.Fatalf("soul missing marker: %q", c.Agent.Spec.Soul)
	}
	if len(c.SoulFiles) != 1 || c.SoulFiles[0] != "SOUL.md" {
		t.Fatalf("soul files: %v", c.SoulFiles)
	}
}

func TestCompileLoadsSkillsAsTools(t *testing.T) {
	dir := writeAgentFolder(t, "does: helps\n", true)
	c := compileDir(t, dir, nil)
	var names []string
	for _, tool := range c.Agent.Spec.Tools {
		names = append(names, tool.Name)
	}
	found := false
	for _, n := range names {
		if strings.Contains(n, "skill") || strings.Contains(n, "greet") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no skill tool in %v", names)
	}
}

func TestCompileInjectsExtraTools(t *testing.T) {
	dir := writeAgentFolder(t, "does: helps\n", false)
	extra := []Tool{{
		Name:        "grounding_docs",
		Description: "d",
		InputSchema: ObjectSchema(map[string]any{"query": map[string]any{"type": "string"}}, []string{"query"}),
		Execute: func(args map[string]any, ctx *ToolContext) (ToolResult, error) {
			return TextResult("ok"), nil
		},
	}}
	c := compileDir(t, dir, extra)
	last := c.Agent.Spec.Tools[len(c.Agent.Spec.Tools)-1]
	if last.Name != "grounding_docs" {
		t.Fatalf("extra tool not injected: %+v", c.Agent.Spec.Tools)
	}
}

func TestRunFullTurnThroughFakeLLM(t *testing.T) {
	dir := writeAgentFolder(t, "does: helps\nmodel:\n  provider: openai\n  name: gpt-fake\n", false)
	c := compileDir(t, dir, nil)
	llm := &fakeLLM{}
	srv := llm.server(t, "Hello from nexus.")
	res, err := c.Run(RunConfig{BaseURL: srv.URL, APIKey: "test-key"}, "How do I reset my password?")
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || res.Status != "done" || res.Text != "Hello from nexus." {
		t.Fatalf("run: %+v", res)
	}
	if res.Tokens != 9 {
		t.Fatalf("tokens: %d", res.Tokens)
	}
	llm.mu.Lock()
	defer llm.mu.Unlock()
	if len(llm.reqs) != 1 || !strings.Contains(llm.reqs[0].Messages[0].Content, soulMarker) {
		t.Fatalf("soul did not reach the model: %+v", llm.reqs)
	}
}

func TestOptionsProviderMapping(t *testing.T) {
	cases := []struct {
		provider string
		wantErr  bool
	}{
		{"openai", false},
		{"", false},
		{"anthropic", false},
	}
	for _, tc := range cases {
		t.Run("provider="+tc.provider, func(t *testing.T) {
			yaml := "does: x\n"
			if tc.provider != "" {
				yaml += "model:\n  provider: " + tc.provider + "\n"
			}
			dir := writeAgentFolder(t, yaml, false)
			c := compileDir(t, dir, nil)
			_, err := c.Options(RunConfig{BaseURL: "http://example.invalid"})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// TestObjectSchemaMarshalsEmptyContainers pins the wire shape: a no-argument
// tool must send "properties":{} and "required":[], never null — OpenAI answers
// a null "required" with 400 invalid_function_parameters.
func TestObjectSchemaMarshalsEmptyContainers(t *testing.T) {
	raw, err := json.Marshal(ObjectSchema(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{`"properties":{}`, `"required":[]`, `"type":"object"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("schema %s missing %s", got, want)
		}
	}

	raw, err = json.Marshal(ObjectSchema(map[string]any{"q": map[string]any{"type": "string"}}, []string{"q"}))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); !strings.Contains(got, `"required":["q"]`) {
		t.Fatalf("declared required lost: %s", got)
	}
}
