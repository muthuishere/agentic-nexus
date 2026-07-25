package obs

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// The environment variables that configure export. Standard OTel names, so an
// operator's existing collector wiring works unchanged. Export is OFF unless an
// endpoint is set — there is no in-code default endpoint.
const (
	envEndpoint       = "OTEL_EXPORTER_OTLP_ENDPOINT"
	envTracesEndpoint = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	envHeaders        = "OTEL_EXPORTER_OTLP_HEADERS"
	envServiceName    = "OTEL_SERVICE_NAME"
	envServiceVersion = "OTEL_SERVICE_VERSION"
	envSamplerArg     = "OTEL_TRACES_SAMPLER_ARG"
	envDisabled       = "OTEL_SDK_DISABLED"
)

// defaultServiceName labels spans when OTEL_SERVICE_NAME is unset.
const defaultServiceName = "agentic-nexus"

// Config is the OTLP export configuration. Export is configuration, not code:
// nothing here is set in source, and a zero Config is a complete no-op.
//
// Header VALUES are credentials. They are held unexported, are never returned
// by any accessor, and Config's own String method redacts them — so a Config
// can be logged safely and only header NAMES are ever observable.
type Config struct {
	// Enabled is true only when an endpoint is configured and the SDK is not
	// explicitly disabled.
	Enabled bool
	// Endpoint is the OTLP/HTTP base URL (traces post to <endpoint>/v1/traces).
	Endpoint string
	// Insecure is derived from an http:// endpoint scheme.
	Insecure bool
	// ServiceName / ServiceVersion label the emitting process.
	ServiceName    string
	ServiceVersion string
	// SampleRatio is the parent-based ratio sampler argument (default 1).
	SampleRatio float64

	// headers carries the OTLP headers. Values NEVER leave this struct except
	// into the exporter itself.
	headers map[string]string
}

// ConfigFromEnv reads the configuration from getenv (nil ⇒ os.Getenv is NOT
// assumed; pass os.Getenv explicitly so tests never touch the process
// environment).
func ConfigFromEnv(getenv func(string) string) Config {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	cfg := Config{
		ServiceName:    firstNonEmpty(getenv(envServiceName), defaultServiceName),
		ServiceVersion: getenv(envServiceVersion),
		SampleRatio:    1,
		headers:        parseHeaders(getenv(envHeaders)),
	}
	if raw := strings.TrimSpace(getenv(envSamplerArg)); raw != "" {
		if r, err := strconv.ParseFloat(raw, 64); err == nil && r >= 0 && r <= 1 {
			cfg.SampleRatio = r
		}
	}

	endpoint := strings.TrimSpace(firstNonEmpty(getenv(envTracesEndpoint), getenv(envEndpoint)))
	disabled, _ := strconv.ParseBool(strings.TrimSpace(getenv(envDisabled)))
	if endpoint == "" || disabled {
		return cfg
	}
	cfg.Endpoint = endpoint
	cfg.Enabled = true
	if u, err := url.Parse(endpoint); err == nil && u.Scheme == "http" {
		cfg.Insecure = true
	}
	return cfg
}

// HeaderNames returns the configured header names, sorted. Names only — a value
// is never returned.
func (c Config) HeaderNames() []string {
	out := make([]string, 0, len(c.headers))
	for k := range c.headers {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// String renders the config with header values redacted. Implementing Stringer
// makes every %v / %s / %+v / Print of a Config safe by construction.
func (c Config) String() string {
	return fmt.Sprintf(
		"obs.Config{Enabled:%t Endpoint:%q Insecure:%t ServiceName:%q ServiceVersion:%q SampleRatio:%v HeaderNames:%v}",
		c.Enabled, c.Endpoint, c.Insecure, c.ServiceName, c.ServiceVersion, c.SampleRatio, c.HeaderNames())
}

// Provider is the process's tracer provider plus its shutdown. When export is
// disabled TracerProvider is the OTel no-op provider: no exporter, no batch
// processor, no goroutine, no sampling cost — runs behave identically.
type Provider struct {
	TracerProvider trace.TracerProvider
	Enabled        bool

	once     sync.Once
	shutdown func(context.Context) error
}

// Setup builds the Provider for cfg. A disabled config never constructs an
// exporter.
func Setup(ctx context.Context, cfg Config) (*Provider, error) {
	if !cfg.Enabled {
		return &Provider{TracerProvider: noop.NewTracerProvider()}, nil
	}

	opts := []otlptracehttp.Option{otlptracehttp.WithEndpointURL(cfg.Endpoint)}
	if cfg.Insecure {
		opts = append(opts, otlptracehttp.WithInsecure())
	}
	if len(cfg.headers) > 0 {
		opts = append(opts, otlptracehttp.WithHeaders(cfg.headers))
	}
	exporter, err := otlptracehttp.New(ctx, opts...)
	if err != nil {
		// Never wrap the config (or the headers) into the error text.
		return nil, fmt.Errorf("obs: build OTLP trace exporter: %w", err)
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SampleRatio))),
		sdktrace.WithResource(resourceFor(cfg)),
	)
	return &Provider{TracerProvider: tp, Enabled: true, shutdown: tp.Shutdown}, nil
}

// Shutdown flushes and stops the provider. Safe on a disabled provider and safe
// to call more than once.
func (p *Provider) Shutdown(ctx context.Context) error {
	if p == nil {
		return nil
	}
	var err error
	p.once.Do(func() {
		if p.shutdown != nil {
			err = p.shutdown(ctx)
		}
	})
	return err
}

// Bridge builds a tracing bridge on this provider.
func (p *Provider) Bridge() *Bridge {
	if p == nil {
		return NewBridge(nil)
	}
	return NewBridge(p.TracerProvider)
}

// resourceFor labels the emitting process. Only non-secret identity goes in.
func resourceFor(cfg Config) *resource.Resource {
	attrs := []attribute.KeyValue{semconv.ServiceName(cfg.ServiceName)}
	if cfg.ServiceVersion != "" {
		attrs = append(attrs, semconv.ServiceVersion(cfg.ServiceVersion))
	}
	r, err := resource.Merge(resource.Default(), resource.NewWithAttributes(semconv.SchemaURL, attrs...))
	if err != nil {
		return resource.NewWithAttributes(semconv.SchemaURL, attrs...)
	}
	return r
}

// parseHeaders parses the OTLP `key=value,key2=value2` header form. Values are
// kept only inside the returned map; nothing logs or returns them.
func parseHeaders(raw string) map[string]string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	out := map[string]string{}
	for _, pair := range strings.Split(raw, ",") {
		k, v, ok := strings.Cut(pair, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			continue
		}
		out[k] = strings.TrimSpace(v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
