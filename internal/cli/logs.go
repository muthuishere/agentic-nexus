package cli

// `logs` (M2 task 4.3) tails a run's events by being an SSE CLIENT of the
// platform API — the same GET /api/runs/{id}/stream the dashboard consumes.
// There is deliberately no local path: a live event stream exists only inside a
// running server, and inventing a second source of truth for it is how a CLI and
// a browser end up disagreeing.
//
// Two protocol details are load-bearing and are the reason this is hand-rolled
// rather than "read lines and print them":
//
//   - Comment lines (anything starting with ':') are the keep-alive. A conformant
//     client MUST ignore them; a client that renders them prints a heartbeat as
//     an event every 15 seconds and looks broken.
//   - `id:` is a resume cursor. When the connection drops mid-run (proxy idle
//     timeout, laptop lid), reconnecting with Last-Event-ID makes the server
//     replay from that point instead of restarting the stream or losing events.
//
// Credential discipline: the token is read from the environment variable NAMED
// in the config (or by --token-env), is sent only in the Authorization header,
// and is scrubbed from any transport error before it is printed.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// logsMaxIdleReconnects bounds reconnection so a run whose server has genuinely
// gone away terminates instead of retrying forever. The counter resets on any
// progress (a delivered event), so a long, healthy stream is never capped.
const logsMaxIdleReconnects = 5

// logsReconnectDelay is the fallback wait between attempts; a `retry:` field
// from the server wins.
const logsReconnectDelay = 500 * time.Millisecond

// sseEvent is one dispatched server-sent event.
type sseEvent struct {
	ID   uint64 `json:"id"`
	Type string `json:"event"`
	Data string `json:"data"`
}

// logsCmd implements `logs <run-id> [--token-env VAR] [--url URL]
// [--last-event-id N] [--json]`.
func (a *App) logsCmd(ctx context.Context, args []string) error {
	var asJSON bool
	var tokenEnv string
	var lastID uint64
	positional, cfg, err := a.config("logs", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "print one JSON object per event")
		fs.StringVar(&tokenEnv, "token-env", "", "NAME of the env var holding the API token")
		fs.Uint64Var(&lastID, "last-event-id", 0, "resume the stream after this event id")
	})
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return fmt.Errorf("usage: agentic-nexus logs <run-id> [--url URL] [--token-env VAR] [--json]")
	}
	runID := positional[0]

	base := cfg.APIBase()
	if base == "" {
		return fmt.Errorf("no platform API address: pass --url, set NEXUS_API_URL, or set host/port in %s", ConfigFileName)
	}
	token, name, err := cfg.APIToken(tokenEnv)
	if err != nil {
		return err
	}
	a.logf("tailing %s/api/runs/%s/stream (token from $%s)", base, runID, name)

	return a.tailSSE(ctx, base+"/api/runs/"+runID+"/stream", token, name, runID, lastID, asJSON)
}

// APIToken resolves the API credential by NAME: the variable named by the
// --token-env flag when given, else the first tokens: entry in nexus.yaml whose
// variable is actually set. It returns the variable's NAME alongside the value
// so callers can say where a credential came from without printing it.
//
// A missing token is an error, never a silent unauthenticated request: `serve`
// requires a token, so an anonymous attempt would produce a 401 whose real cause
// ("you never configured a token") is exactly what the operator needs told.
func (c Config) APIToken(envOverride string) (value, name string, err error) {
	if v := strings.TrimSpace(envOverride); v != "" {
		value = os.Getenv(v)
		if value == "" {
			return "", "", fmt.Errorf("--token-env %s: that environment variable is not set "+
				"(config and flags carry the variable NAME; the token value is only ever read from the environment)", v)
		}
		return value, v, nil
	}
	var declared []string
	for _, t := range c.Tokens {
		if strings.TrimSpace(t.Env) == "" {
			continue
		}
		declared = append(declared, t.Env)
		if v := os.Getenv(t.Env); v != "" {
			return v, t.Env, nil
		}
	}
	if len(declared) == 0 {
		return "", "", fmt.Errorf("no API token configured: add a tokens: entry to %s naming the env var that holds it "+
			"(tokens:\n  - env: NEXUS_API_TOKEN\n    scopes: [read]\n), or pass --token-env VAR", ConfigFileName)
	}
	return "", "", fmt.Errorf("no API token available: %s declares %s, but none of those environment variables is set",
		ConfigFileName, strings.Join(declared, ", "))
}

// tailSSE streams the endpoint until the run reports done, ctx is cancelled, or
// reconnection stops making progress.
func (a *App) tailSSE(ctx context.Context, url, token, tokenName, runID string, lastID uint64, asJSON bool) error {
	client := &http.Client{
		// No client timeout: an SSE response is open for the run's lifetime, and
		// a Timeout here would sever a healthy stream on a slow-thinking agent.
		// Cancellation is the context's job.
		Transport: a.Transport,
	}
	retry := logsReconnectDelay
	idle := 0
	for {
		done, progressed, nextRetry, err := a.streamOnce(ctx, client, url, token, tokenName, lastID, asJSON, &lastID)
		if nextRetry > 0 {
			retry = nextRetry
		}
		switch {
		case done:
			return nil
		case err != nil && isFatalStreamErr(err):
			return err
		case ctx.Err() != nil:
			// A cancelled tail is not a failure: the operator pressed Ctrl-C.
			return nil
		}
		if progressed {
			idle = 0
		} else {
			idle++
		}
		if idle > logsMaxIdleReconnects {
			if err == nil {
				err = errors.New("stream ended without a done event")
			}
			return fmt.Errorf("run %s: giving up after %d reconnect attempts made no progress: %w",
				runID, logsMaxIdleReconnects, err)
		}
		a.logf("stream interrupted after event %d (%v); reconnecting in %s with Last-Event-ID: %d",
			lastID, redactErr(err, token), retry, lastID)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(retry):
		}
	}
}

// fatalStreamErr marks a server answer that reconnecting cannot fix.
type fatalStreamErr struct{ error }

func isFatalStreamErr(err error) bool {
	var f fatalStreamErr
	return errors.As(err, &f)
}

// streamOnce runs one connection: replay from after, then live tail. It reports
// whether the run finished, whether any event was delivered (progress), and a
// server-supplied retry hint. cursor is advanced as events arrive so a caller
// that reconnects resumes from the last event actually seen.
func (a *App) streamOnce(ctx context.Context, client *http.Client, url, token, tokenName string,
	after uint64, asJSON bool, cursor *uint64) (done, progressed bool, retry time.Duration, err error) {

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, false, 0, fatalStreamErr{err}
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Authorization", "Bearer "+token)
	if after > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatUint(after, 10))
	}

	resp, err := client.Do(req)
	if err != nil {
		return false, false, 0, fmt.Errorf("connect %s: %s", url, redactErr(err, token))
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return false, false, 0, fatalStreamErr{fmt.Errorf(
			"%s rejected the token in $%s (status %d): check its scopes, or point --token-env at the right variable",
			url, tokenName, resp.StatusCode)}
	case http.StatusNotFound:
		return false, false, 0, fatalStreamErr{fmt.Errorf(
			"%s: no such live run (a finished run has no stream — use `agentic-nexus runs <id>`)", url)}
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return false, false, 0, fmt.Errorf("%s: status %d: %s", url, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	sc := bufio.NewScanner(resp.Body)
	// An event's data can be large (a full answer); the default 64KiB token
	// limit would turn that into a scanner error mid-run.
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)

	var ev sseEvent
	var data []string
	haveData := false
	flush := func() {
		if !haveData && ev.Type == "" && ev.ID == 0 {
			return
		}
		ev.Data = strings.Join(data, "\n")
		if ev.Type == "" {
			ev.Type = "message"
		}
		a.printEvent(ev, asJSON)
		if ev.ID > 0 {
			*cursor = ev.ID
		}
		progressed = true
		if ev.Type == "done" {
			done = true
		}
		ev, data, haveData = sseEvent{}, nil, false
	}

	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		switch {
		case line == "":
			flush()
			if done {
				return true, progressed, retry, nil
			}
		case strings.HasPrefix(line, ":"):
			// Heartbeat / comment. Ignored, by spec and on purpose: it is not an
			// event and must never be rendered as one.
			continue
		default:
			field, value := splitSSEField(line)
			switch field {
			case "id":
				if n, perr := strconv.ParseUint(strings.TrimSpace(value), 10, 64); perr == nil {
					ev.ID = n
				}
			case "event":
				ev.Type = strings.TrimSpace(value)
			case "data":
				data = append(data, value)
				haveData = true
			case "retry":
				if ms, perr := strconv.Atoi(strings.TrimSpace(value)); perr == nil && ms > 0 {
					retry = time.Duration(ms) * time.Millisecond
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return done, progressed, retry, fmt.Errorf("read stream: %s", redactErr(err, token))
	}
	// Clean EOF with a partial event buffered: dispatch it, then report the
	// truncation so the caller can reconnect from the right cursor.
	flush()
	if done {
		return true, progressed, retry, nil
	}
	return false, progressed, retry, errors.New("connection closed before the run finished")
}

// splitSSEField splits "field: value" per the SSE spec: the colon separates, and
// exactly one leading space of the value is stripped.
func splitSSEField(line string) (field, value string) {
	i := strings.IndexByte(line, ':')
	if i < 0 {
		return line, ""
	}
	field, value = line[:i], line[i+1:]
	if strings.HasPrefix(value, " ") {
		value = value[1:]
	}
	return field, value
}

func (a *App) printEvent(ev sseEvent, asJSON bool) {
	if asJSON {
		_ = writeJSONLine(a.Stdout, ev)
		return
	}
	switch ev.Type {
	case "chunk", "message":
		fmt.Fprintln(a.Stdout, ev.Data)
	case "done":
		fmt.Fprintf(a.Stdout, "— done: %s\n", ev.Data)
	default:
		fmt.Fprintf(a.Stdout, "• %s: %s\n", ev.Type, ev.Data)
	}
}

// writeJSONLine emits one compact JSON object per line (NDJSON): a stream of
// events is consumed incrementally, so an indented array would be unusable.
func writeJSONLine(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	return enc.Encode(v)
}

// redactErr keeps a credential out of printed error text. The token is not part
// of the URL today, but an error string is the wrong place to discover otherwise.
func redactErr(err error, token string) string {
	if err == nil {
		return "connection closed"
	}
	msg := err.Error()
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "[redacted]")
	}
	return msg
}
