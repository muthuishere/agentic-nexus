// Package ssestream is spike S10: a streaming run endpoint with resumable SSE.
//
// Shape under test:
//   - one Run = one append-only event log with monotonically increasing IDs
//     (1-based), retained in a fixed-capacity ring buffer;
//   - subscribers attach with an "after" cursor (Last-Event-ID) and get
//     replay-then-live-tail with no gap and no duplicate, because replay
//     snapshot + live registration happen under the same lock;
//   - the HTTP layer is a thin SSE framer over Subscribe.
package ssestream

import (
	"fmt"
	"net/http"
	"strconv"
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

// StartFakeTurn simulates an agent turn on run: n chunk events with delay
// between them, then a status event, then done.
func StartFakeTurn(run *Run, n int, delay time.Duration) {
	go func() {
		for i := 1; i <= n; i++ {
			run.Publish(EventChunk, fmt.Sprintf("chunk-%d", i))
			time.Sleep(delay)
		}
		run.Publish(EventStatus, "completed")
		run.Publish(EventDone, "")
	}()
}

// Handler serves GET /runs/{id}/stream as SSE with Last-Event-ID resume.
func Handler(reg *Registry) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /runs/{id}/stream", func(w http.ResponseWriter, r *http.Request) {
		run, ok := reg.Get(r.PathValue("id"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		after, err := parseLastEventID(r.Header.Get("Last-Event-ID"))
		if err != nil {
			http.Error(w, "bad Last-Event-ID", http.StatusBadRequest)
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no") // defeat reverse-proxy buffering
		w.WriteHeader(http.StatusOK)

		replay, live, cancel := run.Subscribe(after)
		defer cancel()

		for _, ev := range replay {
			writeSSE(w, ev)
		}
		flusher.Flush() // flush replay as one batch, then per live event

		if live == nil {
			return // completed run: full replay ended with done
		}
		ctx := r.Context()
		for {
			select {
			case <-ctx.Done():
				return // client went away
			case ev, ok := <-live:
				if !ok {
					return // run completed (done was the last event delivered)
				}
				writeSSE(w, ev)
				flusher.Flush()
			}
		}
	})
	return mux
}

func writeSSE(w http.ResponseWriter, ev Event) {
	fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, ev.Data)
}

// parseLastEventID maps an absent header to cursor 0 (from the start).
func parseLastEventID(h string) (uint64, error) {
	if h == "" {
		return 0, nil
	}
	return strconv.ParseUint(h, 10, 64)
}
