package discovery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeAgent(t *testing.T, root, name, yaml string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestScanDiscoversAgentsAndIsolatesBrokenFolder(t *testing.T) {
	root := t.TempDir()
	writeAgent(t, root, "alpha", "does: a\n")
	writeAgent(t, root, "beta", "does: b\n")
	writeAgent(t, root, "broken", "does: [unclosed\n")

	r := NewRegistry(root, nil)
	added, updated, removed, err := r.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 2 || len(updated) != 0 || len(removed) != 0 {
		t.Fatalf("added=%v updated=%v removed=%v", added, updated, removed)
	}
	if len(r.Agents()) != 2 {
		t.Fatalf("agents: %d", len(r.Agents()))
	}
	errs := r.Errors()
	if len(errs) != 1 || !strings.Contains(errs[0].Dir, "broken") {
		t.Fatalf("errors: %+v", errs)
	}
}

// Two folders claiming one agent name is a conflict, not a race the later
// folder wins: the name is also the mount point of that folder's custom `api:`
// routes (M1 design D7). The loser is reported and isolated; everyone else works.
func TestScanReportsAgentNameConflictAndIsolatesIt(t *testing.T) {
	root := t.TempDir()
	writeAgent(t, root, "alpha", "name: shared\ndoes: first\n")
	writeAgent(t, root, "beta", "name: shared\ndoes: second\n")
	writeAgent(t, root, "gamma", "does: unaffected\n")

	r := NewRegistry(root, nil)
	if _, _, _, err := r.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.Agents()) != 2 {
		t.Fatalf("agents: %+v", r.Agents())
	}
	if _, ok := r.Get("gamma"); !ok {
		t.Fatal("the conflict must not take down an unrelated folder")
	}
	e, ok := r.Get("shared")
	if !ok || !strings.HasSuffix(e.Dir, "alpha") {
		t.Fatalf("first folder should own the name: %+v", e)
	}
	errs := r.Errors()
	if len(errs) != 1 || !strings.Contains(errs[0].Dir, "beta") || !strings.Contains(errs[0].Err.Error(), "already claimed") {
		t.Fatalf("conflict not reported: %+v", errs)
	}

	// Removing the winner frees the name for the folder that lost.
	if err := os.RemoveAll(filepath.Join(root, "alpha")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := r.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	e, ok = r.Get("shared")
	if !ok || !strings.HasSuffix(e.Dir, "beta") {
		t.Fatalf("name not released to beta: %+v (errors %+v)", e, r.Errors())
	}
	if len(r.Errors()) != 0 {
		t.Fatalf("conflict still reported after it was resolved: %+v", r.Errors())
	}
}

func TestScanDetectsChangeAddRemove(t *testing.T) {
	root := t.TempDir()
	alphaDir := writeAgent(t, root, "alpha", "does: a\n")

	r := NewRegistry(root, nil)
	if _, _, _, err := r.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}

	// mtime granularity: force a visible change.
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(alphaDir, "agent.yaml"), []byte("does: a-changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeAgent(t, root, "gamma", "does: g\n")

	added, updated, _, err := r.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 || added[0] != "gamma" || len(updated) != 1 || updated[0] != "alpha" {
		t.Fatalf("added=%v updated=%v", added, updated)
	}
	e, _ := r.Get("alpha")
	if e.Manifest.Does != "a-changed" {
		t.Fatalf("not recompiled: %+v", e.Manifest)
	}

	if err := os.RemoveAll(alphaDir); err != nil {
		t.Fatal(err)
	}
	_, _, removed, err := r.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != "alpha" {
		t.Fatalf("removed=%v", removed)
	}
	if _, ok := r.Get("alpha"); ok {
		t.Fatal("alpha still present")
	}
}

func TestGroundingToolsInjectedFromManifest(t *testing.T) {
	root := t.TempDir()
	dir := writeAgent(t, root, "grounded", "does: g\ngrounding:\n  docs: true\n")
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docs", "faq.md"), []byte("Resets happen in Settings."), 0o644); err != nil {
		t.Fatal(err)
	}
	r := NewRegistry(root, nil)
	if _, _, _, err := r.Scan(context.Background()); err != nil {
		t.Fatal(err)
	}
	e, ok := r.Get("grounded")
	if !ok {
		t.Fatal("agent missing")
	}
	if e.DocsIndex == nil || e.DocsIndex.Len() == 0 {
		t.Fatal("docs index not built")
	}
	var names []string
	for _, tool := range e.Compiled.Agent.Spec.Tools {
		names = append(names, tool.Name)
	}
	if !contains(names, "grounding_docs") {
		t.Fatalf("tools: %v", names)
	}
}

func TestWatchReloads(t *testing.T) {
	root := t.TempDir()
	r := NewRegistry(root, nil)
	changed := make(chan struct{}, 4)
	r.OnChange = func(a, u, rm []string) { changed <- struct{}{} }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Watch(ctx, 20*time.Millisecond)

	writeAgent(t, root, "late", "does: l\n")
	select {
	case <-changed:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher never picked up the new folder")
	}
	if _, ok := r.Get("late"); !ok {
		t.Fatal("late agent not registered")
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
