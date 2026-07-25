package store

import (
	"strings"
	"testing"
)

func sourcesCases() []storeCase {
	return []storeCase{
		{"run sources round-trip", caseRunSourcesRoundTrip},
		{"run sources survive reopen", caseRunSourcesSurviveReopen},
		{"run sources are re-saved, never duplicated", caseRunSourcesUpsert},
		{"run sources cap passage text", caseRunSourcesCapText},
		{"run sources cap passage count", caseRunSourcesCapCount},
		{"run sources of an unknown run are empty", caseRunSourcesUnknownRun},
		{"empty run sources write nothing", caseRunSourcesEmpty},
	}
}

func caseRunSourcesRoundTrip(t *testing.T, f *fixture) {
	s := f.open(t)
	want := []RunSource{
		{Source: "docs/architecture.md#L10", Text: "The gateway holds provider keys in the environment."},
		{Source: "docs/runbook.md#L3", Text: "A run is durable the moment its row exists."},
	}
	if err := s.SaveRunSources("r1", want); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := s.RunSources("r1")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.Dropped != 0 {
		t.Fatalf("nothing should be dropped: %+v", got)
	}
	if len(got.Sources) != len(want) {
		t.Fatalf("got %d passages, want %d", len(got.Sources), len(want))
	}
	for i, p := range got.Sources {
		if p.Source != want[i].Source || p.Text != want[i].Text || p.Truncated {
			t.Fatalf("passage %d did not round-trip: %+v", i, p)
		}
	}
}

func caseRunSourcesSurviveReopen(t *testing.T, f *fixture) {
	s := f.open(t)
	if err := s.SaveRunSources("r1", []RunSource{{Source: "a", Text: "b"}}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s2 := f.open(t)
	got, err := s2.RunSources("r1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sources) != 1 || got.Sources[0].Text != "b" {
		t.Fatalf("after reopen: %+v", got)
	}
}

func caseRunSourcesUpsert(t *testing.T, f *fixture) {
	s := f.open(t)
	if err := s.SaveRunSources("r1", []RunSource{{Source: "a", Text: "first"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveRunSources("r1", []RunSource{{Source: "a", Text: "second"}, {Source: "b", Text: "third"}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.RunSources("r1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sources) != 2 || got.Sources[0].Text != "second" {
		t.Fatalf("re-save must replace the run's passages, not append: %+v", got)
	}
}

// caseRunSourcesCapText: passages are document text, so the per-passage size is
// capped. A clipped passage says so rather than lying about what was retrieved.
func caseRunSourcesCapText(t *testing.T, f *fixture) {
	s := f.open(t)
	huge := strings.Repeat("x", MaxRunSourceTextBytes+5000)
	if err := s.SaveRunSources("r1", []RunSource{{Source: "big.md", Text: huge}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.RunSources("r1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sources) != 1 {
		t.Fatalf("passages: %+v", got)
	}
	p := got.Sources[0]
	if len(p.Text) > MaxRunSourceTextBytes {
		t.Fatalf("passage text not capped: %d bytes (max %d)", len(p.Text), MaxRunSourceTextBytes)
	}
	if !p.Truncated {
		t.Fatalf("a clipped passage must be marked truncated: %+v", p)
	}
	if p.Source != "big.md" {
		t.Fatalf("the source must survive truncation: %+v", p)
	}
}

func caseRunSourcesCapCount(t *testing.T, f *fixture) {
	s := f.open(t)
	many := make([]RunSource, MaxRunSources+7)
	for i := range many {
		many[i] = RunSource{Source: "doc.md", Text: "passage"}
	}
	if err := s.SaveRunSources("r1", many); err != nil {
		t.Fatal(err)
	}
	got, err := s.RunSources("r1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sources) != MaxRunSources {
		t.Fatalf("kept %d passages, want the cap %d", len(got.Sources), MaxRunSources)
	}
	// The overflow is REPORTED, never silently swallowed.
	if got.Dropped != 7 {
		t.Fatalf("dropped = %d, want 7", got.Dropped)
	}
}

func caseRunSourcesUnknownRun(t *testing.T, f *fixture) {
	s := f.open(t)
	got, err := s.RunSources("nope")
	if err != nil {
		t.Fatalf("an unknown run is empty, not an error: %v", err)
	}
	if len(got.Sources) != 0 || got.Dropped != 0 {
		t.Fatalf("unknown run: %+v", got)
	}
}

func caseRunSourcesEmpty(t *testing.T, f *fixture) {
	s := f.open(t)
	if err := s.SaveRunSources("r1", nil); err != nil {
		t.Fatalf("saving no passages must be a clean no-op: %v", err)
	}
	got, err := s.RunSources("r1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Sources) != 0 {
		t.Fatalf("empty save wrote passages: %+v", got)
	}
}
