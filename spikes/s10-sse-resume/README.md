# S10 — resumable SSE run streaming (shape-finding)

Streaming run endpoint: `GET /runs/{id}/stream` emits SSE from a producer
goroutine, and a client that drops can reconnect with `Last-Event-ID` and
resume seamlessly — replay of what it missed, stitched to the live tail,
no gaps, no duplicates.

## Wire shape

```
GET /runs/{id}/stream
Last-Event-ID: 3            ← optional; absent = from the start (cursor 0)

200 OK
Content-Type: text/event-stream
Cache-Control: no-cache
X-Accel-Buffering: no       ← defeats reverse-proxy buffering (nginx et al.)

id: 4
event: chunk
data: chunk-4

id: 11
event: status
data: completed

id: 12
event: done
data:
```

- **Event IDs are monotonically increasing per run, starting at 1.** The ID is
  the resume cursor; `Last-Event-ID: n` means "I have everything ≤ n".
- **Event types:** `chunk` (agent output), `status` (lifecycle), `done`
  (terminal — always the last event; the server closes the stream after it).
- Data is single-line in this spike; multi-line payloads would need standard
  SSE `data:`-per-line splitting (or JSON-encode, which M0 should do anyway).

## Core shape (`stream.go`)

- `Run` — one append-only event log per run: `Publish(type, data)` assigns the
  next ID, retains the event in a **ring buffer (cap 1024,
  `DefaultRingCap`)**, and fans out to live subscribers. `done` completes the
  run; a completed run is immutable (`Publish` panics).
- `Subscribe(after uint64) (replay []Event, live <-chan Event, cancel func())`
  — **the no-gap/no-dupe guarantee lives here**: the replay snapshot and the
  live-channel registration happen under one mutex hold, so the first live
  event is exactly the successor of the last replayed one. Completed run ⇒
  `live == nil`, replay ends with `done`.
- HTTP layer is a thin framer: write replay, flush, then `select` on
  `r.Context().Done()` (client gone) vs the live channel (flush per event).

## Sizing & truncation

Ring cap 1024 comfortably holds an agent turn (tens to low hundreds of
chunks). A client further behind than the ring resumes from the oldest
retained event — documented truncation, not an error. Subscriber channels are
buffered to the same cap; a subscriber slower than that is dropped (channel
closed) and reconnects via `Last-Event-ID`, i.e. the ring is the single
recovery mechanism for every slow-consumer case.

## Edge cases found

- **Replay/live race** — naive "copy ring, then register channel" outside one
  lock loses events published in between. Registering the live channel in the
  same critical section as the replay snapshot removes the race by
  construction.
- **Flush discipline** — SSE needs `http.Flusher.Flush()` per live event or
  the client sees nothing until buffer pressure; replay can be flushed as one
  batch.
- **`Last-Event-ID` handling** — absent header = cursor 0; non-numeric = 400.
  Note the header is only auto-sent by browser `EventSource`; custom clients
  must set it explicitly.
- **Completed-run subscribers** — must get replay-then-EOF without touching
  the subscriber machinery (`live == nil` branch), or they'd hang waiting on
  a channel nothing will ever write to.
- **Disconnect detection** — `r.Context().Done()` fires when the client
  closes the body; without selecting on it the handler goroutine leaks until
  the run completes.

## Verify

```
go test ./... -race
```

All green (unit: cursor table, ring eviction, header table; e2e over
`httptest.Server` + a real `http.Client` with a manual SSE parser: client A
reads 3 and drops, client B resumes mid-production at `Last-Event-ID: 3` and
gets exactly 4..N+done, late client C gets the full 1..N+done replay).
