package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// logSink collects log lines so a test can assert a failure was LOGGED rather
// than returned.
type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (s *logSink) logf(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, fmt.Sprintf(format, args...))
}

func (s *logSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.lines, "\n")
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("condition never became true")
}

// fakeToken is an obvious placeholder — never a real credential.
const fakeToken = "NOT-A-REAL-TOKEN-0000"

func TestMessengerPostsToTheHub(t *testing.T) {
	type capture struct {
		path   string
		auth   string
		body   map[string]any
		rawGot string
	}
	got := make(chan capture, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		got <- capture{path: r.URL.Path, auth: r.Header.Get("Authorization"), body: body, rawGot: string(raw)}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"id":"421"}`))
	}))
	defer srv.Close()

	t.Setenv("NEXUS_TEST_MESSENGER_TOKEN", fakeToken)
	m, err := NewMessenger(MessengerConfig{
		BaseURL:  srv.URL,
		Channel:  "ops",
		TokenEnv: "NEXUS_TEST_MESSENGER_TOKEN",
	})
	if err != nil {
		t.Fatalf("NewMessenger: %v", err)
	}
	if m.Name() != AdapterMessenger {
		t.Fatalf("Name() = %q", m.Name())
	}
	ev := RunFailed("run-1", "researcher", "acme", "verifier gate refused the answer")
	if err := m.Notify(context.Background(), ev); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	c := <-got
	if c.path != "/send" {
		t.Errorf("path = %q, want /send", c.path)
	}
	if c.auth != "Bearer "+fakeToken {
		t.Errorf("Authorization header not set from the env var NAME")
	}
	if c.body["channel"] != "ops" {
		t.Errorf("channel = %v, want ops", c.body["channel"])
	}
	text, _ := c.body["text"].(string)
	if !strings.Contains(text, "run-1") || !strings.Contains(text, "researcher") {
		t.Errorf("text = %q, does not carry the run", text)
	}
	// The credential must never travel in the BODY, only in the header.
	if strings.Contains(c.rawGot, fakeToken) {
		t.Error("credential value leaked into the notification body")
	}
	// Nor may the body carry anything but the two documented fields.
	for k := range c.body {
		switch k {
		case "channel", "text":
		default:
			t.Errorf("unexpected body field %q", k)
		}
	}
}

func TestMessengerNoTokenEnvSendsNoAuthHeader(t *testing.T) {
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	m, err := NewMessenger(MessengerConfig{BaseURL: srv.URL + "/", Channel: "ops"})
	if err != nil {
		t.Fatalf("NewMessenger: %v", err)
	}
	if err := m.Notify(context.Background(), RunFailed("run-1", "a", "t", "boom")); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if auth := <-got; auth != "" {
		t.Fatalf("Authorization = %q, want empty", auth)
	}
}

// An unset token env var is NOT an empty-string credential: it is a
// configuration error, surfaced at construction, not at delivery time.
func TestMessengerUnsetTokenEnvIsAConfigError(t *testing.T) {
	if _, err := NewMessenger(MessengerConfig{
		BaseURL:  "http://127.0.0.1:1",
		Channel:  "ops",
		TokenEnv: "NEXUS_TEST_MESSENGER_TOKEN_DEFINITELY_UNSET",
	}); err == nil {
		t.Fatal("want an error for an unset token env var")
	} else if strings.Contains(err.Error(), fakeToken) {
		t.Fatal("error leaked a credential value")
	}
}

func TestMessengerErrorPaths(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		timeout time.Duration
		wantErr string
	}{
		{
			name: "hub returns 500",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("hub exploded"))
			},
			wantErr: "status 500",
		},
		{
			name: "hub reports not ok",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"ok":false,"error":"no such channel"}`))
			},
			wantErr: "no such channel",
		},
		{
			name: "hub hangs",
			handler: func(w http.ResponseWriter, r *http.Request) {
				time.Sleep(2 * time.Second)
			},
			timeout: 30 * time.Millisecond,
			wantErr: "context deadline exceeded",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			m, err := NewMessenger(MessengerConfig{BaseURL: srv.URL, Channel: "ops", Timeout: tc.timeout.String()})
			if err != nil {
				t.Fatalf("NewMessenger: %v", err)
			}
			start := time.Now()
			err = m.Notify(context.Background(), RunFailed("run-1", "a", "t", "boom"))
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %v does not mention %q", err, tc.wantErr)
			}
			if tc.timeout > 0 && time.Since(start) > time.Second {
				t.Fatalf("adapter is not bounded by its timeout: took %s", time.Since(start))
			}
		})
	}
}

// End-to-end through the dispatcher: a hub that never answers must not delay or
// fail the caller. The caller here stands in for a run's terminal step.
func TestHangingHubDoesNotDelayTheCaller(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	// Deferred LIFO: release the stuck handlers BEFORE Close waits on them.
	defer srv.Close()
	defer close(release)

	sink := &logSink{}
	d, err := New(Config{
		QueueSize:     2,
		Messenger:     &MessengerConfig{BaseURL: srv.URL, Channel: "ops", Timeout: "50ms"},
		Subscriptions: []Subscription{{Adapter: AdapterMessenger}},
	}, sink.logf)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer d.Close()

	start := time.Now()
	for i := 0; i < 500; i++ {
		d.Dispatch(RunFailed("run-1", "researcher", "acme", "boom"))
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Dispatch blocked on the hub: 500 events took %s", elapsed)
	}
	waitFor(t, func() bool { return strings.Contains(sink.String(), "delivery failed") })
	// And the failure is only ever a log line: Dispatch returns nothing.
}

// A hub configured but unreachable (nothing listening) is the "adapter
// unavailable" scenario: logged, run unaffected.
func TestUnreachableHubIsLoggedNotFatal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // nothing is listening on url now

	sink := &logSink{}
	d, err := New(Config{
		Messenger:     &MessengerConfig{BaseURL: url, Channel: "ops", Timeout: "200ms"},
		Subscriptions: []Subscription{{Adapter: AdapterMessenger, Kinds: []Kind{KindRunFailed}}},
	}, sink.logf)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer d.Close()
	if got := d.Adapters(); len(got) != 1 || got[0] != AdapterMessenger {
		t.Fatalf("Adapters() = %v", got)
	}
	if got := d.Subscriptions(); len(got) != 1 {
		t.Fatalf("Subscriptions() = %v", got)
	}
	d.Dispatch(RunFailed("run-1", "a", "acme", "boom"))
	waitFor(t, func() bool { return strings.Contains(sink.String(), "delivery failed") })
}
