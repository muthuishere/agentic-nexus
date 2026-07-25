// Package stream is the resumable SSE run-stream kernel (S10 shape, ported):
// per-run append-only event logs with monotonic IDs in a fixed-capacity ring.
//
// Shape under test:
//   - one Run = one append-only event log with monotonically increasing IDs
//     (1-based), retained in a fixed-capacity ring buffer;
//   - subscribers attach with an "after" cursor (Last-Event-ID) and get
//     replay-then-live-tail with no gap and no duplicate, because replay
//     snapshot + live registration happen under the same lock;
//   - the HTTP layer is a thin SSE framer over Subscribe.
package stream

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// EventType is the SSE `event:` field value.
type EventType string

const (
	EventChunk  EventType = "chunk"
	EventStatus EventType = "status"
	EventDone   EventType = "done"
)

// Event is one item in a run's stream. ID is monotonically increasing per
// run, starting at 1. Data must be a single line for this spike (the SSE
// framer does not split multi-line payloads).
type Event struct {
	ID   uint64
	Type EventType
	Data string
}

// DefaultRingCap is the number of most-recent events a run retains for
// replay. 1024 comfortably covers an agent turn (a turn is typically tens to
// low hundreds of chunks); a client that falls further behind than the ring
// reconnects and resumes from the oldest retained event (documented
// truncation, not an error).
const DefaultRingCap = 1024

// subscriber channel buffer: same as the ring, so a live subscriber can never
// be more behind than replay could fix anyway. If it still overflows the
// subscriber is dropped (channel closed) and must reconnect with its last ID.
const subBufCap = DefaultRingCap

// Run is a single streamable run: a producer appends events, any number of
// subscribers replay + tail them.
type Run struct {
	mu      sync.Mutex
	ring    []Event // ordered, ring[0] is the oldest retained
	ringCap int
	nextID  uint64
	done    bool
	subs    map[chan Event]struct{}
}

// NewRun creates a run with the given ring capacity (<=0 means DefaultRingCap).
func NewRun(ringCap int) *Run {
	if ringCap <= 0 {
		ringCap = DefaultRingCap
	}
	return &Run{
		ringCap: ringCap,
		nextID:  1,
		subs:    make(map[chan Event]struct{}),
	}
}

// Publish appends an event to the log, assigns it the next ID, retains it in
// the ring, and fans it out to live subscribers. Publishing EventDone marks
// the run complete and closes all live subscriber channels after delivery.
// Publish panics if called after done — a completed run is immutable.
func (r *Run) Publish(t EventType, data string) Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done {
		panic("ssestream: Publish after done")
	}
	ev := Event{ID: r.nextID, Type: t, Data: data}
	r.nextID++
	r.ring = append(r.ring, ev)
	if len(r.ring) > r.ringCap {
		r.ring = r.ring[1:]
	}
	for ch := range r.subs {
		select {
		case ch <- ev:
		default:
			// Subscriber too slow even for a ring-sized buffer: drop it.
			// It reconnects with Last-Event-ID and replays.
			close(ch)
			delete(r.subs, ch)
		}
	}
	if t == EventDone {
		r.done = true
		for ch := range r.subs {
			close(ch)
			delete(r.subs, ch)
		}
	}
	return ev
}

// Done reports whether the run has published its terminal event.
func (r *Run) Done() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.done
}

// Subscribe returns every retained event with ID > after (replay), plus — if
// the run is still producing — a live channel carrying all subsequent events
// and a cancel func the caller must invoke when it stops reading. For a
// completed run the channel is nil.
//
// Replay and live registration happen under one lock, so the first live event
// is exactly replay's successor: no gap, no duplicate.
func (r *Run) Subscribe(after uint64) (replay []Event, live <-chan Event, cancel func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ev := range r.ring {
		if ev.ID > after {
			replay = append(replay, ev)
		}
	}
	if r.done {
		return replay, nil, func() {}
	}
	ch := make(chan Event, subBufCap)
	r.subs[ch] = struct{}{}
	return replay, ch, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, ok := r.subs[ch]; ok {
			delete(r.subs, ch)
			close(ch)
		}
	}
}

// Registry is an in-memory map of run ID -> *Run.
type Registry struct {
	mu   sync.Mutex
	runs map[string]*Run
}

func NewRegistry() *Registry {
	return &Registry{runs: make(map[string]*Run)}
}

// Create registers a new run under id and returns it.
func (g *Registry) Create(id string) *Run {
	g.mu.Lock()
	defer g.mu.Unlock()
	run := NewRun(DefaultRingCap)
	g.runs[id] = run
	return run
}

func (g *Registry) Get(id string) (*Run, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	run, ok := g.runs[id]
	return run, ok
}

// WriteSSE frames one event onto an SSE response body.
func WriteSSE(w io.Writer, ev Event) {
	fmt.Fprintf(w, "id: %d\nevent: %s\n", ev.ID, ev.Type)
	// One `data:` line PER LINE of payload, per the SSE spec: a raw newline
	// inside a single data line would terminate the field, and a blank line
	// would end the event early — so a multi-line payload (an error with a
	// stack, a formatted answer) would corrupt the stream and every event after
	// it. The client rejoins the lines with "\n".
	for _, line := range strings.Split(ev.Data, "\n") {
		fmt.Fprintf(w, "data: %s\n", line)
	}
	fmt.Fprint(w, "\n")
}

// WriteComment writes an SSE comment line. Comments are ignored by every
// conformant client, which is exactly what makes them the standard keep-alive:
// they keep the connection and any intermediary's idle timer alive without
// appearing in the event stream.
func WriteComment(w io.Writer, text string) {
	fmt.Fprintf(w, ": %s\n\n", strings.ReplaceAll(text, "\n", " "))
}

// WriteRetry tells the client how long to wait before reconnecting. Paired with
// Last-Event-ID replay, this is what makes a dropped connection self-healing.
func WriteRetry(w io.Writer, d time.Duration) {
	fmt.Fprintf(w, "retry: %d\n\n", d.Milliseconds())
}

// DefaultHeartbeat is how often an idle stream emits a keep-alive comment.
// Reverse proxies commonly close an idle response after 30-60s (nginx
// proxy_read_timeout defaults to 60s; several managed load balancers are
// shorter), and a run can legitimately be idle far longer than that — a
// workflow suspended on a human approval, or an agent thinking between chunks.
// 15s stays comfortably inside the shortest timeouts in common use.
const DefaultHeartbeat = 15 * time.Second

// DefaultRetry is the reconnect hint sent to clients.
const DefaultRetry = 2 * time.Second

// ServeOptions tunes Serve.
type ServeOptions struct {
	// Heartbeat is the idle keep-alive interval (<=0 ⇒ DefaultHeartbeat).
	// Explicitly set a negative value to disable heartbeats.
	Heartbeat time.Duration
	// Retry is the client reconnect hint (<=0 ⇒ DefaultRetry).
	Retry time.Duration
	// Ticks replaces the internal heartbeat ticker in tests, so heartbeat
	// behaviour is asserted deterministically rather than by sleeping.
	Ticks <-chan time.Time
}

// Serve streams a run as SSE: replay everything after the cursor, then tail it
// live, emitting keep-alive comments while idle. It returns when the run
// completes or the client disconnects.
//
// Every SSE response in the platform goes through here so the framing,
// anti-buffering headers, heartbeats and reconnect hint are identical for agent
// runs and workflow runs — one place to be correct.
func Serve(w http.ResponseWriter, r *http.Request, run *Run, after uint64, opts ServeOptions) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	// Tell nginx and friends not to buffer this response; without it a proxy can
	// hold events until its buffer fills, which looks exactly like a hung agent.
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	retry := opts.Retry
	if retry <= 0 {
		retry = DefaultRetry
	}
	WriteRetry(w, retry)

	replay, live, cancel := run.Subscribe(after)
	defer cancel()
	for _, ev := range replay {
		WriteSSE(w, ev)
	}
	flusher.Flush()
	if live == nil {
		return
	}

	ticks := opts.Ticks
	if ticks == nil && opts.Heartbeat >= 0 {
		interval := opts.Heartbeat
		if interval <= 0 {
			interval = DefaultHeartbeat
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		ticks = t.C
	}

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-live:
			if !ok {
				return
			}
			WriteSSE(w, ev)
			flusher.Flush()
		case <-ticks:
			// Idle: hold the connection open. A comment carries no event id, so
			// it cannot disturb a client's Last-Event-ID cursor.
			WriteComment(w, "heartbeat")
			flusher.Flush()
		}
	}
}

// ParseLastEventID maps an absent header to cursor 0 (from the start).
func ParseLastEventID(h string) (uint64, error) {
	if h == "" {
		return 0, nil
	}
	return strconv.ParseUint(h, 10, 64)
}
