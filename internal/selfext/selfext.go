// Package selfext is the platform's living layer (ADR 0001 decision 7, M1
// design D8): an agent whose manifest declares `manage:` may create and edit
// agents, skills, and wiki files through platform tools.
//
// Every mutation goes through ONE pipeline — overlay → validate → apply → diff
// → commit — and the verifier stays OUTSIDE that loop: nothing here lets an
// agent mark its own work correct.
//
// Writes are confined to the project's agents/ and wiki/ trees by
// resolveInTree (see paths.go): traversal, absolute paths, hidden components,
// secret stores (vault, *.env), and symlinks that leave the tree are refused
// before anything is written.
package selfext

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/runtime"
)

// compileTimeout bounds overlay validation (skill loading does file I/O only).
const compileTimeout = 30 * time.Second

// CommitIdentity is the author/committer used for agent-authored commits. Empty
// fields mean "use whatever git is already configured with" — the platform never
// rewrites the operator's git config.
type CommitIdentity struct {
	Name  string
	Email string
}

// Config configures the self-extension manager.
type Config struct {
	// Root is the project root: the folder holding agents/ and wiki/.
	Root string
	// AgentsDir / WikiDir are Root-relative tree names (defaults: agents, wiki).
	AgentsDir string
	WikiDir   string
	// Commit identifies agent-authored commits; optional.
	Commit CommitIdentity
	// DisableGit skips the commit step even in a git project.
	DisableGit bool
	// Now is injectable for tests; defaults to time.Now.
	Now func() time.Time
}

// Manager owns the project trees, serializes mutations, and records them.
type Manager struct {
	root       string
	agentsRoot string
	wikiRoot   string
	commit     CommitIdentity
	disableGit bool
	now        func() time.Time

	mu sync.Mutex // one mutation (and one git index operation) at a time
}

// NewManager validates the configuration and ensures the managed trees exist.
func NewManager(cfg Config) (*Manager, error) {
	if cfg.Root == "" {
		return nil, fmt.Errorf("selfext: Root is required")
	}
	root, err := filepath.Abs(cfg.Root)
	if err != nil {
		return nil, err
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("selfext: project root %s is not a directory", root)
	}
	agentsDir, wikiDir := cfg.AgentsDir, cfg.WikiDir
	if agentsDir == "" {
		agentsDir = "agents"
	}
	if wikiDir == "" {
		wikiDir = "wiki"
	}
	for _, d := range []string{agentsDir, wikiDir} {
		if err := safeSegment("tree", d); err != nil {
			return nil, fmt.Errorf("selfext: %w", err)
		}
	}
	mgr := &Manager{
		root:       root,
		agentsRoot: filepath.Join(root, agentsDir),
		wikiRoot:   filepath.Join(root, wikiDir),
		commit:     cfg.Commit,
		disableGit: cfg.DisableGit,
		now:        cfg.Now,
	}
	if mgr.now == nil {
		mgr.now = time.Now
	}
	for _, tree := range []string{mgr.agentsRoot, mgr.wikiRoot} {
		if err := os.MkdirAll(tree, 0o755); err != nil {
			return nil, fmt.Errorf("selfext: create %s: %w", tree, err)
		}
	}
	return mgr, nil
}

// AgentsRoot is the managed agents/ tree.
func (mgr *Manager) AgentsRoot() string { return mgr.agentsRoot }

// WikiRoot is the managed wiki/ tree.
func (mgr *Manager) WikiRoot() string { return mgr.wikiRoot }

// Mutation is one applied change, as it appears in the run record.
type Mutation struct {
	Kind      string    `json:"kind"`  // agent_create | agent_edit | skill_write | wiki_write
	Agent     string    `json:"agent"` // the agent that made the change
	RunID     string    `json:"run_id"`
	Path      string    `json:"path"` // project-relative, slash-separated
	Diff      string    `json:"diff"`
	Commit    string    `json:"commit,omitempty"` // "" when the project is not a git repo
	AppliedAt time.Time `json:"applied_at"`
}

// Session scopes the mutation tools to ONE agent and ONE run: tools are gated
// by that agent's `manage:` list, and every applied mutation is recorded
// against the run id (the scoping pattern of scheduler.CronTools).
type Session struct {
	mgr      *Manager
	manifest *manifest.Manifest
	runID    string

	mu   sync.Mutex
	muts []Mutation
}

// Session builds the per-run mutation session for one agent.
func (mgr *Manager) Session(m *manifest.Manifest, runID string) *Session {
	return &Session{mgr: mgr, manifest: m, runID: runID}
}

// Mutations returns the mutations applied during this session, in order.
func (s *Session) Mutations() []Mutation {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Mutation, len(s.muts))
	copy(out, s.muts)
	return out
}

// write is one proposed file write, fully described before anything touches the
// project: dest is the validated absolute target, and overlay* say how to
// validate it as a real agent folder.
type write struct {
	kind    string // tool name, recorded as Mutation.Kind
	dest    string // absolute destination inside a managed tree
	content []byte

	// agentDir is the agent folder the write belongs to ("" ⇒ wiki write:
	// no manifest compile, content validation only).
	agentDir string
	// overlayRel is dest relative to agentDir (e.g. agent.yaml,
	// skills/greet/SKILL.md).
	overlayRel string
	// agentName, when set, must equal the overlay manifest's resolved name.
	agentName string
}

// apply runs the pipeline: overlay → validate → apply → diff → commit → record.
// On any validation failure NOTHING is written and the error is returned for the
// agent to read and correct.
func (s *Session) apply(w write) (Mutation, error) {
	s.mgr.mu.Lock()
	defer s.mgr.mu.Unlock()

	old, err := os.ReadFile(w.dest)
	if err != nil && !os.IsNotExist(err) {
		return Mutation{}, err
	}

	if w.agentDir != "" {
		if err := s.validateOverlay(w); err != nil {
			// A validation failure is the caller's to fix, and the message is the
			// real parser's — classified so an HTTP surface can answer 400.
			return Mutation{}, wrapReason(ReasonInvalid, err)
		}
	}

	rel, err := filepath.Rel(s.mgr.root, w.dest)
	if err != nil {
		return Mutation{}, err
	}
	rel = filepath.ToSlash(rel)
	diff := unifiedDiff(rel, old, w.content)
	if diff == "" {
		return Mutation{}, refuse(ReasonNoChange, "no change: %s already has exactly this content", rel)
	}
	if err := atomicWrite(w.dest, w.content); err != nil {
		return Mutation{}, err
	}

	mut := Mutation{
		Kind:      w.kind,
		Agent:     s.manifest.Name,
		RunID:     s.runID,
		Path:      rel,
		Diff:      diff,
		AppliedAt: s.mgr.now().UTC(),
	}
	var commitErr error
	if !s.mgr.disableGit {
		msg := fmt.Sprintf("selfext(%s): %s\n\nagent: %s\nrun: %s\n", w.kind, rel, s.manifest.Name, s.runID)
		mut.Commit, commitErr = s.mgr.commitFile(w.dest, msg)
	}
	s.mu.Lock()
	s.muts = append(s.muts, mut)
	s.mu.Unlock()
	return mut, commitErr
}

// validateOverlay copies the owning agent folder to a temp overlay, writes the
// proposed file there, and validates it with the REAL manifest parser and the
// real compiler. The project itself is never touched.
func (s *Session) validateOverlay(w write) error {
	tmp, err := os.MkdirTemp("", "selfext-overlay-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	overlay := filepath.Join(tmp, filepath.Base(w.agentDir))
	if fi, err := os.Stat(w.agentDir); err == nil && fi.IsDir() {
		if err := copyTree(w.agentDir, overlay); err != nil {
			return err
		}
	} else if err := os.MkdirAll(overlay, 0o755); err != nil {
		return err
	}
	if err := atomicWrite(filepath.Join(overlay, filepath.FromSlash(w.overlayRel)), w.content); err != nil {
		return err
	}

	m, err := manifest.Load(overlay)
	if err != nil {
		return fmt.Errorf("invalid agent folder: %v", redactPath(err.Error(), tmp))
	}
	if w.agentName != "" && m.Name != w.agentName {
		return fmt.Errorf("manifest name %q does not match the agent folder name %q; drop the name key or make them match", m.Name, w.agentName)
	}
	ctx, cancel := context.WithTimeout(context.Background(), compileTimeout)
	defer cancel()
	compiled, err := runtime.Compile(ctx, m, nil)
	if err != nil {
		return fmt.Errorf("agent folder does not compile: %v", redactPath(err.Error(), tmp))
	}
	compiled.Close()
	return nil
}

// redactPath keeps the temp overlay location out of messages handed to an agent
// (it is an implementation detail and a confusing path to "fix").
func redactPath(msg, tmp string) string {
	return strings.ReplaceAll(msg, tmp+string(filepath.Separator), "")
}

// atomicWrite writes content to path via a same-directory temp file + rename,
// so a failed write can never leave a half-written manifest behind.
func atomicWrite(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".selfext-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o644); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// copyTree copies a folder's regular files (symlinks are skipped, never
// followed) into dst.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil // symlinks and specials are not copied into an overlay
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}
