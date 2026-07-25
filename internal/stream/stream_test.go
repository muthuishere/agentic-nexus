package stream

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPublishSubscribeReplayThenLive(t *testing.T) {
	r := NewRun(0)
	r.Publish(EventChunk, "c1")
	r.Publish(EventChunk, "c2")

	replay, live, cancel := r.Subscribe(0)
	defer cancel()
	if len(replay) != 2 || replay[0].ID != 1 || replay[1].Data != "c2" {
		t.Fatalf("replay: %+v", replay)
	}
	r.Publish(EventStatus, "completed")
	ev := <-live
	if ev.ID != 3 || ev.Type != EventStatus {
		t.Fatalf("live: %+v", ev)
	}
}

func TestResumeAfterCursorNoGapNoDupe(t *testing.T) {
	r := NewRun(0)
	for i := 0; i < 5; i++ {
		r.Publish(EventChunk, "x")
	}
	replay, live, cancel := r.Subscribe(3)
	defer cancel()
	if len(replay) != 2 || replay[0].ID != 4 || replay[1].ID != 5 {
		t.Fatalf("replay after 3: %+v", replay)
	}
	r.Publish(EventDone, "")
	ev, ok := <-live
	if !ok || ev.ID != 6 {
		t.Fatalf("live: %+v ok=%v", ev, ok)
	}
	if _, ok := <-live; ok {
		t.Fatal("channel must close after done")
	}
}

func TestCompletedRunReplaysWithNilLive(t *testing.T) {
	r := NewRun(0)
	r.Publish(EventChunk, "only")
	r.Publish(EventDone, "")
	replay, live, cancel := r.Subscribe(0)
	defer cancel()
	if live != nil {
		t.Fatal("completed run must return nil live channel")
	}
	if len(replay) != 2 || replay[1].Type != EventDone {
		t.Fatalf("replay: %+v", replay)
	}
}

func TestRingTruncationKeepsNewest(t *testing.T) {
	r := NewRun(3)
	for i := 0; i < 10; i++ {
		r.Publish(EventChunk, "x")
	}
	replay, _, cancel := r.Subscribe(0)
	defer cancel()
	if len(replay) != 3 || replay[0].ID != 8 {
		t.Fatalf("ring: %+v", replay)
	}
}

func TestRegistry(t *testing.T) {
	g := NewRegistry()
	run := g.Create("r1")
	got, ok := g.Get("r1")
	if !ok || got != run {
		t.Fatal("registry lookup failed")
	}
	if _, ok := g.Get("nope"); ok {
		t.Fatal("phantom run")
	}
}

// ---- SSE wire compatibility: heartbeats, multi-line data, reconnect hint ----

func TestWriteSSESplitsMultiLineData(t *testing.T) {
	// A raw newline inside one data line would terminate the field and the blank
	// line would end the event early, corrupting every event after it.
	var b strings.Builder
	WriteSSE(&b, Event{ID: 7, Type: EventChunk, Data: "line one\nline two\n\nline four"})
	got := b.String()
	want := "id: 7\nevent: chunk\ndata: line one\ndata: line two\ndata: \ndata: line four\n\n"
	if got != want {
		t.Fatalf("framing:\n got %q\nwant %q", got, want)
	}
	// Exactly one blank line, and it terminates the event.
	if strings.Count(got, "\n\n") != 1 || !strings.HasSuffix(got, "\n\n") {
		t.Fatalf("event must be terminated by exactly one blank line: %q", got)
	}
}

func TestWriteCommentAndRetry(t *testing.T) {
	var b strings.Builder
	WriteComment(&b, "heartbeat")
	if b.String() != ": heartbeat\n\n" {
		t.Fatalf("comment = %q", b.String())
	}
	// A comment must never smuggle a newline that could be read as a field.
	b.Reset()
	WriteComment(&b, "two\nlines")
	if strings.Count(b.String(), "\n") != 2 {
		t.Fatalf("comment must stay one line: %q", b.String())
	}
	b.Reset()
	WriteRetry(&b, 2*time.Second)
	if b.String() != "retry: 2000\n\n" {
		t.Fatalf("retry = %q", b.String())
	}
}

func TestServeEmitsHeartbeatsWhileIdle(t *testing.T) {
	run := NewRun(0)
	run.Publish(EventStatus, "running")

	ticks := make(chan time.Time)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/stream", nil)
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	req = req.WithContext(ctx)

	done := make(chan struct{})
	go func() {
		Serve(rec, req, run, 0, ServeOptions{Ticks: ticks})
		close(done)
	}()

	// Two idle periods, then a real event, then completion.
	ticks <- time.Now()
	ticks <- time.Now()
	run.Publish(EventChunk, "hello")
	run.Publish(EventDone, `{"status":"done"}`)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after done")
	}

	body := rec.Body.String()
	if n := strings.Count(body, ": heartbeat\n\n"); n != 2 {
		t.Fatalf("want 2 heartbeats, got %d:\n%s", n, body)
	}
	if !strings.HasPrefix(body, "retry: ") {
		t.Fatalf("reconnect hint should come first:\n%s", body)
	}
	for _, want := range []string{"event: status", "event: chunk", "event: done", "id: 2", "id: 3"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q:\n%s", want, body)
		}
	}
	// Heartbeats carry no id, so they cannot disturb the client's Last-Event-ID
	// cursor: the ids on the wire are exactly the three published events.
	if n := strings.Count(body, "id: "); n != 3 {
		t.Fatalf("expected exactly 3 ids (heartbeats must carry none), got %d:\n%s", n, body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type = %q", ct)
	}
	if rec.Header().Get("X-Accel-Buffering") != "no" {
		t.Fatal("proxies must be told not to buffer")
	}
}

func TestServeCompletedRunReplaysWithoutHanging(t *testing.T) {
	run := NewRun(0)
	run.Publish(EventStatus, "running")
	run.Publish(EventDone, "{}")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/stream", nil)
	done := make(chan struct{})
	go func() {
		Serve(rec, req, run, 0, ServeOptions{})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a completed run must not hold the connection open")
	}
	if strings.Contains(rec.Body.String(), "heartbeat") {
		t.Fatal("a completed run needs no heartbeat")
	}
}

func TestServeStopsWhenClientDisconnects(t *testing.T) {
	run := NewRun(0)
	run.Publish(EventStatus, "running")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/stream", nil)
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)

	done := make(chan struct{})
	go func() {
		Serve(rec, req, run, 0, ServeOptions{})
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve must return when the client goes away")
	}
}
