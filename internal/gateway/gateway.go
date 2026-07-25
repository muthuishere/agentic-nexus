// Package gateway is the hub's LLM API (ADR 0002 decision 1, design D4): a
// reverse proxy with a ledger. It strips the caller's credential, enforces the
// caller's model allowlist and budgets, optionally serves from an exact-match
// response cache, injects the real provider credential read from an environment
// variable NAME at the moment of use, proxies to the provider, and meters what
// came back — one audit row and one cost-ledger row per call, denials and cache
// hits included.
//
// Two hard rules come from S1's friction (ADR 0002 "Friction found"):
//
//   - a denial is TERMINAL (403 + machine-readable reason), never a 429 —
//     toolnexus retries 429s and would re-charge the meter (friction #3);
//   - credential injection is per dialect — anthropic uses x-api-key, not
//     Authorization: Bearer (friction #2).
//
// Security invariant of this package: the provider credential value exists only
// in the process environment and in the outbound request header. It is never
// stored on a struct, written to an audit/ledger/cache row, logged, or included
// in an error or response body.
package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/notify"
)

// Request headers the node sets for attribution, and response headers the
// gateway sets so a client can classify the outcome without parsing a body.
const (
	HeaderAgent     = "X-Nexus-Agent"
	HeaderNode      = "X-Nexus-Node"
	HeaderDenied    = "X-Nexus-Denied"
	HeaderRetryable = "X-Nexus-Retryable"
	HeaderCache     = "X-Nexus-Cache"
)

// defaults
const (
	defaultMaxBodyBytes   int64 = 8 << 20
	defaultAttemptTimeout       = 120 * time.Second
)

// Config wires the gateway. Tokens, Policies, Upstreams, Audit and Ledger are
// required: a gateway holding provider credentials is never allowed to run
// unauthenticated or unaudited.
type Config struct {
	// Tokens is the M0 identity store — the gateway does NOT define a second
	// token model (tenant, scopes and the agent allowlist all come from here).
	Tokens *authz.Store
	// Policies resolves gateway policy (allowlist, budgets, cache, fallbacks).
	Policies PolicyStore
	// Upstreams maps a dialect name (DialectOpenAI / DialectAnthropic) to the
	// provider endpoint and the NAME of the env var holding its credential.
	Upstreams map[string]Upstream

	Audit   AuditWriter
	Ledger  LedgerWriter
	Budgets BudgetStore   // nil ⇒ in-memory
	Cache   ResponseCache // nil ⇒ in-memory
	Prices  map[string]Price

	// Scope required to use the gateway (default authz.ScopeRun).
	Scope authz.Scope
	// AttemptTimeout bounds one upstream attempt (default 120s).
	AttemptTimeout time.Duration
	// MaxBodyBytes bounds the request body (default 8 MiB).
	MaxBodyBytes int64

	// Notify, when set, is called on a TERMINAL budget denial — a func rather
	// than a dispatcher so the gateway cannot be slowed or failed by a notifier.
	Notify func(notify.Event)

	Client *http.Client
	Now    func() time.Time
	Logf   func(format string, args ...any)
}

// Gateway serves the OpenAI- and Anthropic-dialect endpoints.
//
// Note what is absent: no provider credential field. Only Upstream.KeyEnv (a
// variable NAME) is held.
type Gateway struct {
	cfg      Config
	client   *http.Client
	dialects map[string]dialect
}

// New validates the config and builds a Gateway.
func New(cfg Config) (*Gateway, error) {
	if cfg.Tokens == nil {
		return nil, errors.New("gateway: Tokens (authz store) is required — the gateway holds provider keys and is never unauthenticated")
	}
	if cfg.Policies == nil {
		return nil, errors.New("gateway: Policies is required")
	}
	if len(cfg.Upstreams) == 0 {
		return nil, errors.New("gateway: at least one upstream dialect is required")
	}
	if cfg.Audit == nil || cfg.Ledger == nil {
		return nil, errors.New("gateway: Audit and Ledger writers are required — every call must be metered")
	}
	byName := make(map[string]dialect, len(dialects))
	for _, d := range dialects {
		byName[d.name] = d
	}
	for name, up := range cfg.Upstreams {
		if _, ok := byName[name]; !ok {
			return nil, fmt.Errorf("gateway: unknown dialect %q", name)
		}
		if up.BaseURL == "" || up.KeyEnv == "" {
			return nil, fmt.Errorf("gateway: dialect %q needs both BaseURL and KeyEnv (the env var NAME, not a key)", name)
		}
	}
	if cfg.Budgets == nil {
		cfg.Budgets = NewMemoryBudgets()
	}
	if cfg.Cache == nil {
		cfg.Cache = NewMemoryCache()
	}
	if cfg.Scope == "" {
		cfg.Scope = authz.ScopeRun
	}
	if cfg.AttemptTimeout <= 0 {
		cfg.AttemptTimeout = defaultAttemptTimeout
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = defaultMaxBodyBytes
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	client := cfg.Client
	if client == nil {
		client = &http.Client{}
	}
	return &Gateway{cfg: cfg, client: client, dialects: byName}, nil
}

func (g *Gateway) logf(format string, args ...any) {
	if g.cfg.Logf != nil {
		g.cfg.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// Handler returns the gateway routes, each behind the M0 authz middleware.
func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	g.Mount(mux)
	return mux
}

// Mount registers the gateway routes on an existing mux (how internal/server
// wires it into the platform route table).
func (g *Gateway) Mount(mux *http.ServeMux) {
	auth := authz.Authorize(g.cfg.Tokens, g.cfg.Scope, false)
	for name := range g.cfg.Upstreams {
		d := g.dialects[name]
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			g.serve(w, r, d)
		})
		mux.Handle(d.prefix+"/", auth(h))
	}
}

// call is the mutable state of one gateway request.
type call struct {
	row   AuditRow
	start time.Time
}

func (g *Gateway) serve(w http.ResponseWriter, r *http.Request, d dialect) {
	now := g.cfg.Now()
	id, ok := authz.IdentityFrom(r.Context())
	if !ok {
		// Unreachable through Mount (authz runs first); belt and braces.
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}

	c := &call{start: time.Now(), row: AuditRow{
		At:      now,
		Tenant:  id.Tenant,
		Token:   id.Token.Token,
		Agent:   r.Header.Get(HeaderAgent),
		Node:    r.Header.Get(HeaderNode),
		Dialect: d.name,
		Path:    strings.TrimPrefix(r.URL.Path, d.prefix),
	}}

	// Attribution must be permitted by the SAME allowlist the rest of the
	// platform uses (internal/authz) — no second model.
	if c.row.Agent != "" && !id.Token.AllowsAgent(c.row.Agent) {
		g.deny(w, r, c, ReasonAgentNotPermitted, "agent not permitted for this token")
		return
	}

	policy, ok, err := g.cfg.Policies.Policy(r.Context(), id.Tenant, id.Token.Token)
	if err != nil {
		g.fail(w, r, c, http.StatusInternalServerError, ReasonNoPolicy, "policy lookup failed")
		return
	}
	if !ok {
		g.deny(w, r, c, ReasonNoPolicy, "no gateway policy for this token")
		return
	}

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, g.cfg.MaxBodyBytes))
	if err != nil {
		g.deny(w, r, c, ReasonBadRequest, "request body could not be read")
		return
	}
	req, err := normalize(raw)
	if err != nil {
		g.deny(w, r, c, ReasonBadRequest, "request body is not a JSON object")
		return
	}
	c.row.RequestedModel = req.Model
	c.row.Streamed = req.Stream

	if req.Model == "" {
		g.deny(w, r, c, ReasonModelMissing, "request has no model")
		return
	}
	if !policy.AllowsModel(req.Model) {
		g.deny(w, r, c, ReasonModelNotAllowed, "model not allowlisted for this token")
		return
	}

	// Budgets: checked BEFORE any upstream call, so an over-budget request costs
	// nothing and cannot be re-charged by a client retry.
	for _, s := range g.subjects(policy, c.row) {
		usage, err := g.cfg.Budgets.Usage(r.Context(), s.subj, s.limit.windowStart(now))
		if err != nil {
			g.fail(w, r, c, http.StatusInternalServerError, ReasonBudgetExceeded, "budget lookup failed")
			return
		}
		if s.limit.exceeds(usage) {
			c.row.BudgetSubject = string(s.subj.Kind)
			if g.cfg.Notify != nil {
				// Only the terminal denial notifies — never the lookup-failure
				// path above, which is our fault, not the caller's budget.
				g.cfg.Notify(notify.BudgetBreached(id.Tenant, c.row.Agent, c.row.BudgetSubject,
					string(s.subj.Kind)+" budget exhausted for this window"))
			}
			g.deny(w, r, c, ReasonBudgetExceeded, string(s.subj.Kind)+" budget exhausted for this window")
			return
		}
	}

	// Cache (opt-in per token; streaming is never cached).
	cacheable := policy.CacheTTL > 0 && !req.Stream
	var cacheKey string
	if cacheable {
		cacheKey = cacheKeyFor(id.Tenant, d.name, c.row.Path, req)
		entry, hit, err := g.cfg.Cache.Get(r.Context(), cacheKey, now)
		if err != nil {
			g.logf("gateway: cache read failed: %v", err)
		} else if hit {
			g.serveFromCache(w, r, c, policy, entry, cacheKey)
			return
		}
	}

	g.proxy(w, r, c, d, policy, req, raw, cacheable, cacheKey)
}

// subjectLimit pairs a budget subject with the limit that applies to it.
type subjectLimit struct {
	subj  BudgetSubject
	limit BudgetLimit
}

func (g *Gateway) subjects(p Policy, row AuditRow) []subjectLimit {
	var out []subjectLimit
	if p.TokenBudget != nil && p.TokenBudget.Window > 0 {
		out = append(out, subjectLimit{
			subj:  BudgetSubject{Kind: SubjectToken, Tenant: row.Tenant, ID: row.Token},
			limit: *p.TokenBudget,
		})
	}
	if p.AgentBudget != nil && p.AgentBudget.Window > 0 && row.Agent != "" {
		out = append(out, subjectLimit{
			subj:  BudgetSubject{Kind: SubjectAgent, Tenant: row.Tenant, ID: row.Agent},
			limit: *p.AgentBudget,
		})
	}
	return out
}

// charge records usage against every budget subject that applies.
func (g *Gateway) charge(ctx context.Context, p Policy, row AuditRow, now time.Time, u Usage, costUSD float64) {
	delta := BudgetUsage{Requests: 1, Tokens: u.Total(), CostUSD: costUSD}
	for _, s := range g.subjects(p, row) {
		if err := g.cfg.Budgets.Charge(ctx, s.subj, s.limit.windowStart(now), delta); err != nil {
			g.logf("gateway: budget charge failed for %s %s: %v", s.subj.Kind, s.subj.ID, err)
		}
	}
}

// ---- upstream ------------------------------------------------------------

func (g *Gateway) proxy(w http.ResponseWriter, r *http.Request, c *call, d dialect, policy Policy, req normalizedRequest, raw []byte, cacheable bool, cacheKey string) {
	candidates := policy.candidates(req.Model)

	var (
		resp    *http.Response
		served  string
		lastErr error
	)
	for _, model := range candidates {
		body := raw
		if model != req.Model {
			rewritten, err := req.withModel(model)
			if err != nil {
				lastErr = err
				continue
			}
			body = rewritten
		}
		up := g.upstreamFor(d, policy, model)
		attemptStart := time.Now()
		got, err := g.attempt(r, d, up, body)
		attempt := Attempt{Model: model, DurationMS: time.Since(attemptStart).Milliseconds()}
		if err != nil {
			// Errors here are transport/timeout/misconfiguration. They never
			// carry the credential (it only ever lives in a header we set).
			attempt.Error = redactedError(err)
			c.row.Attempts = append(c.row.Attempts, attempt)
			lastErr = err
			served = model
			continue
		}
		attempt.Status = got.StatusCode
		c.row.Attempts = append(c.row.Attempts, attempt)
		served = model
		// Advance ONLY on an upstream 5xx (a 4xx is a bad request, and a bad
		// request is bad at every provider — design D4).
		if got.StatusCode >= 500 {
			lastErr = fmt.Errorf("upstream status %d", got.StatusCode)
			resp = got
			if isLast(candidates, model) {
				break
			}
			drain(got)
			resp = nil
			continue
		}
		resp = got
		lastErr = nil
		break
	}

	c.row.Model = served

	if resp == nil {
		// Every candidate failed before producing a response (timeout, dial
		// error, missing credential env var).
		status := http.StatusBadGateway
		reason := ReasonUpstreamUnavailable
		if errors.Is(lastErr, errNoProviderKey) {
			status = http.StatusInternalServerError
			reason = ReasonProviderKeyMissing
		}
		g.fail(w, r, c, status, reason, "no upstream candidate could serve the request")
		return
	}
	defer resp.Body.Close()

	if isStream(resp) {
		g.streamThrough(w, r, c, d, policy, resp)
		return
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		g.fail(w, r, c, http.StatusBadGateway, ReasonUpstreamUnavailable, "upstream body could not be read")
		return
	}
	if resp.StatusCode >= 400 {
		// A provider that echoes the request's Authorization header back in its
		// error body must not hand the credential to a node that is never
		// allowed to hold one. Scrubbing happens before the body is relayed,
		// metered, or cached.
		body = scrubSecret(body, g.upstreamFor(d, policy, served).KeyEnv)
	}
	u := d.usage(body)
	c.row.Status = resp.StatusCode
	c.row.Outcome = OutcomeOK
	switch {
	case resp.StatusCode >= 500:
		c.row.Outcome = OutcomeError
		c.row.Reason = ReasonUpstreamUnavailable
	case resp.StatusCode >= 400:
		c.row.Outcome = OutcomeError
		c.row.Reason = ReasonUpstreamError
	}
	g.record(r.Context(), c, policy, u)

	copyHeaders(w.Header(), resp.Header)
	if cacheable && resp.StatusCode == http.StatusOK {
		now := g.cfg.Now()
		entry := CachedResponse{
			Model: served, Status: resp.StatusCode,
			ContentType:      resp.Header.Get("Content-Type"),
			Body:             body,
			PromptTokens:     u.PromptTokens,
			CompletionTokens: u.CompletionTokens,
			TotalTokens:      u.TotalTokens,
			StoredAt:         now,
			ExpiresAt:        now.Add(policy.CacheTTL),
		}
		if err := g.cfg.Cache.Put(r.Context(), cacheKey, entry); err != nil {
			g.logf("gateway: cache write failed: %v", err)
		}
		w.Header().Set(HeaderCache, "miss")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

// errNoProviderKey means the env var naming the credential is unset or empty.
// Note the sentinel carries the variable NAME only — never a value.
var errNoProviderKey = errors.New("provider credential env var is empty")

// attempt performs one upstream call. This is the ONLY place a credential value
// is touched: read from the environment, written to the outbound header, and
// left to be garbage-collected with the request.
func (g *Gateway) attempt(r *http.Request, d dialect, up Upstream, body []byte) (*http.Response, error) {
	key := os.Getenv(up.KeyEnv)
	if key == "" {
		return nil, fmt.Errorf("%w: %s", errNoProviderKey, up.KeyEnv)
	}
	target := strings.TrimSuffix(up.BaseURL, "/") + strings.TrimPrefix(r.URL.Path, d.prefix)
	if q := r.URL.RawQuery; q != "" {
		target += "?" + q
	}
	ctx, cancel := context.WithTimeout(r.Context(), g.cfg.AttemptTimeout)
	out, err := http.NewRequestWithContext(ctx, r.Method, target, bytes.NewReader(body))
	if err != nil {
		cancel()
		return nil, err
	}
	// Only allowlisted caller headers travel; the caller's Authorization is
	// dropped here by construction, not by deletion.
	for _, h := range forwardedHeaders {
		if v := r.Header.Get(h); v != "" {
			out.Header.Set(h, v)
		}
	}
	d.inject(out.Header, key)
	resp, err := g.client.Do(out)
	if err != nil {
		cancel()
		return nil, err
	}
	// The response body is read by the caller; cancel when it is closed.
	resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

func (g *Gateway) upstreamFor(d dialect, p Policy, model string) Upstream {
	if up, ok := p.Routes[model]; ok && up.BaseURL != "" && up.KeyEnv != "" {
		return up
	}
	return g.cfg.Upstreams[d.name]
}

// streamThrough relays an SSE response, flushing frame by frame, and sniffs the
// usage frame so a streamed turn is still metered. Streams are never cached.
func (g *Gateway) streamThrough(w http.ResponseWriter, r *http.Request, c *call, d dialect, policy Policy, resp *http.Response) {
	copyHeaders(w.Header(), resp.Header)
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)

	c.row.Status = resp.StatusCode
	c.row.Outcome = OutcomeOK
	c.row.Streamed = true

	var u Usage
	br := bufio.NewReader(resp.Body)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			if _, werr := w.Write(line); werr != nil {
				break
			}
			if payload, ok := sseData(line); ok {
				u = u.merge(d.usage(payload))
			}
			if flusher != nil && (len(bytes.TrimSpace(line)) == 0) {
				flusher.Flush()
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				c.row.Outcome = OutcomeError
				c.row.Reason = ReasonUpstreamUnavailable
			}
			break
		}
	}
	if flusher != nil {
		flusher.Flush()
	}
	g.record(r.Context(), c, policy, u)
}

// sseData extracts the JSON payload of a `data:` line, if any.
func sseData(line []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(line)
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return nil, false
	}
	payload := bytes.TrimSpace(trimmed[len("data:"):])
	if len(payload) == 0 || payload[0] != '{' {
		return nil, false
	}
	return payload, true
}

func isStream(resp *http.Response) bool {
	return strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
}

func isLast(candidates []string, model string) bool {
	return len(candidates) > 0 && candidates[len(candidates)-1] == model
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
}

func copyHeaders(dst, src http.Header) {
	for _, h := range responseHeaders {
		if v := src.Get(h); v != "" {
			dst.Set(h, v)
		}
	}
}

// ---- cache hits ----------------------------------------------------------

func (g *Gateway) serveFromCache(w http.ResponseWriter, r *http.Request, c *call, policy Policy, entry CachedResponse, cacheKey string) {
	c.row.Model = entry.Model
	if c.row.Model == "" {
		c.row.Model = c.row.RequestedModel
	}
	c.row.Status = entry.Status
	if c.row.Status == 0 {
		c.row.Status = http.StatusOK
	}
	c.row.Outcome = OutcomeCacheHit
	c.row.CacheHit = true
	c.row.CacheKey = cacheKey
	// A hit is metered as a hit: token counts are reported, cost is zero.
	u := entry.usage()
	c.row.PromptTokens = u.PromptTokens
	c.row.CompletionTokens = u.CompletionTokens
	c.row.TotalTokens = u.Total()
	c.row.CostUSD = 0
	c.row.DurationMS = time.Since(c.start).Milliseconds()
	g.write(r.Context(), c.row)
	// Charge the request against the budget, but no tokens and no cost — the
	// hit consumed nothing upstream.
	g.charge(r.Context(), policy, c.row, g.cfg.Now(), Usage{}, 0)

	if entry.ContentType != "" {
		w.Header().Set("Content-Type", entry.ContentType)
	}
	w.Header().Set(HeaderCache, "hit")
	w.WriteHeader(c.row.Status)
	_, _ = w.Write(entry.Body)
}

// ---- denials, failures, metering ----------------------------------------

// denialBody is the machine-readable terminal denial. `retryable:false` is the
// contract that stops a client burning its retry tiers (ADR 0002 friction #3).
type denialBody struct {
	Error struct {
		Type      string `json:"type"`
		Code      string `json:"code"`
		Message   string `json:"message"`
		Retryable bool   `json:"retryable"`
	} `json:"error"`
}

// deny answers 403 — terminal, machine-readable — and audits the refusal.
// No upstream call has happened, and none will.
func (g *Gateway) deny(w http.ResponseWriter, r *http.Request, c *call, reason, message string) {
	g.fail(w, r, c, http.StatusForbidden, reason, message)
}

// fail writes a terminal error response with a machine-readable reason and
// audits it. message is gateway-authored text; provider responses and provider
// credentials never reach it.
func (g *Gateway) fail(w http.ResponseWriter, r *http.Request, c *call, status int, reason, message string) {
	c.row.Status = status
	c.row.Reason = reason
	if c.row.Outcome == "" {
		if status == http.StatusForbidden {
			c.row.Outcome = OutcomeDenied
		} else {
			c.row.Outcome = OutcomeError
		}
	}
	c.row.DurationMS = time.Since(c.start).Milliseconds()
	g.write(r.Context(), c.row)

	var body denialBody
	body.Error.Type = "nexus_gateway_denied"
	if c.row.Outcome == OutcomeError {
		body.Error.Type = "nexus_gateway_error"
	}
	body.Error.Code = reason
	body.Error.Message = message
	body.Error.Retryable = false

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(HeaderDenied, reason)
	w.Header().Set(HeaderRetryable, "false")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// record finalizes a proxied call: usage, cost, budget charge, audit + ledger.
func (g *Gateway) record(ctx context.Context, c *call, policy Policy, u Usage) {
	c.row.PromptTokens = u.PromptTokens
	c.row.CompletionTokens = u.CompletionTokens
	c.row.TotalTokens = u.Total()
	c.row.CostUSD = cost(g.cfg.Prices, c.row.Model, u)
	c.row.DurationMS = time.Since(c.start).Milliseconds()
	g.write(ctx, c.row)
	g.charge(ctx, policy, c.row, g.cfg.Now(), u, c.row.CostUSD)
}

// write persists the audit row and its cost-ledger projection. A store failure
// is logged, never returned to the caller — but it is never silent either.
func (g *Gateway) write(ctx context.Context, row AuditRow) {
	if err := g.cfg.Audit.WriteAudit(ctx, row); err != nil {
		g.logf("gateway: audit write failed (tenant=%s agent=%s outcome=%s): %v", row.Tenant, row.Agent, row.Outcome, err)
	}
	if err := g.cfg.Ledger.WriteCost(ctx, row.ledger()); err != nil {
		g.logf("gateway: cost ledger write failed (tenant=%s agent=%s outcome=%s): %v", row.Tenant, row.Agent, row.Outcome, err)
	}
}

// scrubSecret removes the credential named by keyEnv from bytes that are about
// to be relayed or persisted. The value is read here and dropped immediately;
// nothing retains it.
func scrubSecret(b []byte, keyEnv string) []byte {
	key := os.Getenv(keyEnv)
	if key == "" || !bytes.Contains(b, []byte(key)) {
		return b
	}
	return bytes.ReplaceAll(b, []byte(key), []byte("[redacted]"))
}

// redactedError renders a transport error for the audit row. Transport errors
// contain the URL and the cause, never a header value — but we strip anything
// that looks like a credential-bearing query parameter defensively.
func redactedError(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, "?"); i >= 0 {
		msg = msg[:i] + "?<redacted>"
	}
	return msg
}

// ---- request normalization ----------------------------------------------

// normalizedRequest is the parsed request: the fields that identify a call for
// the cache and the allowlist, plus the whole body so a fallback candidate can
// be substituted without reformatting the caller's payload semantics.
type normalizedRequest struct {
	Model  string
	Stream bool

	Messages    json.RawMessage
	Tools       json.RawMessage
	Temperature json.RawMessage
	System      json.RawMessage

	fields map[string]json.RawMessage
}

func normalize(raw []byte) (normalizedRequest, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return normalizedRequest{}, err
	}
	req := normalizedRequest{
		fields:      fields,
		Messages:    fields["messages"],
		Tools:       fields["tools"],
		Temperature: fields["temperature"],
		System:      fields["system"],
	}
	if v, ok := fields["model"]; ok {
		_ = json.Unmarshal(v, &req.Model)
	}
	if v, ok := fields["stream"]; ok {
		_ = json.Unmarshal(v, &req.Stream)
	}
	return req, nil
}

// withModel re-encodes the request with a different model (a fallback candidate).
func (n normalizedRequest) withModel(model string) ([]byte, error) {
	out := make(map[string]json.RawMessage, len(n.fields)+1)
	for k, v := range n.fields {
		out[k] = v
	}
	encoded, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}
	out["model"] = encoded
	return json.Marshal(out)
}
