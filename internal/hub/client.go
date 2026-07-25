package hub

// Node side of ADR 0002 decision 2: one verb joins the enterprise, and a node
// stays autonomous when the hub is unreachable. This file holds the reusable
// client logic; the `join` CLI verb (task 8.2) is a thin wrapper over Join +
// SaveConfig, and the runtime's run boundary is a thin wrapper over Reporter.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ErrHubUnavailable marks a TRANSIENT hub failure: a transport error, a
// timeout, or a 5xx/429 from the hub. It is never fatal to a local run — the
// receipt stays queued and reporting resumes when the hub returns. Errors that
// do NOT wrap it (a rejected credential, a malformed report) are terminal and
// retrying them would only spin.
var ErrHubUnavailable = errors.New("hub unavailable")

// NodeConfig is the node's local hub configuration. Token is the per-node
// credential minted at enrollment — a secret: the file is written 0600, the
// value is never logged, and the shared enrollment secret is NEVER stored here.
type NodeConfig struct {
	HubURL string `json:"hub_url"`
	Node   string `json:"node"`
	Tenant string `json:"tenant,omitempty"`
	Token  string `json:"token"`
}

// LoadConfig reads a node config written by SaveConfig.
func LoadConfig(path string) (NodeConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return NodeConfig{}, err
	}
	var cfg NodeConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return NodeConfig{}, fmt.Errorf("hub: parse %s: %w", path, err)
	}
	return cfg, nil
}

// SaveConfig writes the node config with owner-only permissions, creating the
// parent directory if needed. The write is atomic (temp file + rename) so a
// crash cannot leave a node holding half a credential.
func SaveConfig(path string, cfg NodeConfig) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	// Rename preserves the temp file's mode, but be explicit for the case where
	// path already existed with looser permissions.
	return os.Chmod(path, 0o600)
}

// JoinRequest is the input to Join.
type JoinRequest struct {
	// HubURL is the hub's base URL, e.g. https://nexus.corp.
	HubURL string
	// Node is this node's name, unique within the tenant.
	Node string
	// Secret is the shared ENROLLMENT secret, used on a first join or to
	// recover a node that lost its token (which rotates it). Optional when
	// ConfigPath already holds a per-node token for this hub and node.
	Secret string
	// Agents is the node's full current roster (replace-set).
	Agents []Agent
	// ConfigPath, when set, is read for an existing per-node token and written
	// with the resulting config.
	ConfigPath string
	// HTTP overrides the client (timeouts, proxies, test servers).
	HTTP *http.Client
}

// Join enrolls this node with the hub and returns the resulting NodeConfig,
// persisting it to ConfigPath when one is given. It prefers an already-stored
// per-node token over the enrollment secret, so re-running `join` after a
// roster change never needs the secret again and never rotates the credential.
func Join(ctx context.Context, req JoinRequest) (NodeConfig, error) {
	if strings.TrimSpace(req.HubURL) == "" {
		return NodeConfig{}, errors.New("hub: join needs a hub URL")
	}
	if strings.TrimSpace(req.Node) == "" {
		return NodeConfig{}, errors.New("hub: join needs a node name")
	}
	cfg := NodeConfig{HubURL: strings.TrimRight(req.HubURL, "/"), Node: req.Node}
	if req.ConfigPath != "" {
		if existing, err := LoadConfig(req.ConfigPath); err == nil &&
			existing.Node == req.Node && strings.TrimRight(existing.HubURL, "/") == cfg.HubURL {
			cfg.Token = existing.Token
			cfg.Tenant = existing.Tenant
		}
	}
	credential := cfg.Token
	if credential == "" {
		credential = req.Secret
	}
	if credential == "" {
		return NodeConfig{}, errors.New("hub: join needs an enrollment secret (none stored for this hub)")
	}

	body := EnrollRequest{Node: req.Node, Agents: req.Agents}
	var out EnrollResponse
	if err := call(ctx, req.HTTP, cfg.HubURL+"/enroll", credential, body, &out); err != nil {
		return NodeConfig{}, err
	}
	if out.NodeToken != "" {
		cfg.Token = out.NodeToken
	}
	if out.Tenant != "" {
		cfg.Tenant = out.Tenant
	}
	if cfg.Token == "" {
		return NodeConfig{}, errors.New("hub: enrollment returned no node token")
	}
	if req.ConfigPath != "" {
		if err := SaveConfig(req.ConfigPath, cfg); err != nil {
			return NodeConfig{}, fmt.Errorf("hub: persist node config: %w", err)
		}
	}
	return cfg, nil
}

const defaultBacklogLimit = 256

// Reporter pushes heartbeats and run receipts to the hub. Every method is
// safe for concurrent use and NONE of them is allowed to fail a local run: a
// hub outage leaves the receipt in a bounded in-memory backlog and returns an
// error wrapping ErrHubUnavailable for the caller to log.
type Reporter struct {
	cfg  NodeConfig
	http *http.Client

	mu      sync.Mutex
	backlog []RunReport
	limit   int
	hook    func(error)
}

// ReporterOption configures a Reporter.
type ReporterOption func(*Reporter)

// WithHTTPClient overrides the HTTP client used for hub calls.
func WithHTTPClient(c *http.Client) ReporterOption {
	return func(r *Reporter) {
		if c != nil {
			r.http = c
		}
	}
}

// WithBacklogLimit bounds the queued receipts kept during an outage; when full,
// the OLDEST receipt is dropped (fresh fleet state beats stale history, and the
// node's own run record is the durable copy).
func WithBacklogLimit(n int) ReporterOption {
	return func(r *Reporter) {
		if n > 0 {
			r.limit = n
		}
	}
}

// WithReportHook installs a callback invoked with the outcome of each Loop tick
// (nil on success). Intended for logging — it must never receive or print a
// credential.
func WithReportHook(f func(error)) ReporterOption {
	return func(r *Reporter) { r.hook = f }
}

// NewReporter builds a reporter for a joined node.
func NewReporter(cfg NodeConfig, opts ...ReporterOption) *Reporter {
	r := &Reporter{cfg: cfg, limit: defaultBacklogLimit}
	for _, o := range opts {
		o(r)
	}
	return r
}

// Backlog reports how many receipts are waiting for the hub to come back.
func (r *Reporter) Backlog() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.backlog)
}

// Pending returns a copy of the queued receipts, oldest first.
func (r *Reporter) Pending() []RunReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]RunReport, len(r.backlog))
	copy(out, r.backlog)
	return out
}

// Heartbeat tells the hub this node is alive.
func (r *Reporter) Heartbeat(ctx context.Context) error {
	return call(ctx, r.http, r.cfg.HubURL+"/heartbeat", r.cfg.Token, HeartbeatRequest{Node: r.cfg.Node}, nil)
}

// Enroll re-declares the node's roster (replace-set) using the per-node token.
func (r *Reporter) Enroll(ctx context.Context, agents []Agent) (EnrollResponse, error) {
	var out EnrollResponse
	err := call(ctx, r.http, r.cfg.HubURL+"/enroll", r.cfg.Token, EnrollRequest{Node: r.cfg.Node, Agents: agents}, &out)
	return out, err
}

// Report queues a run receipt and flushes the backlog. The local run has
// already happened; a returned error is for logging, never for failing the run.
func (r *Reporter) Report(ctx context.Context, run RunReport) error {
	run.Node = r.cfg.Node
	r.mu.Lock()
	r.backlog = append(r.backlog, run)
	if over := len(r.backlog) - r.limit; over > 0 {
		r.backlog = r.backlog[over:]
	}
	r.mu.Unlock()
	return r.Flush(ctx)
}

// Flush drains queued receipts oldest-first. A transient failure stops the
// drain and keeps the remaining receipts; a terminal rejection drops the
// offending receipt and continues, so one bad record cannot wedge the queue.
func (r *Reporter) Flush(ctx context.Context) error {
	var firstErr error
	for {
		r.mu.Lock()
		if len(r.backlog) == 0 {
			r.mu.Unlock()
			return firstErr
		}
		next := r.backlog[0]
		r.mu.Unlock()

		err := call(ctx, r.http, r.cfg.HubURL+"/runs", r.cfg.Token, next, nil)
		switch {
		case err == nil, !errors.Is(err, ErrHubUnavailable):
			// Delivered, or terminally rejected: either way it leaves the queue.
			r.mu.Lock()
			if len(r.backlog) > 0 {
				r.backlog = r.backlog[1:]
			}
			r.mu.Unlock()
			if err != nil && firstErr == nil {
				firstErr = err
			}
		default:
			if firstErr == nil {
				firstErr = err
			}
			return firstErr
		}
	}
}

// Loop heartbeats and drains the backlog every interval until ctx is done. It
// is the node's background reporting loop: it never returns an error, because a
// hub outage must not stop a node — outcomes go to the report hook.
func (r *Reporter) Loop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			err := r.Heartbeat(ctx)
			if ferr := r.Flush(ctx); err == nil {
				err = ferr
			}
			if r.hook != nil {
				r.hook(err)
			}
		}
	}
}

// call POSTs body to url with the bearer credential, decoding into out when
// non-nil. Transport errors and 5xx/429 wrap ErrHubUnavailable; other non-2xx
// statuses are terminal. The credential never appears in a returned error.
func call(ctx context.Context, hc *http.Client, url, credential string, body, out any) error {
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+credential)
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrHubUnavailable, endpoint(url), err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("hub: %s: bad response: %w", endpoint(url), err)
		}
		return nil
	case resp.StatusCode >= 500, resp.StatusCode == http.StatusTooManyRequests:
		return fmt.Errorf("%w: %s: status %d", ErrHubUnavailable, endpoint(url), resp.StatusCode)
	default:
		return fmt.Errorf("hub: %s: status %d: %s", endpoint(url), resp.StatusCode, hubError(raw))
	}
}

// endpoint trims a URL to its path so error text carries no query string that
// might have picked up a credential.
func endpoint(url string) string {
	if i := strings.Index(url, "?"); i >= 0 {
		url = url[:i]
	}
	return url
}

func hubError(raw []byte) string {
	var e errorResponse
	if err := json.Unmarshal(raw, &e); err == nil && e.Error != "" {
		return e.Error
	}
	return strings.TrimSpace(string(raw))
}
