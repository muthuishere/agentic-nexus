// Package discovery scans the agents/ root, compiles each folder (ADR 0001
// decision 2), and — in dev mode — hot-reloads on change via a polling
// watcher (zero new deps; 1s mtime scan is negligible at M0 scale).
package discovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/grounding"
	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/runtime"
)

// Entry is one discovered agent: its compiled form plus prebuilt grounding.
type Entry struct {
	Name     string
	Dir      string
	Manifest *manifest.Manifest
	Compiled *runtime.Compiled
	// DocsIndex is non-nil when the manifest declares grounding.docs.
	DocsIndex *grounding.DocsIndex
}

// LoadError is a folder that failed to compile — isolated, never fatal.
type LoadError struct {
	Dir string
	Err error
}

// ToolBuilder lets the host inject per-agent platform tools (cron tool) at
// compile time; it runs after grounding tools are appended. Nil is fine.
type ToolBuilder func(m *manifest.Manifest) []runtime.Tool

// Registry holds the current compiled agent set. Safe for concurrent use.
type Registry struct {
	root  string
	build ToolBuilder

	mu      sync.RWMutex
	entries map[string]*Entry
	errs    []LoadError
	// treeHash per dir for change detection (mtime+size of every file).
	hashes map[string]string
	// OnChange fires after every Scan that changed the registry (dev reload
	// notification; also where schedule sync hooks in). May be nil.
	OnChange func(added, updated, removed []string)
}

// NewRegistry builds a registry over root (the agents/ directory).
func NewRegistry(root string, build ToolBuilder) *Registry {
	return &Registry{
		root:    root,
		build:   build,
		entries: map[string]*Entry{},
		hashes:  map[string]string{},
	}
}

// Agents returns the current entries sorted by name.
func (r *Registry) Agents() []*Entry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Entry, 0, len(r.entries))
	for _, e := range r.entries {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get returns one entry by agent name.
func (r *Registry) Get(name string) (*Entry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.entries[name]
	return e, ok
}

// Errors returns the load errors from the most recent scan.
func (r *Registry) Errors() []LoadError {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]LoadError, len(r.errs))
	copy(out, r.errs)
	return out
}

// Scan walks the root once, compiling new/changed folders and dropping
// removed ones. It returns the change sets.
func (r *Registry) Scan(ctx context.Context) (added, updated, removed []string, err error) {
	dirs, err := agentDirs(r.root)
	if err != nil {
		return nil, nil, nil, err
	}

	seen := map[string]bool{}
	var errs []LoadError
	type update struct {
		dir   string
		hash  string
		entry *Entry
		old   string // old name when this dir was previously loaded
	}
	var changes []update

	r.mu.RLock()
	prevHashes := make(map[string]string, len(r.hashes))
	for k, v := range r.hashes {
		prevHashes[k] = v
	}
	dirToName := map[string]string{}
	for name, e := range r.entries {
		dirToName[e.Dir] = name
	}
	r.mu.RUnlock()

	for _, dir := range dirs {
		seen[dir] = true
		h, herr := treeHash(dir)
		if herr != nil {
			errs = append(errs, LoadError{Dir: dir, Err: herr})
			continue
		}
		if prevHashes[dir] == h {
			continue // unchanged
		}
		entry, cerr := r.compile(ctx, dir)
		if cerr != nil {
			errs = append(errs, LoadError{Dir: dir, Err: cerr})
			continue
		}
		changes = append(changes, update{dir: dir, hash: h, entry: entry, old: dirToName[dir]})
	}

	r.mu.Lock()
	// Deletions first: a name held by a folder that no longer exists must not
	// block the folder that would now legitimately claim it. Committing changes
	// before processing removals made a resolved conflict look unresolved for a
	// whole extra scan.
	for dir := range r.hashes {
		if !seen[dir] {
			delete(r.hashes, dir)
			if name, ok := dirToName[dir]; ok {
				if e, ok := r.entries[name]; ok && e.Dir == dir {
					e.Compiled.Close()
					delete(r.entries, name)
					removed = append(removed, name)
				}
			}
		}
	}

	for _, c := range changes {
		if c.old != "" && c.old != c.entry.Name {
			delete(r.entries, c.old)
		}
		// Two folders claiming one agent name is a genuine conflict: the name is
		// the agent's identity AND the mount point of its custom `api:` routes
		// (design D7), so silently letting the later folder win would move
		// someone else's routes. The conflicting folder fails, is reported, and
		// every other folder keeps working. Its hash is NOT recorded, so removing
		// the winner lets a later scan load it.
		if prev, ok := r.entries[c.entry.Name]; ok && prev.Dir != c.dir {
			errs = append(errs, LoadError{
				Dir: c.dir,
				Err: fmt.Errorf("agent name %q is already claimed by %s", c.entry.Name, prev.Dir),
			})
			c.entry.Compiled.Close()
			continue
		}
		if _, existed := r.hashes[c.dir]; existed {
			updated = append(updated, c.entry.Name)
		} else {
			added = append(added, c.entry.Name)
		}
		if old, ok := r.entries[c.entry.Name]; ok && old.Compiled != c.entry.Compiled {
			old.Compiled.Close()
		}
		r.entries[c.entry.Name] = c.entry
		r.hashes[c.dir] = c.hash
	}
	r.errs = errs
	r.mu.Unlock()

	if r.OnChange != nil && (len(added)+len(updated)+len(removed) > 0) {
		r.OnChange(added, updated, removed)
	}
	return added, updated, removed, nil
}

// compile builds one folder's entry: manifest, grounding tools, platform
// tools, toolnexus agent.
func (r *Registry) compile(ctx context.Context, dir string) (*Entry, error) {
	m, err := manifest.Load(dir)
	if err != nil {
		return nil, err
	}
	var tools []runtime.Tool
	var docsIdx *grounding.DocsIndex
	if m.Grounding.Docs {
		docsIdx, err = grounding.BuildDocsIndex(filepath.Join(dir, "docs"))
		if err != nil {
			return nil, fmt.Errorf("index docs: %w", err)
		}
		// The tool built here queries the shared index; per-run evidence
		// wiring happens in the executor via a fresh Evidence-bound tool.
		tools = append(tools, grounding.DocsTool(docsIdx, nil))
	}
	if m.Grounding.Code != "" {
		tools = append(tools, grounding.CodeTool(m.Grounding.Code, nil))
	}
	if r.build != nil {
		tools = append(tools, r.build(m)...)
	}
	c, err := runtime.Compile(ctx, m, tools)
	if err != nil {
		return nil, err
	}
	return &Entry{Name: m.Name, Dir: dir, Manifest: m, Compiled: c, DocsIndex: docsIdx}, nil
}

// Watch polls the root until ctx ends, rescanning every interval.
func (r *Registry) Watch(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_, _, _, _ = r.Scan(ctx)
		}
	}
}

// agentDirs lists immediate subdirectories of root holding an agent.yaml.
func agentDirs(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, "agent.yaml")); err == nil {
			out = append(out, dir)
		}
	}
	sort.Strings(out)
	return out, nil
}

// treeHash fingerprints a folder by every file's path, size, and mtime —
// cheap change detection without reading file contents.
func treeHash(dir string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s|%d|%d\n", path, info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
