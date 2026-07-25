package stream

import (
	"testing"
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
