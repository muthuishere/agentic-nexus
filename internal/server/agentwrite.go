package server

// Agent-folder write API (M2). ADR 0001 decision 2 says the folders are the ONE
// source of truth, so "create an agent in the dashboard" must mean "write a
// folder on disk" — not a database row the folders know nothing about.
//
// This file is a thin HTTP shell over internal/selfext, deliberately: that
// package already does overlay → validate-with-the-real-parser → apply → diff →
// git-commit, with the path-escape defences and the tests to match. A second
// file-mutation path would be a second set of those defences to keep correct.
//
// Two refusals matter here:
//
//   - `managed: code` — a folder the repository owns is not a legitimate target
//     for an API write. That is 409 (a conflict with the resource's state), NOT
//     403: 403 would say "your token is wrong", when in fact no token can edit
//     this folder.
//   - an invalid manifest — validated in a temp overlay by the REAL parser, so a
//     rejected write leaves the project byte-identical.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/muthuishere/agentic-nexus/internal/authz"
	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/selfext"
)

// maxManifestBody bounds an agent.yaml upload. selfext caps the file content
// itself; this is the HTTP-level bound on the envelope.
const maxManifestBody = 1 << 20

// agentWriteRequest is the body of both write routes. Name is read from the body
// on create and from the path on edit.
type agentWriteRequest struct {
	Name string `json:"name,omitempty"`
	// Manifest is the FULL agent.yaml text. A partial patch is deliberately not
	// supported: the file on disk is the source of truth, so a write states it
	// completely and the diff in the response shows exactly what changed.
	Manifest string `json:"manifest"`
}

// selfExtReady reports whether a managed agents tree is wired. Nil ⇒ 503: a
// server with no managed tree must not pretend it wrote a folder.
func (s *Server) selfExtReady(w http.ResponseWriter) bool {
	if s.SelfExt == nil {
		http.Error(w, "agent folder writes are not configured on this server", http.StatusServiceUnavailable)
		return false
	}
	return true
}

// writeActor labels a mutation with WHO asked for it. It is a token IDENTIFIER
// (its tenant) or the dev-mode marker — never a token value.
func (s *Server) writeActor(r *http.Request) string {
	id, ok := authz.IdentityFrom(r.Context())
	if !ok {
		return "dev"
	}
	if id.Tenant != "" {
		return "api:" + id.Tenant
	}
	return "api"
}

// decodeAgentWrite reads and checks the request envelope.
func decodeAgentWrite(w http.ResponseWriter, r *http.Request) (agentWriteRequest, bool) {
	var req agentWriteRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxManifestBody)).Decode(&req); err != nil {
		http.Error(w, "body must be JSON with a manifest (the full agent.yaml text)", http.StatusBadRequest)
		return req, false
	}
	if req.Manifest == "" {
		http.Error(w, "manifest is required (the full agent.yaml text)", http.StatusBadRequest)
		return req, false
	}
	return req, true
}

func (s *Server) createAgent(w http.ResponseWriter, r *http.Request) {
	if !s.selfExtReady(w) {
		return
	}
	req, ok := decodeAgentWrite(w, r)
	if !ok {
		return
	}
	if req.Name == "" {
		http.Error(w, "name is required (the agent folder name)", http.StatusBadRequest)
		return
	}
	// The name is in the BODY here, so the per-agent ACL cannot come from the
	// path the way the middleware does it — it is enforced explicitly.
	if id, authed := authz.IdentityFrom(r.Context()); authed && !id.Token.AllowsAgent(req.Name) {
		http.Error(w, "agent not permitted for this token", http.StatusForbidden)
		return
	}
	sess := s.SelfExt.OperatorSession(s.writeActor(r), "api-"+r.Method)
	mut, err := sess.CreateAgent(req.Name, req.Manifest)
	s.respondAgentWrite(w, r, req.Name, mut, err, http.StatusCreated)
}

func (s *Server) editAgent(w http.ResponseWriter, r *http.Request) {
	if !s.selfExtReady(w) {
		return
	}
	req, ok := decodeAgentWrite(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	sess := s.SelfExt.OperatorSession(s.writeActor(r), "api-"+r.Method)
	mut, err := sess.EditAgent(name, req.Manifest)
	s.respondAgentWrite(w, r, name, mut, err, http.StatusOK)
}

// respondAgentWrite maps a selfext outcome onto HTTP. The mapping is a switch on
// the refusal's Reason — never a string match on its message.
// rawManifest serves an agent's agent.yaml verbatim.
//
// This exists because PUT replaces the WHOLE file: an editor that rebuilds a
// manifest from the parsed summary silently deletes every key the summary does
// not carry — tools:, manage:, api:, schedule details, and every comment. A
// round-trip has to start from the real bytes, so the bytes have to be readable.
func (s *Server) rawManifest(w http.ResponseWriter, r *http.Request) {
	if s.Registry == nil {
		http.Error(w, "agents are not available", http.StatusServiceUnavailable)
		return
	}
	e, ok := s.Registry.Get(r.PathValue("name"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(e.Dir, "agent.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		// The folder was discovered, so this is a real read failure, not a 404.
		http.Error(w, "cannot read the agent manifest", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":     e.Manifest.Name,
		"path":     filepath.Base(e.Dir) + "/agent.yaml",
		"manifest": string(raw),
		"editable": e.Manifest.Editable(),
		"managed":  string(e.Manifest.Managed),
	})
}

func (s *Server) respondAgentWrite(w http.ResponseWriter, r *http.Request, name string, mut selfext.Mutation, err error, okStatus int) {
	switch reason := selfext.ReasonOf(err); {
	case err == nil, mut.Path != "":
		// mut.Path != "" with an error means the write applied but the git commit
		// did not; the mutation is real, so it is reported as one and the commit
		// problem is surfaced rather than hidden.
	case reason == selfext.ReasonNoChange:
		// An identical write is not a failure: it is a no-op the client can see.
		writeJSON(w, http.StatusOK, map[string]any{
			"name": name, "unchanged": true, "diff": "",
			"discovered": s.reload(r) && s.serves(name),
		})
		return
	case reason == selfext.ReasonNotFound:
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	case reason == selfext.ReasonExists, reason == selfext.ReasonCodeManaged:
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case reason == selfext.ReasonInvalid:
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	default:
		s.logf("agent write %s: %v", name, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	body := map[string]any{
		"name":       name,
		"path":       mut.Path,
		"diff":       mut.Diff,
		"applied_at": mut.AppliedAt.UTC().Format(time.RFC3339Nano),
	}
	if mut.Commit != "" {
		body["commit"] = mut.Commit
	}
	if err != nil {
		// Applied, not committed. Say so plainly instead of implying a commit.
		body["commit_error"] = err.Error()
	}
	// Rescan so the platform serves the folder it just wrote: the alternative is a
	// dashboard that creates an agent and then 404s on it until the next poll.
	body["discovered"] = s.reload(r) && s.serves(name)
	if e, ok := s.registryEntry(name); ok {
		body["agent"] = summarize(e)
	}
	writeJSON(w, okStatus, body)
}

// reload rescans the agents tree. A scan failure is reported, never fatal: the
// file is already written, and hiding a stale registry would be worse.
func (s *Server) reload(r *http.Request) bool {
	if s.Registry == nil {
		return false
	}
	if _, _, _, err := s.Registry.Scan(r.Context()); err != nil {
		s.logf("rescan after agent write: %v", err)
		return false
	}
	return true
}

func (s *Server) serves(name string) bool {
	_, ok := s.registryEntry(name)
	return ok
}

func (s *Server) registryEntry(name string) (*discovery.Entry, bool) {
	if s.Registry == nil {
		return nil, false
	}
	return s.Registry.Get(name)
}
