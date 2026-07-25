package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// AdapterMessenger is the adapter name subscriptions use.
const AdapterMessenger = "messenger"

// DefaultMessengerTimeout bounds one POST to the hub.
const DefaultMessengerTimeout = 5 * time.Second

// maxHubErrorBytes bounds how much of a hub error body ends up in a log line.
const maxHubErrorBytes = 512

// MessengerConfig wires the host-side messenger hub (the owner's existing
// broker-free channel hub, normally on 127.0.0.1:14310). It speaks plain HTTP:
// one POST to {base_url}/send with {"channel": ..., "text": ...}.
//
// TokenEnv is the NAME of the environment variable holding the hub's serve
// token — the value never appears in config, in a log line or in a message
// body, and an unset variable is a startup error rather than an empty-string
// credential.
type MessengerConfig struct {
	// BaseURL is the hub root, e.g. http://127.0.0.1:14310.
	BaseURL string `yaml:"base_url" json:"base_url"`
	// Channel is the hub channel name to post to, e.g. "ops".
	Channel string `yaml:"channel" json:"channel"`
	// TokenEnv names the env var holding the hub's bearer token (optional: a
	// hub with no serveTokenEnv needs no Authorization header).
	TokenEnv string `yaml:"token_env" json:"token_env,omitempty"`
	// Timeout bounds one delivery ("5s"); default DefaultMessengerTimeout.
	Timeout string `yaml:"timeout" json:"timeout,omitempty"`
}

// Messenger is the messenger-hub Notifier.
type Messenger struct {
	url     string
	channel string
	// token is resolved ONCE from the env var named in config. It is never
	// logged, never serialized and never placed in a message body.
	token  string
	client *http.Client
}

// NewMessenger validates the config and resolves the token from its env var.
func NewMessenger(cfg MessengerConfig) (*Messenger, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("notify: messenger base_url is required")
	}
	channel := strings.TrimSpace(cfg.Channel)
	if channel == "" {
		return nil, fmt.Errorf("notify: messenger channel is required")
	}
	timeout := DefaultMessengerTimeout
	if strings.TrimSpace(cfg.Timeout) != "" {
		d, err := time.ParseDuration(cfg.Timeout)
		if err != nil {
			return nil, fmt.Errorf("notify: messenger timeout %q: %w", cfg.Timeout, err)
		}
		if d > 0 {
			timeout = d
		}
	}
	var token string
	if env := strings.TrimSpace(cfg.TokenEnv); env != "" {
		token = os.Getenv(env)
		if token == "" {
			// Never silently degrade to an unauthenticated POST: name the
			// VARIABLE in the error, never a value.
			return nil, fmt.Errorf("notify: messenger token_env %s is not set", env)
		}
	}
	return &Messenger{
		url:     base + "/send",
		channel: channel,
		token:   token,
		client:  &http.Client{Timeout: timeout},
	}, nil
}

// Name implements Notifier.
func (m *Messenger) Name() string { return AdapterMessenger }

// Notify posts one event to the hub. The body carries exactly two fields —
// the channel and the rendered text — so no credential, request body or file
// content can ride along.
func (m *Messenger) Notify(ctx context.Context, e Event) error {
	body, err := json.Marshal(struct {
		Channel string `json:"channel"`
		Text    string `json:"text"`
	}{Channel: m.channel, Text: e.Text()})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if m.token != "" {
		req.Header.Set("Authorization", "Bearer "+m.token)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxHubErrorBytes))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("messenger hub status %d: %s", resp.StatusCode, clean(string(raw)))
	}
	// The hub answers {"ok":true,"id":"..."}; ok:false is a delivery failure
	// even with a 200.
	var out struct {
		OK    *bool  `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &out); err == nil && out.OK != nil && !*out.OK {
		reason := out.Error
		if reason == "" {
			reason = "hub reported ok=false"
		}
		return fmt.Errorf("messenger hub refused: %s", clean(reason))
	}
	return nil
}
