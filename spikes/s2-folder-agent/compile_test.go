package folderagent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/muthuishere/toolnexus/golang/agents"
)

// soulMarker is distinctive text that lives ONLY in testdata/support-bot/SOUL.md;
// seeing it in the LLM request payload proves the folder's soul reached the model.
const soulMarker = "SUNFLOWER-PROTOCOL"

// capturedRequest is one chat-completions body the fake upstream received.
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
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("upstream got undecodable body: %v", err)
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, req)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"` + reply + `"}}],"usage":{"total_tokens":9}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCompile(t *testing.T) {
	cases := []struct {
		name         string
		dir          string
		wantErr      string
		wantName     string
		wantModel    string
		wantMaxTurns int
		wantSoulHas  string
	}{
		{
			name:         "support-bot folder compiles fully",
			dir:          "testdata/support-bot",
			wantName:     "support-bot",
			wantModel:    "gpt-fake-4",
			wantMaxTurns: 3,
			wantSoulHas:  soulMarker,
		},
		{
			name:    "missing agent.yaml",
			dir:     "testdata/does-not-exist",
			wantErr: "read agent.yaml",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Compile(tc.dir)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Compile: %v", err)
			}
			if c.Agent.Name != tc.wantName {
				t.Fatalf("name = %q, want %q", c.Agent.Name, tc.wantName)
			}
			if c.Agent.Spec.Model != tc.wantModel {
				t.Fatalf("model = %q, want %q", c.Agent.Spec.Model, tc.wantModel)
			}
			if c.Agent.Spec.Budget == nil || c.Agent.Spec.Budget.MaxTurns != tc.wantMaxTurns {
				t.Fatalf("budget = %+v, want MaxTurns %d", c.Agent.Spec.Budget, tc.wantMaxTurns)
			}
			if !strings.Contains(c.Agent.Spec.Soul, tc.wantSoulHas) {
				t.Fatalf("soul does not contain %q:\n%s", tc.wantSoulHas, c.Agent.Spec.Soul)
			}
			if len(c.SoulFiles) != 1 || c.SoulFiles[0] != "SOUL.md" {
				t.Fatalf("soul files = %v, want [SOUL.md]", c.SoulFiles)
			}
		})
	}
}

func TestCompileDefaultsNameFromDir(t *testing.T) {
	dir := t.TempDir()
	yaml := "does: a nameless helper\nmodel:\n  provider: openai\n  name: m1\n"
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Compile(dir)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if c.Agent.Name != filepath.Base(dir) {
		t.Fatalf("name = %q, want dir basename %q", c.Agent.Name, filepath.Base(dir))
	}
	if c.Agent.Spec.Budget != nil {
		t.Fatalf("budget = %+v, want nil when yaml omits it", c.Agent.Spec.Budget)
	}
}

// TestCompiledAgentAnswersWithSoul is THE spike proof: the folder compiles into
// a running toolnexus agent, and the answer it produces was shaped by SOUL.md —
// the soul text is present in the system payload the (fake) LLM received.
func TestCompiledAgentAnswersWithSoul(t *testing.T) {
	c, err := Compile("testdata/support-bot")
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	llm := &fakeLLM{}
	srv := llm.server(t, "Hello! Nexi here, happy to help.")
	opts, err := c.RunOptions(srv.URL, "test-node-token")
	if err != nil {
		t.Fatalf("RunOptions: %v", err)
	}

	res, _ := c.Agent.Run(opts, "How do I reset my password?")
	if res.IsError || res.Status != "done" {
		t.Fatalf("run failed: status=%q text=%q", res.Status, res.Text)
	}
	if res.Text != "Hello! Nexi here, happy to help." {
		t.Fatalf("answer = %q", res.Text)
	}

	llm.mu.Lock()
	defer llm.mu.Unlock()
	if len(llm.reqs) != 1 {
		t.Fatalf("upstream calls = %d, want 1", len(llm.reqs))
	}
	req := llm.reqs[0]
	if req.Model != "gpt-fake-4" {
		t.Fatalf("model sent = %q, want the yaml model", req.Model)
	}
	if len(req.Messages) == 0 || req.Messages[0].Role != "system" {
		t.Fatalf("first message = %+v, want a system message", req.Messages)
	}
	if !strings.Contains(req.Messages[0].Content, soulMarker) {
		t.Fatalf("system payload lacks SOUL.md marker %q:\n%s", soulMarker, req.Messages[0].Content)
	}
	if !strings.Contains(req.Messages[len(req.Messages)-1].Content, "reset my password") {
		t.Fatalf("user prompt missing from payload: %+v", req.Messages)
	}
}

// TestRunOptionsProviderMapping table-checks the yaml provider → runtime style seam.
func TestRunOptionsProviderMapping(t *testing.T) {
	cases := []struct {
		provider string
		want     string
		wantErr  bool
	}{
		{"openai", "openai", false},
		{"", "openai", false},
		{"anthropic", "anthropic", false},
		{"mistralish", "", true},
	}
	for _, tc := range cases {
		t.Run("provider="+tc.provider, func(t *testing.T) {
			c := &Compiled{Agent: agents.New("x", agents.Spec{Does: "d"})}
			c.Manifest.Model.Provider = tc.provider
			opts, err := c.RunOptions("http://example.invalid", "k")
			if tc.wantErr {
				if err == nil {
					t.Fatal("want error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("RunOptions: %v", err)
			}
			if string(opts.LLM.Style) != tc.want {
				t.Fatalf("style = %q, want %q", opts.LLM.Style, tc.want)
			}
		})
	}
}
