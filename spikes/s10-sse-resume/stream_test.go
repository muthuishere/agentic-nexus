package ssestream

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// --- minimal SSE client -----------------------------------------------------

// sseClient wraps one open SSE response and parses events off it.
type sseClient struct {
	resp *http.Response
	rd   *bufio.Reader
}

// dialSSE opens GET {base}/runs/{runID}/stream with an optional Last-Event-ID.
func dialSSE(t *testing.T, base, runID string, lastEventID uint64) *sseClient {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+"/runs/"+runID+"/stream", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if lastEventID > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatUint(lastEventID, 10))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("dial SSE: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("status = %d, body %q", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	return &sseClient{resp: resp, rd: bufio.NewReader(resp.Body)}
}

// next parses one SSE event frame (id/event/data lines up to a blank line).
func (c *sseClient) next(t *testing.T) Event {
	t.Helper()
	var ev Event
	seen := false
	for {
		line, err := c.rd.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE line: %v (partial %q)", err, line)
		}
		line = strings.TrimRight(line, "\n")
		if line == "" {
			if seen {
				return ev
			}
			continue
		}
		seen = true
		field, value, _ := strings.Cut(line, ": ")
		switch field {
		case "id":
			id, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				t.Fatalf("bad id line %q: %v", line, err)
			}
			ev.ID = id
		case "event":
			ev.Type = EventType(value)
		case "data":
			ev.Data = value
		default:
			t.Fatalf("unexpected SSE field %q", line)
		}
	}
}

// drain reads events until (and including) done, or fails after timeout.
func (c *sseClient) drain(t *testing.T) []Event {
	t.Helper()
	var evs []Event
	for {
		ev := c.next(t)
		evs = append(evs, ev)
		if ev.Type == EventDone {
			return evs
		}
		if len(evs) > 10_000 {
			t.Fatal("no done event after 10000 events")
		}
	}
}

func (c *sseClient) close() { c.resp.Body.Close() }

// checkContiguous asserts IDs run first..first+len-1 with no gap/dupe and the
// stream shape is chunks* status done.
func checkContiguous(t *testing.T, evs []Event, first uint64) {
	t.Helper()
	for i, ev := range evs {
		want := first + uint64(i)
		if ev.ID != want {
			t.Fatalf("event[%d].ID = %d, want %d (gap or dupe)", i, ev.ID, want)
		}
	}
	if n := len(evs); n < 2 || evs[n-1].Type != EventDone || evs[n-2].Type != EventStatus {
		t.Fatalf("stream must end with status,done; got tail of %d events: %+v", len(evs), evs)
	}
}

// --- unit: Subscribe replay cursor -----------------------------------------

func TestSubscribeReplayCursor(t *testing.T) {
	const total = 5 // 5 chunks; completed run also has status+done => IDs 1..7
	tests := []struct {
		name      string
		after     uint64
		wantFirst uint64 // first replayed ID; 0 = want empty replay
		wantCount int
	}{
		{name: "from start", after: 0, wantFirst: 1, wantCount: 7},
		{name: "mid stream", after: 3, wantFirst: 4, wantCount: 4},
		{name: "only done left", after: 6, wantFirst: 7, wantCount: 1},
		{name: "fully caught up", after: 7, wantCount: 0},
		{name: "beyond end", after: 99, wantCount: 0},
	}
	run := NewRun(0)
	for i := 1; i <= total; i++ {
		run.Publish(EventChunk, fmt.Sprintf("chunk-%d", i))
	}
	run.Publish(EventStatus, "completed")
	run.Publish(EventDone, "")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			replay, live, cancel := run.Subscribe(tt.after)
			defer cancel()
			if live != nil {
				t.Fatal("live channel must be nil for a completed run")
			}
			if len(replay) != tt.wantCount {
				t.Fatalf("len(replay) = %d, want %d", len(replay), tt.wantCount)
			}
			if tt.wantCount > 0 && replay[0].ID != tt.wantFirst {
				t.Fatalf("replay[0].ID = %d, want %d", replay[0].ID, tt.wantFirst)
			}
		})
	}
}

func TestRingEviction(t *testing.T) {
	run := NewRun(4)
	for i := 1; i <= 10; i++ {
		run.Publish(EventChunk, fmt.Sprintf("chunk-%d", i))
	}
	replay, _, cancel := run.Subscribe(0)
	defer cancel()
	if len(replay) != 4 || replay[0].ID != 7 || replay[3].ID != 10 {
		t.Fatalf("want retained IDs 7..10, got %+v", replay)
	}
}

// --- unit: Last-Event-ID header parsing ------------------------------------

func TestParseLastEventID(t *testing.T) {
	tests := []struct {
		name    string
		header  string
		want    uint64
		wantErr bool
	}{
		{name: "absent", header: "", want: 0},
		{name: "zero", header: "0", want: 0},
		{name: "mid", header: "42", want: 42},
		{name: "garbage", header: "abc", wantErr: true},
		{name: "negative", header: "-1", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseLastEventID(tt.header)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && got != tt.want {
				t.Fatalf("got %d, want %d", got, tt.want)
			}
		})
	}
}

// --- end-to-end: disconnect, resume mid-production, late replay -------------

func TestResumableSSE(t *testing.T) {
	const nChunks = 10 // IDs: chunks 1..10, status 11, done 12
	reg := NewRegistry()
	run := reg.Create("r1")
	srv := httptest.NewServer(Handler(reg))
	defer srv.Close()

	StartFakeTurn(run, nChunks, 15*time.Millisecond)

	// Client A: read exactly 3 events, then disconnect.
	a := dialSSE(t, srv.URL, "r1", 0)
	var lastSeen uint64
	for i := 0; i < 3; i++ {
		ev := a.next(t)
		if ev.ID != uint64(i+1) || ev.Type != EventChunk {
			t.Fatalf("client A event %d = %+v, want chunk id %d", i, ev, i+1)
		}
		lastSeen = ev.ID
	}
	a.close()

	// Client B: reconnect mid-production with Last-Event-ID = 3.
	// Must receive exactly 4..12 — replayed prefix stitched to live tail,
	// no gap, no dupe.
	if run.Done() {
		t.Fatal("run finished before client B could reconnect; increase delay")
	}
	b := dialSSE(t, srv.URL, "r1", lastSeen)
	got := b.drain(t)
	b.close()
	checkContiguous(t, got, lastSeen+1)
	if len(got) != nChunks+2-int(lastSeen) {
		t.Fatalf("client B got %d events, want %d", len(got), nChunks+2-int(lastSeen))
	}

	// Client C: connect after completion, no Last-Event-ID → full replay 1..12.
	if !run.Done() {
		t.Fatal("run should be complete after B drained done")
	}
	c := dialSSE(t, srv.URL, "r1", 0)
	all := c.drain(t)
	c.close()
	checkContiguous(t, all, 1)
	if len(all) != nChunks+2 {
		t.Fatalf("client C got %d events, want %d", len(all), nChunks+2)
	}
	for i := 0; i < nChunks; i++ {
		if all[i].Type != EventChunk || all[i].Data != fmt.Sprintf("chunk-%d", i+1) {
			t.Fatalf("replayed event %d = %+v", i, all[i])
		}
	}
}

func TestUnknownRunAndBadHeader(t *testing.T) {
	reg := NewRegistry()
	reg.Create("r1")
	srv := httptest.NewServer(Handler(reg))
	defer srv.Close()

	tests := []struct {
		name        string
		path        string
		lastEventID string
		wantStatus  int
	}{
		{name: "unknown run", path: "/runs/nope/stream", wantStatus: 404},
		{name: "bad last-event-id", path: "/runs/r1/stream", lastEventID: "abc", wantStatus: 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, srv.URL+tt.path, nil)
			if tt.lastEventID != "" {
				req.Header.Set("Last-Event-ID", tt.lastEventID)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.wantStatus)
			}
		})
	}
}
