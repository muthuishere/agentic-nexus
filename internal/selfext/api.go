package selfext

// Operator-facing mutation API (M2).
//
// The agent-facing tools in tools.go and the platform's HTTP write routes are two
// SURFACES over ONE pipeline. This file exposes that pipeline directly — same
// overlay → validate-with-the-real-parser → apply → diff → commit, same
// path-escape defences — so the server never grows a second file-mutation path.
//
// It adds two things the tool surface did not need:
//
//  1. MACHINE-READABLE REFUSALS. A tool renders an error as prose for a model to
//     read; an HTTP route has to pick a status code. Every refusal here carries a
//     Reason, so the mapping is a switch and not string matching.
//  2. THE `managed: code` GUARD. A folder the repository owns is not a legitimate
//     target for a write, whoever is asking — so the check lives in the pipeline,
//     which means the agent-facing tools inherit it too.

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/muthuishere/agentic-nexus/internal/manifest"
)

// Reason classifies a refused mutation.
type Reason string

const (
	// ReasonInvalid — the request itself is malformed (bad name, bad path,
	// unsupported content, or a manifest that does not parse/compile).
	ReasonInvalid Reason = "invalid"
	// ReasonNotFound — the target agent folder does not exist.
	ReasonNotFound Reason = "not_found"
	// ReasonExists — a create would overwrite an existing agent.
	ReasonExists Reason = "exists"
	// ReasonCodeManaged — the folder declares `managed: code`.
	ReasonCodeManaged Reason = "code_managed"
	// ReasonNoChange — the proposed content is byte-identical to what is there.
	ReasonNoChange Reason = "no_change"
	// ReasonInternal — an I/O or git failure; nothing the caller can fix.
	ReasonInternal Reason = "internal"
)

// Error is a refused mutation with its reason.
type Error struct {
	Reason Reason
	Msg    string
	Err    error
}

func (e *Error) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return string(e.Reason)
}

func (e *Error) Unwrap() error { return e.Err }

// refuse builds a classified refusal.
func refuse(reason Reason, format string, args ...any) *Error {
	return &Error{Reason: reason, Msg: fmt.Sprintf(format, args...)}
}

// wrapReason classifies an existing error.
func wrapReason(reason Reason, err error) *Error {
	return &Error{Reason: reason, Msg: err.Error(), Err: err}
}

// ReasonOf reports why a mutation failed. An error this package did not classify
// is ReasonInternal: an unexplained failure must never look like a caller
// mistake it could fix by retrying with different input.
func ReasonOf(err error) Reason {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ReasonInternal
}

// OperatorSession builds a mutation session for an OPERATOR surface (the HTTP
// write routes) rather than for an agent. `actor` is recorded as the mutation's
// author — a token id or a human-readable surface name, never a credential value
// — and `runID` correlates the mutation with whatever request produced it.
//
// It carries no `manage:` capabilities, and it must not: the tool gate in
// Session.Tools reads that list, while an operator write is authorized by the
// platform's write SCOPE before it ever reaches this package.
func (mgr *Manager) OperatorSession(actor, runID string) *Session {
	if actor == "" {
		actor = "operator"
	}
	return mgr.Session(&manifest.Manifest{Name: actor}, runID)
}

// CreateAgent writes a NEW agent folder's agent.yaml. It refuses
// (ReasonExists) if the agent is already there.
func (s *Session) CreateAgent(name, agentYAML string) (Mutation, error) {
	return s.writeAgent("agent_create", name, agentYAML, false)
}

// EditAgent replaces an EXISTING agent's agent.yaml. It refuses with
// ReasonNotFound when the folder is absent and ReasonCodeManaged when the folder
// on disk declares `managed: code`.
func (s *Session) EditAgent(name, agentYAML string) (Mutation, error) {
	return s.writeAgent("agent_edit", name, agentYAML, true)
}

// WriteSkill writes one file under an agent's skills/ tree. agent may be empty,
// which means this session's own agent (the tool behaviour).
func (s *Session) WriteSkill(agent, rel, content string) (Mutation, error) {
	const kind = "skill_write"
	if agent == "" {
		agent = s.manifest.Name
	}
	if err := safeSegment("agent", agent); err != nil {
		return Mutation{}, wrapReason(ReasonInvalid, err)
	}
	agentDir := filepath.Join(s.mgr.agentsRoot, agent)
	if _, err := os.Stat(filepath.Join(agentDir, "agent.yaml")); err != nil {
		return Mutation{}, refuse(ReasonNotFound, "agent %q not found under the agents tree", agent)
	}
	if err := codeManagedGuard(agentDir); err != nil {
		return Mutation{}, err
	}
	if err := validateRelPath(rel); err != nil {
		return Mutation{}, wrapReason(ReasonInvalid, err)
	}
	overlayRel := path.Join("skills", filepath.ToSlash(filepath.Clean(rel)))
	dest, err := resolveInTree(s.mgr.agentsRoot, path.Join(agent, overlayRel))
	if err != nil {
		return Mutation{}, wrapReason(ReasonInvalid, err)
	}
	if err := checkTextContent(rel, []byte(content)); err != nil {
		return Mutation{}, wrapReason(ReasonInvalid, err)
	}
	return s.apply(write{
		kind: kind, dest: dest, content: []byte(content),
		agentDir: agentDir, overlayRel: overlayRel, agentName: agent,
	})
}

// WriteWiki writes one file under the project's wiki tree.
func (s *Session) WriteWiki(rel, content string) (Mutation, error) {
	const kind = "wiki_write"
	if err := validateRelPath(rel); err != nil {
		return Mutation{}, wrapReason(ReasonInvalid, err)
	}
	dest, err := resolveInTree(s.mgr.wikiRoot, rel)
	if err != nil {
		return Mutation{}, wrapReason(ReasonInvalid, err)
	}
	if err := checkTextContent(rel, []byte(content)); err != nil {
		return Mutation{}, wrapReason(ReasonInvalid, err)
	}
	return s.apply(write{kind: kind, dest: dest, content: []byte(content)})
}

// writeAgent is the shared body of CreateAgent/EditAgent and of the
// agent_create / agent_edit tools.
func (s *Session) writeAgent(kind, name, content string, mustExist bool) (Mutation, error) {
	if err := safeSegment("agent", name); err != nil {
		return Mutation{}, wrapReason(ReasonInvalid, err)
	}
	if content == "" {
		return Mutation{}, refuse(ReasonInvalid, "manifest is required")
	}
	agentDir := filepath.Join(s.mgr.agentsRoot, name)
	dest, err := resolveInTree(s.mgr.agentsRoot, path.Join(name, "agent.yaml"))
	if err != nil {
		return Mutation{}, wrapReason(ReasonInvalid, err)
	}
	if err := checkTextContent("agent.yaml", []byte(content)); err != nil {
		return Mutation{}, wrapReason(ReasonInvalid, err)
	}
	_, statErr := os.Stat(dest)
	switch {
	case mustExist && statErr != nil:
		return Mutation{}, refuse(ReasonNotFound, "agent %q not found under the agents tree", name)
	case !mustExist && statErr == nil:
		return Mutation{}, refuse(ReasonExists, "agent %q already exists; edit it instead", name)
	}
	if statErr == nil {
		// Only an EXISTING folder can be code-owned; a create has nothing to
		// protect yet.
		if err := codeManagedGuard(agentDir); err != nil {
			return Mutation{}, err
		}
	}
	return s.apply(write{
		kind: kind, dest: dest, content: []byte(content),
		agentDir: agentDir, overlayRel: "agent.yaml", agentName: name,
	})
}

// codeManagedGuard refuses a mutation to a folder the repository owns.
//
// A folder whose manifest does not currently parse is NOT protected: it cannot
// state an ownership claim, and refusing to touch it would make a broken folder
// unfixable through the very surface meant to fix it.
func codeManagedGuard(agentDir string) error {
	m, err := manifest.Load(agentDir)
	if err != nil {
		return nil
	}
	if m.CodeManaged() {
		return refuse(ReasonCodeManaged,
			"agent %q declares managed: code, so it is owned by the repository and read-only here; edit the folder in git instead",
			m.Name)
	}
	return nil
}
