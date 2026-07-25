package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestProviderCredentialNeverLeaks is the security assertion of this package:
// the provider key value reaches the UPSTREAM and nothing else. It must not
// appear in an audit row, a ledger row, a cache entry, a response body, a
// response header, or a log line — on the success path or any failure path.
func TestProviderCredentialNeverLeaks(t *testing.T) {
	paths := []struct {
		name       string
		policy     Policy
		body       string
		upstream   http.HandlerFunc
		wantStatus int
	}{
		{
			name:   "success",
			policy: Policy{Models: []string{"*"}, CacheTTL: time.Minute},
			body:   `{"model":"gpt-4o-mini","messages":[]}`,
			upstream: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(openAIResponse))
			},
			wantStatus: http.StatusOK,
		},
		{
			name:       "denied",
			policy:     Policy{Models: []string{"only-this"}},
			body:       `{"model":"gpt-4o-mini","messages":[]}`,
			upstream:   func(w http.ResponseWriter, r *http.Request) { t.Error("upstream must not be called") },
			wantStatus: http.StatusForbidden,
		},
		{
			name:   "upstream error echoes provider body",
			policy: Policy{Models: []string{"*"}},
			body:   `{"model":"gpt-4o-mini","messages":[]}`,
			upstream: func(w http.ResponseWriter, r *http.Request) {
				// A hostile/naive provider echoing the credential back must not
				// get it persisted by us either.
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprintf(w, `{"error":{"message":"bad key %s"}}`, r.Header.Get("Authorization"))
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "provider key env var unset",
			policy:     Policy{Models: []string{"*"}},
			body:       `{"model":"gpt-4o-mini","messages":[]}`,
			upstream:   func(w http.ResponseWriter, r *http.Request) { t.Error("upstream must not be called") },
			wantStatus: http.StatusInternalServerError,
		},
	}

	for _, tc := range paths {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			h := newHarness(t, tc.policy, tc.upstream, func(c *Config) {
				c.Logf = func(format string, args ...any) {
					fmt.Fprintf(&logs, format+"\n", args...)
				}
			})
			if tc.name == "provider key env var unset" {
				t.Setenv(fakeKeyEnv, "")
			}

			resp := h.post(t, OpenAIPrefix+"/chat/completions", tc.body)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			respBody := readBody(t, resp)

			var sinks bytes.Buffer
			sinks.WriteString(respBody)
			for k, v := range resp.Header {
				fmt.Fprintf(&sinks, "%s: %s\n", k, strings.Join(v, ","))
			}
			for _, row := range h.audit.all() {
				raw, err := json.Marshal(row)
				if err != nil {
					t.Fatalf("audit row must be JSON-serialisable for the store: %v", err)
				}
				sinks.Write(raw)
				sinks.WriteString(fmt.Sprintf("%+v", row))
			}
			for _, row := range h.ledger.all() {
				raw, _ := json.Marshal(row)
				sinks.Write(raw)
				sinks.WriteString(fmt.Sprintf("%+v", row))
			}
			sinks.WriteString(h.cache.dumpForTest())
			sinks.Write(logs.Bytes())
			// The struct itself must not hold the key value either.
			sinks.WriteString(fmt.Sprintf("%+v", *h.gw))

			key := os.Getenv(fakeKeyEnv)
			if key != "" && strings.Contains(sinks.String(), key) {
				t.Fatalf("provider credential leaked into an observable sink:\n%s", sinks.String())
			}
			// Sanity: the placeholder itself is what we searched for, so a typo
			// in the fixture cannot make this test vacuous.
			if tc.name == "success" && key != fakeKeyValue {
				t.Fatalf("fixture drift: env key = %q, want the fake placeholder", key)
			}
		})
	}
}

// TestUpstreamReceivesTheKey is the other half of the proof: the credential is
// injected server-side at request time (so the "never leaks" test above is not
// passing merely because injection is broken).
func TestUpstreamReceivesTheKey(t *testing.T) {
	up := &recordingUpstream{respBody: openAIResponse}
	h := newHarness(t, Policy{Models: []string{"*"}}, up)
	if resp := h.post(t, OpenAIPrefix+"/chat/completions", `{"model":"gpt-4o-mini","messages":[]}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if got := up.snapshot().auth; got != "Bearer "+fakeKeyValue {
		t.Fatalf("upstream Authorization = %q, want the injected key", got)
	}
}

// TestKeyIsReadAtRequestTime proves the key is not captured at construction
// time: rotating the env var changes what the next request injects.
func TestKeyIsReadAtRequestTime(t *testing.T) {
	up := &recordingUpstream{respBody: openAIResponse}
	h := newHarness(t, Policy{Models: []string{"*"}}, up)
	h.post(t, OpenAIPrefix+"/chat/completions", `{"model":"gpt-4o-mini","messages":[]}`)

	rotated := fakeKeyValue + "-rotated"
	t.Setenv(fakeKeyEnv, rotated)
	h.post(t, OpenAIPrefix+"/chat/completions", `{"model":"gpt-4o-mini","messages":[]}`)
	if got := up.snapshot().auth; got != "Bearer "+rotated {
		t.Fatalf("upstream Authorization = %q, want the rotated key", got)
	}
}
