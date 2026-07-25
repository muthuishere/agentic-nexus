package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// CachedResponse is a cacheable, NON-streaming provider response. It holds only
// the body, the served model, a content type and the usage — never a request
// header, so a credential cannot reach the cache by construction.
type CachedResponse struct {
	Model            string    `json:"model"`
	Status           int       `json:"status"`
	ContentType      string    `json:"content_type"`
	Body             []byte    `json:"body"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	TotalTokens      int       `json:"total_tokens"`
	StoredAt         time.Time `json:"stored_at"`
	ExpiresAt        time.Time `json:"expires_at"`
}

func (c CachedResponse) usage() Usage {
	return Usage{PromptTokens: c.PromptTokens, CompletionTokens: c.CompletionTokens, TotalTokens: c.TotalTokens}
}

// ResponseCache is the exact-match LLM response cache.
//
// internal/store implements this over the llm_cache table keyed by the hash;
// Get MUST NOT return an entry whose expires_at is at or before now (expiry is
// enforced on read, so a missed sweep can never serve stale data).
type ResponseCache interface {
	Get(ctx context.Context, key string, now time.Time) (CachedResponse, bool, error)
	Put(ctx context.Context, key string, entry CachedResponse) error
}

// cacheKeyFields is the normalized request: the only things that make two calls
// "the same call". Tenant is included so a cache entry can never cross tenants.
type cacheKeyFields struct {
	Tenant      string          `json:"tenant"`
	Dialect     string          `json:"dialect"`
	Path        string          `json:"path"`
	Model       string          `json:"model"`
	Messages    json.RawMessage `json:"messages,omitempty"`
	Tools       json.RawMessage `json:"tools,omitempty"`
	Temperature json.RawMessage `json:"temperature,omitempty"`
	System      json.RawMessage `json:"system,omitempty"`
}

// CacheKey hashes the normalized request (model, messages, tools, temperature —
// plus tenant/dialect/path for isolation). Whitespace differences do not matter;
// anything semantic does.
func cacheKeyFor(tenant, dialect, path string, req normalizedRequest) string {
	f := cacheKeyFields{
		Tenant: tenant, Dialect: dialect, Path: path, Model: req.Model,
		Messages:    compactJSON(req.Messages),
		Tools:       compactJSON(req.Tools),
		Temperature: compactJSON(req.Temperature),
		System:      compactJSON(req.System),
	}
	raw, err := json.Marshal(f)
	if err != nil {
		// Marshal of this struct cannot fail on valid JSON inputs; degrade to a
		// key that will simply never hit rather than risking a false hit.
		return "nokey:" + fmt.Sprint(time.Now().UnixNano())
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func compactJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return raw
	}
	return json.RawMessage(buf.Bytes())
}

// MemoryCache is an in-memory ResponseCache (dev mode + tests).
type MemoryCache struct {
	mu sync.Mutex
	by map[string]CachedResponse
}

func NewMemoryCache() *MemoryCache {
	return &MemoryCache{by: make(map[string]CachedResponse)}
}

func (m *MemoryCache) Get(_ context.Context, key string, now time.Time) (CachedResponse, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.by[key]
	if !ok {
		return CachedResponse{}, false, nil
	}
	if !e.ExpiresAt.After(now) {
		delete(m.by, key)
		return CachedResponse{}, false, nil
	}
	return e, true, nil
}

func (m *MemoryCache) Put(_ context.Context, key string, entry CachedResponse) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.by[key] = entry
	return nil
}

// Len reports how many entries are held (tests + dev introspection).
func (m *MemoryCache) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.by)
}

// dumpForTest renders every entry so the leak test can scan the whole cache.
func (m *MemoryCache) dumpForTest() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var buf bytes.Buffer
	for k, v := range m.by {
		fmt.Fprintf(&buf, "%s => %+v\n", k, v)
	}
	return buf.String()
}
