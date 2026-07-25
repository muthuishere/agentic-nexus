package cli

// 4.3: `logs` is an SSE CLIENT. These tests speak the real framing at it —
// `id:`/`event:`/`data:` blocks separated by blank lines, a `retry:` hint, and a
// heartbeat COMMENT line — and assert (a) the heartbeat never surfaces as an
// event, and (b) a dropped connection resumes with Last-Event-ID instead of
// replaying or losing events.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// tokenEnvVar is the NAME of the variable the tests put a fake token in. The
// value below is an obvious fake and is never a real credential.
const tokenEnvVar = "NEXUS_TEST_API_TOKEN"

const fakeToken = "YOUR_TOKEN_HERE"

// logsProject writes a nexus.yaml that names the token variable (never its
// value) and points the client at the given API base URL.
func logsProject(t *testing.T, dir, apiURL string) {
	t.Helper()
	body := fmt.Sprintf("api_url: %s\ntokens:\n  - env: %s\n    scopes: [read]\n", apiURL, tokenEnvVar)
	if err := os.WriteFile(filepath.Join(dir, ConfigFileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func flush(w http.ResponseWriter) {
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func TestLogsIgnoresHeartbeatsAndRendersEvents(t *testing.T) {
	var gotAuth, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/runs/run-1/stream" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		// Real framing, exactly as internal/stream writes it.
		fmt.Fprint(w, "retry: 10\n\n")
		fmt.Fprint(w, ": heartbeat\n\n")
		fmt.Fprint(w, "id: 1\nevent: status\ndata: thinking\n\n")
		fmt.Fprint(w, ": heartbeat\n\n")
		fmt.Fprint(w, "id: 2\nevent: chunk\ndata: hello\ndata: world\n\n")
		fmt.Fprint(w, "id: 3\nevent: done\ndata: succeeded\n\n")
		flush(w)
	}))
	defer srv.Close()

	a, out, errBuf := newApp(t)
	logsProject(t, a.Dir, srv.URL)
	t.Setenv(tokenEnvVar, fakeToken)

	if code := a.Main(context.Background(), []string{"logs", "run-1", "--json"}); code != 0 {
		t.Fatalf("logs exit %d; stderr=%s", code, errBuf.String())
	}
	if gotAuth != "Bearer "+fakeToken {
		t.Fatalf("token not sent in the Authorization header: %q", gotAuth)
	}
	if gotAccept != "text/event-stream" {
		t.Fatalf("Accept header = %q", gotAccept)
	}

	var events []sseEvent
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var ev sseEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("event line %q is not JSON: %v", line, err)
		}
		events = append(events, ev)
	}
	if len(events) != 3 {
		t.Fatalf("want exactly 3 events (the heartbeats are NOT events), got %d: %+v", len(events), events)
	}
	if events[0].ID != 1 || events[0].Type != "status" || events[0].Data != "thinking" {
		t.Fatalf("event 1 wrong: %+v", events[0])
	}
	// Multi-line payloads rejoin with "\n", matching stream.WriteSSE's splitter.
	if events[1].ID != 2 || events[1].Data != "hello\nworld" {
		t.Fatalf("event 2 wrong: %+v", events[1])
	}
	if events[2].Type != "done" {
		t.Fatalf("event 3 wrong: %+v", events[2])
	}
	for _, ev := range events {
		if strings.Contains(ev.Data, "heartbeat") {
			t.Fatalf("a heartbeat comment was rendered as an event: %+v", ev)
		}
	}
	// Human output must not show it either.
	out.Reset()
	if code := a.Main(context.Background(), []string{"logs", "run-1"}); code != 0 {
		t.Fatalf("logs (human) exit %d", code)
	}
	if strings.Contains(out.String(), "heartbeat") {
		t.Fatalf("heartbeat leaked into human output: %s", out.String())
	}
	if strings.Contains(out.String(), fakeToken) || strings.Contains(errBuf.String(), fakeToken) {
		t.Fatal("the token value must never be printed")
	}
}

func TestLogsResumesWithLastEventID(t *testing.T) {
	var mu sync.Mutex
	var lastEventIDs []string
	attempts := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempts++
		n := attempts
		lastEventIDs = append(lastEventIDs, r.Header.Get("Last-Event-ID"))
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if n == 1 {
			// Two events, a heartbeat, then the connection drops mid-run.
			fmt.Fprint(w, "id: 1\nevent: status\ndata: one\n\n")
			fmt.Fprint(w, ": heartbeat\n\n")
			fmt.Fprint(w, "id: 2\nevent: chunk\ndata: two\n\n")
			flush(w)
			return
		}
		// Resumed: the server replays only what comes after the cursor.
		after := r.Header.Get("Last-Event-ID")
		if after != "2" {
			http.Error(w, "unexpected cursor "+after, http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, "id: 3\nevent: chunk\ndata: three\n\n")
		fmt.Fprint(w, "id: 4\nevent: done\ndata: succeeded\n\n")
		flush(w)
	}))
	defer srv.Close()

	a, out, errBuf := newApp(t)
	logsProject(t, a.Dir, srv.URL)
	t.Setenv(tokenEnvVar, fakeToken)

	if code := a.Main(context.Background(), []string{"logs", "run-1", "--json"}); code != 0 {
		t.Fatalf("logs exit %d; stderr=%s", code, errBuf.String())
	}

	mu.Lock()
	ids := append([]string{}, lastEventIDs...)
	mu.Unlock()
	if len(ids) != 2 {
		t.Fatalf("want exactly one reconnect, got %d connections (%v)", len(ids), ids)
	}
	if ids[0] != "" {
		t.Fatalf("first connection must not send Last-Event-ID, sent %q", ids[0])
	}
	if ids[1] != "2" {
		t.Fatalf("reconnect must resume after the last event seen (2), sent %q", ids[1])
	}

	var seen []uint64
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var ev sseEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("bad event line %q", line)
		}
		seen = append(seen, ev.ID)
	}
	if fmt.Sprint(seen) != "[1 2 3 4]" {
		t.Fatalf("events lost or duplicated across the reconnect: %v", seen)
	}
	if !strings.Contains(errBuf.String(), "Last-Event-ID: 2") {
		t.Fatalf("the reconnect should be reported on stderr: %q", errBuf.String())
	}
}

func TestLogsWithoutTokenFailsClearly(t *testing.T) {
	a, _, errBuf := newApp(t)
	// api_url configured, no tokens: entry at all.
	if err := os.WriteFile(filepath.Join(a.Dir, ConfigFileName),
		[]byte("api_url: http://127.0.0.1:1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := a.Main(context.Background(), []string{"logs", "run-1"}); code == 0 {
		t.Fatal("logs without a configured token must exit non-zero")
	}
	msg := errBuf.String()
	if !strings.Contains(msg, "no API token configured") || !strings.Contains(msg, "--token-env") {
		t.Fatalf("the failure must say what to configure: %q", msg)
	}

	// Declared but unset is a different, equally explicit failure.
	a2, _, errBuf2 := newApp(t)
	logsProject(t, a2.Dir, "http://127.0.0.1:1")
	os.Unsetenv(tokenEnvVar)
	if code := a2.Main(context.Background(), []string{"logs", "run-1"}); code == 0 {
		t.Fatal("logs with an unset token variable must exit non-zero")
	}
	if !strings.Contains(errBuf2.String(), tokenEnvVar) {
		t.Fatalf("the failure must name the variable: %q", errBuf2.String())
	}

	// --token-env pointing at an unset variable, too.
	a3, _, errBuf3 := newApp(t)
	logsProject(t, a3.Dir, "http://127.0.0.1:1")
	if code := a3.Main(context.Background(), []string{"logs", "run-1", "--token-env", "NEXUS_TEST_MISSING_TOKEN"}); code == 0 {
		t.Fatal("--token-env naming an unset variable must exit non-zero")
	}
	if !strings.Contains(errBuf3.String(), "NEXUS_TEST_MISSING_TOKEN") {
		t.Fatalf("the failure must name the variable: %q", errBuf3.String())
	}
}

func TestLogsRejectedTokenIsFatalNotRetried(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	a, _, errBuf := newApp(t)
	logsProject(t, a.Dir, srv.URL)
	t.Setenv(tokenEnvVar, fakeToken)

	if code := a.Main(context.Background(), []string{"logs", "run-1"}); code == 0 {
		t.Fatal("a rejected token must exit non-zero")
	}
	if attempts != 1 {
		t.Fatalf("a 401 must not be retried; got %d attempts", attempts)
	}
	if strings.Contains(errBuf.String(), fakeToken) {
		t.Fatal("the token value must never be printed")
	}
	if !strings.Contains(errBuf.String(), tokenEnvVar) {
		t.Fatalf("the failure should name the variable the token came from: %q", errBuf.String())
	}
}

func TestLogsUnknownRunIsFatal(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()

	a, _, errBuf := newApp(t)
	logsProject(t, a.Dir, srv.URL)
	t.Setenv(tokenEnvVar, fakeToken)

	if code := a.Main(context.Background(), []string{"logs", "ghost"}); code == 0 {
		t.Fatal("an unknown run must exit non-zero")
	}
	if !strings.Contains(errBuf.String(), "runs <id>") {
		t.Fatalf("the failure should point at `runs <id>` for a finished run: %q", errBuf.String())
	}
}
