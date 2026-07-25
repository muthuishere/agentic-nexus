package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newApp builds an App rooted at a temp dir, capturing both streams.
func newApp(t *testing.T) (*App, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	out, errBuf := &bytes.Buffer{}, &bytes.Buffer{}
	return &App{Dir: t.TempDir(), Stdout: out, Stderr: errBuf, Version: "test"}, out, errBuf
}

// fakeLLMServer answers any chat completion with one content turn.
func fakeLLMServer(t *testing.T, answer string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{
				"message":       map[string]any{"role": "assistant", "content": answer},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"total_tokens": 9},
		})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// ---- 8.1 config precedence ----

func TestConfigPrecedence(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(dir, ConfigFileName), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("defaults when no file", func(t *testing.T) {
		cfg, err := Resolve(t.TempDir(), Overrides{})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Port != Defaults().Port || cfg.Agents != "agents" || cfg.Host != "127.0.0.1" {
			t.Fatalf("defaults not applied: %+v", cfg)
		}
	})

	t.Run("file beats defaults", func(t *testing.T) {
		write("port: 4000\nagents: bots\n")
		cfg, err := Resolve(dir, Overrides{})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Port != 4000 || cfg.Agents != "bots" {
			t.Fatalf("file ignored: %+v", cfg)
		}
	})

	t.Run("env beats file", func(t *testing.T) {
		write("port: 4000\n")
		t.Setenv("NEXUS_PORT", "4500")
		cfg, err := Resolve(dir, Overrides{})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Port != 4500 {
			t.Fatalf("env ignored: port = %d", cfg.Port)
		}
	})

	t.Run("flag beats env and file", func(t *testing.T) {
		write("port: 4000\n")
		t.Setenv("NEXUS_PORT", "4500")
		cfg, err := Resolve(dir, Overrides{Port: 5000})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Port != 5000 || cfg.Addr() != "127.0.0.1:5000" {
			t.Fatalf("flag ignored: %+v", cfg)
		}
	})

	t.Run("bad port env is an error", func(t *testing.T) {
		t.Setenv("NEXUS_PORT", "http")
		if _, err := Resolve(t.TempDir(), Overrides{}); err == nil {
			t.Fatal("want an error for a non-numeric NEXUS_PORT")
		}
	})

	t.Run("unknown key in nexus.yaml fails loudly", func(t *testing.T) {
		write("prot: 4000\n")
		if _, err := Resolve(dir, Overrides{}); err == nil {
			t.Fatal("strict decode should reject an unknown key")
		}
	})

	t.Run("relative paths resolve against the project dir", func(t *testing.T) {
		write("agents: bots\ndb: data/x.db\n")
		cfg, err := Resolve(dir, Overrides{})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.AgentsRoot() != filepath.Join(dir, "bots") || cfg.DBPath() != filepath.Join(dir, "data", "x.db") {
			t.Fatalf("paths: %s %s", cfg.AgentsRoot(), cfg.DBPath())
		}
	})
}

func TestTokenStoreReadsValuesFromEnvOnly(t *testing.T) {
	t.Setenv("NEXUS_TEST_TOKEN", "s3cret-from-env")
	cfg := Config{Tokens: []TokenConfig{
		{Env: "NEXUS_TEST_TOKEN", Tenant: "acme", Scopes: []string{"read", "run"}},
		{Env: "NEXUS_TEST_UNSET", Tenant: "acme", Scopes: []string{"admin"}},
	}}
	st, skipped := cfg.TokenStore()
	if st.Len() != 1 {
		t.Fatalf("want 1 token loaded, got %d", st.Len())
	}
	if len(skipped) != 1 || skipped[0] != "NEXUS_TEST_UNSET" {
		t.Fatalf("skipped = %v", skipped)
	}
	tok, ok := st.Lookup("s3cret-from-env")
	if !ok || tok.Tenant != "acme" || !tok.AllowsAgent("anything") {
		t.Fatalf("token not resolved as declared: %+v ok=%v", tok, ok)
	}
	// An unset variable must never become the empty-string credential.
	if _, ok := st.Lookup(""); ok {
		t.Fatal("empty token was loaded")
	}
}

// ---- 8.2 init ----

func TestInitScaffoldsAndRefusesToClobber(t *testing.T) {
	a, out, _ := newApp(t)
	if code := a.Main(context.Background(), []string{"init"}); code != 0 {
		t.Fatalf("init exit %d", code)
	}
	for _, rel := range []string{
		ConfigFileName,
		filepath.Join("agents", "example", "agent.yaml"),
		filepath.Join("agents", "example", "SOUL.md"),
		filepath.Join("agents", "example", "docs", "example.md"),
	} {
		if _, err := os.Stat(filepath.Join(a.Dir, rel)); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}
	if !strings.Contains(out.String(), "scaffolded") {
		t.Fatalf("stdout: %s", out.String())
	}

	// The scaffolded example must compile as a real agent.
	cfg, err := Resolve(a.Dir, Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.DB = ":memory:"
	p, err := (&App{Dir: a.Dir, Stdout: io.Discard, Stderr: io.Discard}).open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("scaffolded project does not open: %v", err)
	}
	defer p.Close()
	if _, ok := p.registry.Get("example"); !ok {
		t.Fatalf("example agent did not compile: %+v", p.registry.Errors())
	}

	// Second init changes nothing and exits non-zero.
	before, _ := os.ReadFile(filepath.Join(a.Dir, ConfigFileName))
	a2 := &App{Dir: a.Dir, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	if code := a2.Main(context.Background(), []string{"init"}); code == 0 {
		t.Fatal("re-init must fail")
	}
	after, _ := os.ReadFile(filepath.Join(a.Dir, ConfigFileName))
	if string(before) != string(after) {
		t.Fatal("re-init modified nexus.yaml")
	}
}

func TestInitTargetsAPositionalDir(t *testing.T) {
	a, _, _ := newApp(t)
	if code := a.Main(context.Background(), []string{"init", "proj"}); code != 0 {
		t.Fatal("init <dir> failed")
	}
	if _, err := os.Stat(filepath.Join(a.Dir, "proj", ConfigFileName)); err != nil {
		t.Fatalf("nexus.yaml not in the named dir: %v", err)
	}
}

// ---- 8.3 run ----

func scaffold(t *testing.T, a *App, llmURL string) {
	t.Helper()
	if code := a.Main(context.Background(), []string{"init"}); code != 0 {
		t.Fatal("init failed")
	}
	// Point the scaffolded project at the fake upstream.
	cfgPath := filepath.Join(a.Dir, ConfigFileName)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(raw), "https://api.openai.com/v1", llmURL, 1)
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunPrintsAnswerAndJSONRecord(t *testing.T) {
	llm := fakeLLMServer(t, "To reset your password, open Settings and click Reset Password.")
	a, out, _ := newApp(t)
	scaffold(t, a, llm)

	if code := a.Main(context.Background(), []string{"run", "example", "how", "do", "I", "reset?"}); code != 0 {
		t.Fatalf("run exit %d; stdout=%s", code, out.String())
	}
	if !strings.Contains(out.String(), "open Settings") {
		t.Fatalf("answer not printed: %q", out.String())
	}

	out.Reset()
	if code := a.Main(context.Background(), []string{"run", "--json", "example", "reset?"}); code != 0 {
		t.Fatalf("run --json exit %d", code)
	}
	var rec struct {
		RunID   string `json:"run_id"`
		Agent   string `json:"agent"`
		Status  string `json:"status"`
		Answer  string `json:"answer"`
		Verdict string `json:"verdict"`
	}
	if err := json.Unmarshal(out.Bytes(), &rec); err != nil {
		t.Fatalf("stdout is not JSON: %s", out.String())
	}
	if rec.RunID == "" || rec.Agent != "example" || rec.Status != "succeeded" || rec.Verdict == "" || rec.Answer == "" {
		t.Fatalf("run record incomplete: %+v", rec)
	}
}

func TestRunExitCodes(t *testing.T) {
	llm := fakeLLMServer(t, "hello")
	t.Run("unknown agent", func(t *testing.T) {
		a, _, errBuf := newApp(t)
		scaffold(t, a, llm)
		if code := a.Main(context.Background(), []string{"run", "nope", "hi"}); code == 0 {
			t.Fatal("unknown agent must exit non-zero")
		}
		if !strings.Contains(errBuf.String(), "unknown agent") {
			t.Fatalf("error not on stderr: %q", errBuf.String())
		}
	})

	t.Run("missing arguments", func(t *testing.T) {
		a, _, _ := newApp(t)
		scaffold(t, a, llm)
		if code := a.Main(context.Background(), []string{"run", "example"}); code == 0 {
			t.Fatal("missing prompt must exit non-zero")
		}
	})

	t.Run("upstream failure", func(t *testing.T) {
		broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		t.Cleanup(broken.Close)
		a, _, _ := newApp(t)
		scaffold(t, a, broken.URL)
		if code := a.Main(context.Background(), []string{"run", "example", "hi"}); code == 0 {
			t.Fatal("a failed run must exit non-zero")
		}
	})

	t.Run("unknown verb", func(t *testing.T) {
		a, _, errBuf := newApp(t)
		if code := a.Main(context.Background(), []string{"frobnicate"}); code == 0 {
			t.Fatal("unknown verb must exit non-zero")
		}
		if !strings.Contains(errBuf.String(), "unknown command") {
			t.Fatalf("stderr: %q", errBuf.String())
		}
	})
}

// ---- 8.4 dev / serve wiring ----

func TestDevServesWithoutTokensOnLoopback(t *testing.T) {
	llm := fakeLLMServer(t, "hello there")
	a, _, _ := newApp(t)
	scaffold(t, a, llm)

	ready := make(chan string, 1)
	a.Ready = func(addr string) { ready <- addr }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan int, 1)
	go func() { done <- a.Main(ctx, []string{"dev", "--port", "0"}) }()

	var addr string
	select {
	case addr = <-ready:
	case <-time.After(15 * time.Second):
		t.Fatal("dev never bound an address")
	}

	// The API answers with no credentials at all.
	resp, err := http.Get("http://" + addr + "/api/agents")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/agents = %d", resp.StatusCode)
	}
	var body struct {
		Agents []struct{ Name string } `json:"agents"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Agents) != 1 || body.Agents[0].Name != "example" {
		t.Fatalf("discovered agents not served: %+v", body.Agents)
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("dev exited %d", code)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("dev did not shut down on cancel")
	}
}

func TestServeRefusesWithoutTokens(t *testing.T) {
	llm := fakeLLMServer(t, "hello")
	a, _, errBuf := newApp(t)
	scaffold(t, a, llm)
	if code := a.Main(context.Background(), []string{"serve", "--port", "0"}); code == 0 {
		t.Fatal("serve without tokens must exit non-zero")
	}
	if !strings.Contains(errBuf.String(), "token") {
		t.Fatalf("stderr should explain the missing tokens: %q", errBuf.String())
	}
}

func TestServeWithTokensRequiresAuth(t *testing.T) {
	llm := fakeLLMServer(t, "hello")
	a, _, _ := newApp(t)
	scaffold(t, a, llm)
	t.Setenv("NEXUS_TOKEN_TEST", "tok-abc")
	appendConfig(t, a.Dir, "tokens:\n  - env: NEXUS_TOKEN_TEST\n    tenant: default\n    scopes: [read, run]\n    agents: [\"*\"]\n")

	ready := make(chan string, 1)
	a.Ready = func(addr string) { ready <- addr }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.Main(ctx, []string{"serve", "--port", "0"})

	var addr string
	select {
	case addr = <-ready:
	case <-time.After(15 * time.Second):
		t.Fatal("serve never bound an address")
	}

	resp, err := http.Get("http://" + addr + "/api/agents")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("serve mode must require auth, got %d", resp.StatusCode)
	}

	req, _ := http.NewRequest("GET", "http://"+addr+"/api/agents", nil)
	req.Header.Set("Authorization", "Bearer tok-abc")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("configured token rejected: %d", resp.StatusCode)
	}
}

func appendConfig(t *testing.T, dir, extra string) {
	t.Helper()
	path := filepath.Join(dir, ConfigFileName)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("\n" + extra); err != nil {
		t.Fatal(err)
	}
}

func TestVersionAndHelp(t *testing.T) {
	a, out, _ := newApp(t)
	if code := a.Main(context.Background(), []string{"version"}); code != 0 {
		t.Fatal("version exit non-zero")
	}
	if !strings.Contains(out.String(), "test") {
		t.Fatalf("version output: %q", out.String())
	}
	out.Reset()
	if code := a.Main(context.Background(), nil); code != 0 {
		t.Fatal("bare invocation should print usage and exit 0")
	}
	if !strings.Contains(out.String(), "Usage:") {
		t.Fatalf("usage not printed: %q", out.String())
	}
}
