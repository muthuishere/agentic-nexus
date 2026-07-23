// Spike S1 (ADR 0002): LLM gateway — a reverse proxy in front of a real
// provider. It strips the caller's bearer token (which is a NODE token, not a
// provider key), injects the server-side provider key from an env var, enforces
// a per-token request budget, and records one audit row per call.
//
// The point being proven: a toolnexus agent needs ZERO code changes — only a
// BaseURL — to run through this gateway.
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// openAIPrefix is the hub-side mount point (ADR 0002 decision 1). The toolnexus
// openai dialect appends /chat/completions to its BaseURL, so an enrolled agent
// sets BaseURL = <gateway>/llm/openai/v1 and everything lines up.
const openAIPrefix = "/llm/openai/v1"

// AuditRow is one metered call.
type AuditRow struct {
	Token      string // caller's node token (never the provider key)
	Model      string // model requested, parsed from the body
	Path       string // upstream-relative path, e.g. /chat/completions
	TokensUsed int    // usage.total_tokens from the response, 0 if unparseable
	At         time.Time
}

// Gateway is the spike's hub LLM service: proxy + key injection + budget + audit.
type Gateway struct {
	// UpstreamBase is the real provider's base URL (an httptest server here).
	UpstreamBase *url.URL
	// KeyEnv NAMES the env var holding the provider key. The key value is read
	// at request time and never stored on the struct.
	KeyEnv string
	// BudgetPerToken is the max number of upstream requests per bearer token.
	BudgetPerToken int

	mu     sync.Mutex
	counts map[string]int
	audit  []*AuditRow
}

// New builds a Gateway.
func New(upstream string, keyEnv string, budgetPerToken int) (*Gateway, error) {
	u, err := url.Parse(upstream)
	if err != nil {
		return nil, err
	}
	return &Gateway{UpstreamBase: u, KeyEnv: keyEnv, BudgetPerToken: budgetPerToken, counts: map[string]int{}}, nil
}

// Audit returns a copy of the audit log.
func (g *Gateway) Audit() []AuditRow {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]AuditRow, len(g.audit))
	for i, r := range g.audit {
		out[i] = *r
	}
	return out
}

// Count returns the request count charged to a token.
func (g *Gateway) Count(token string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.counts[token]
}

type ctxKey int

const auditKey ctxKey = 0

// Handler returns the gateway's http.Handler, serving /llm/openai/v1/...
func (g *Gateway) Handler() http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(g.UpstreamBase)
			pr.Out.URL.Path = strings.TrimPrefix(pr.In.URL.Path, openAIPrefix)
			// Strip the caller's auth; inject the server-side provider key.
			// Env-only, read per request, never stored (ADR 0002 decision 1).
			pr.Out.Header.Set("Authorization", "Bearer "+os.Getenv(g.KeyEnv))
		},
		ModifyResponse: func(resp *http.Response) error {
			row, _ := resp.Request.Context().Value(auditKey).(*AuditRow)
			if row == nil {
				return nil
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				return err
			}
			resp.Body = io.NopCloser(bytes.NewReader(body))
			var parsed struct {
				Usage struct {
					TotalTokens int `json:"total_tokens"`
				} `json:"usage"`
			}
			if json.Unmarshal(body, &parsed) == nil {
				g.mu.Lock()
				row.TokensUsed = parsed.Usage.TotalTokens
				g.mu.Unlock()
			}
			return nil
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc(openAIPrefix+"/", func(w http.ResponseWriter, r *http.Request) {
		token := bearer(r)
		if token == "" {
			http.Error(w, `{"error":"missing bearer token"}`, http.StatusUnauthorized)
			return
		}

		// Budget gate: in-memory counter, 429 when exceeded.
		g.mu.Lock()
		g.counts[token]++
		over := g.counts[token] > g.BudgetPerToken
		g.mu.Unlock()
		if over {
			http.Error(w, `{"error":"token budget exceeded"}`, http.StatusTooManyRequests)
			return
		}

		// Read the body once to parse the model for the audit row, then restore it.
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, `{"error":"bad body"}`, http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &req)

		row := &AuditRow{
			Token: token,
			Model: req.Model,
			Path:  strings.TrimPrefix(r.URL.Path, openAIPrefix),
			At:    time.Now(),
		}
		g.mu.Lock()
		g.audit = append(g.audit, row)
		g.mu.Unlock()

		proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), auditKey, row)))
	})
	return mux
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	return ""
}
