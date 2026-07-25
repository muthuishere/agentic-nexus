package obs_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/muthuishere/agentic-nexus/internal/obs"
)

// env builds a getenv function over a fixed map (no process env mutation, so
// these tests are parallel-safe and never read the real environment).
func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func TestConfigFromEnv(t *testing.T) {
	tests := []struct {
		name         string
		env          map[string]string
		wantEnabled  bool
		wantEndpoint string
		wantHeaders  []string
		wantService  string
		wantRatio    float64
		wantInsecure bool
	}{
		{
			name:        "empty environment disables export",
			env:         nil,
			wantEnabled: false,
			wantService: "agentic-nexus",
			wantRatio:   1,
		},
		{
			name:         "generic endpoint enables export",
			env:          map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://collector.example:4318"},
			wantEnabled:  true,
			wantEndpoint: "https://collector.example:4318",
			wantService:  "agentic-nexus",
			wantRatio:    1,
		},
		{
			name: "traces endpoint wins over the generic one",
			env: map[string]string{
				"OTEL_EXPORTER_OTLP_ENDPOINT":        "https://generic.example:4318",
				"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "https://traces.example:4318",
			},
			wantEnabled:  true,
			wantEndpoint: "https://traces.example:4318",
			wantService:  "agentic-nexus",
			wantRatio:    1,
		},
		{
			name: "headers are read by name only",
			env: map[string]string{
				"OTEL_EXPORTER_OTLP_ENDPOINT": "http://localhost:4318",
				"OTEL_EXPORTER_OTLP_HEADERS":  "api-key=REDACTED_IN_TEST,x-tenant=acme",
			},
			wantEnabled:  true,
			wantEndpoint: "http://localhost:4318",
			wantHeaders:  []string{"api-key", "x-tenant"},
			wantService:  "agentic-nexus",
			wantRatio:    1,
			wantInsecure: true,
		},
		{
			name: "service name, version and sample ratio are configurable",
			env: map[string]string{
				"OTEL_EXPORTER_OTLP_ENDPOINT": "https://c.example:4318",
				"OTEL_SERVICE_NAME":           "nexus-hub",
				"OTEL_TRACES_SAMPLER_ARG":     "0.25",
			},
			wantEnabled:  true,
			wantEndpoint: "https://c.example:4318",
			wantService:  "nexus-hub",
			wantRatio:    0.25,
		},
		{
			name: "explicit disable beats a configured endpoint",
			env: map[string]string{
				"OTEL_EXPORTER_OTLP_ENDPOINT": "https://c.example:4318",
				"OTEL_SDK_DISABLED":           "true",
			},
			wantEnabled: false,
			wantService: "agentic-nexus",
			wantRatio:   1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := obs.ConfigFromEnv(env(tc.env))
			if cfg.Enabled != tc.wantEnabled {
				t.Errorf("Enabled = %v, want %v", cfg.Enabled, tc.wantEnabled)
			}
			if cfg.Endpoint != tc.wantEndpoint {
				t.Errorf("Endpoint = %q, want %q", cfg.Endpoint, tc.wantEndpoint)
			}
			if cfg.ServiceName != tc.wantService {
				t.Errorf("ServiceName = %q, want %q", cfg.ServiceName, tc.wantService)
			}
			if cfg.SampleRatio != tc.wantRatio {
				t.Errorf("SampleRatio = %v, want %v", cfg.SampleRatio, tc.wantRatio)
			}
			if cfg.Insecure != tc.wantInsecure {
				t.Errorf("Insecure = %v, want %v", cfg.Insecure, tc.wantInsecure)
			}
			got := cfg.HeaderNames()
			if len(got) != len(tc.wantHeaders) {
				t.Fatalf("HeaderNames() = %v, want %v", got, tc.wantHeaders)
			}
			for i, name := range tc.wantHeaders {
				if got[i] != name {
					t.Errorf("HeaderNames()[%d] = %q, want %q", i, got[i], name)
				}
			}
		})
	}
}

// TestConfigNeverPrintsHeaderValues is the security guard: a header value is a
// credential, so no formatting of Config may reveal it.
func TestConfigNeverPrintsHeaderValues(t *testing.T) {
	const sentinel = "sentinel-value-must-not-appear"
	cfg := obs.ConfigFromEnv(env(map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": "https://c.example:4318",
		"OTEL_EXPORTER_OTLP_HEADERS":  "api-key=" + sentinel,
	}))
	for _, rendered := range []string{
		fmt.Sprint(cfg),
		fmt.Sprintf("%v", cfg),
		fmt.Sprintf("%s", cfg),
		fmt.Sprintf("%+v", cfg),
		cfg.String(),
	} {
		if strings.Contains(rendered, sentinel) {
			t.Fatalf("Config formatting leaked a header value: %q", rendered)
		}
		if !strings.Contains(rendered, "api-key") {
			t.Errorf("Config formatting should name the header: %q", rendered)
		}
	}
	// The name is observable, the value is not — but the exporter still gets it.
	if got := cfg.HeaderNames(); len(got) != 1 || got[0] != "api-key" {
		t.Errorf("HeaderNames() = %v", got)
	}
}

// TestSetupDisabledStartsNoExporter proves the no-op default end to end: with no
// endpoint configured, a full turn runs and NOTHING is exported.
func TestSetupDisabledStartsNoExporter(t *testing.T) {
	var hits int64
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt64(&hits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	// Endpoint deliberately NOT set — the collector must stay untouched.
	p, err := obs.Setup(context.Background(), obs.ConfigFromEnv(env(nil)))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if p.Enabled {
		t.Error("provider reports enabled with no endpoint configured")
	}
	if _, ok := p.TracerProvider.(noop.TracerProvider); !ok {
		t.Errorf("TracerProvider = %T, want the noop provider", p.TracerProvider)
	}

	b := obs.NewBridge(p.TracerProvider)
	ctx, turn := b.StartTurn(context.Background(), obs.TurnInfo{Agent: "alpha", RunID: "r1"})
	b.BeforeLLM(ctx, obs.LLMStart{Model: "gpt-x", Turn: 1})
	b.AfterLLM(ctx, obs.LLMEnd{Model: "gpt-x", Turn: 1, Response: openaiUsage(3, 2)})
	turn.End(obs.TurnOutcome{Turns: 1, Tokens: 5, Status: "succeeded"})

	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		t.Error("a disabled provider produced a recording span")
	}
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if n := atomic.LoadInt64(&hits); n != 0 {
		t.Fatalf("collector was contacted %d times with export disabled", n)
	}
}

// TestSetupEnabledExports is the mirror: with the endpoint configured, the same
// turn reaches the collector.
func TestSetupEnabledExports(t *testing.T) {
	hit := make(chan struct{}, 8)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/traces" {
			t.Errorf("unexpected export path %q", r.URL.Path)
		}
		select {
		case hit <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	cfg := obs.ConfigFromEnv(env(map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": collector.URL,
		"OTEL_SERVICE_NAME":           "nexus-test",
	}))
	if !cfg.Enabled || !cfg.Insecure {
		t.Fatalf("cfg = %v, want enabled+insecure for an http:// endpoint", cfg)
	}
	p, err := obs.Setup(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if !p.Enabled {
		t.Fatal("provider reports disabled with an endpoint configured")
	}

	b := obs.NewBridge(p.TracerProvider)
	ctx, turn := b.StartTurn(context.Background(), obs.TurnInfo{Agent: "alpha", RunID: "r1"})
	if !trace.SpanFromContext(ctx).IsRecording() {
		t.Error("enabled provider produced a non-recording span")
	}
	b.BeforeLLM(ctx, obs.LLMStart{Model: "gpt-x", Turn: 1})
	b.AfterLLM(ctx, obs.LLMEnd{Model: "gpt-x", Turn: 1, Response: openaiUsage(3, 2)})
	turn.End(obs.TurnOutcome{Turns: 1, Tokens: 5, Status: "succeeded"})

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Shutdown(shutCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	select {
	case <-hit:
	case <-time.After(3 * time.Second):
		t.Fatal("collector never received an export")
	}
}

// TestSetupZeroConfigIsSafe — a zero Config (nobody called ConfigFromEnv) is
// also a no-op, and Shutdown on it is safe.
func TestSetupZeroConfigIsSafe(t *testing.T) {
	p, err := obs.Setup(context.Background(), obs.Config{})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if p.Enabled {
		t.Error("zero config should be disabled")
	}
	if p.TracerProvider == nil {
		t.Fatal("TracerProvider must never be nil")
	}
	if err := p.Shutdown(context.Background()); err != nil {
		t.Errorf("Shutdown: %v", err)
	}
	// Second shutdown must also be safe.
	if err := p.Shutdown(context.Background()); err != nil {
		t.Errorf("second Shutdown: %v", err)
	}
}
