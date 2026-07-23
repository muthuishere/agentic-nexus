# agentic-nexus — working agreement

Go-first agent platform grounded by a knowledge graph. Runtime = toolnexus (Go port);
graph spine = ctx-optimize. Read `README.md` + `docs/VISION.md` before designing anything.

## The workflow (non-negotiable order)

Every non-trivial change goes through three gates, in order. Do NOT jump to code.

### 1. ADR — discuss first
- Architectural / directional decisions start as an ADR in `docs/adr/NNNN-<slug>.md`
  (4-digit sequence, kebab-case slug).
- Format: Status (Proposed / Accepted / Superseded) · Context · Decision · Consequences ·
  Alternatives considered.
- Present the ADR as a **discussion**: state the options, recommend one, and wait for my
  sign-off before marking it Accepted. Update the ADR as the discussion evolves — the ADR
  is the record of the conversation, not a formality written after the fact.
- Small changes that don't alter architecture (bug fixes, docs, mechanical refactors) can
  skip the ADR — say so explicitly and move to step 2 or straight to step 3 for trivial fixes.

### 2. OpenSpec proposal — spec before code
- Once the ADR is Accepted (or explicitly skipped), write an OpenSpec change proposal.
  The `openspec` CLI (v1.6+) is initialized here — config in `openspec/config.yaml`, and
  `/opsx:propose`, `/opsx:apply`, `/opsx:archive`, `/opsx:sync` slash commands are
  installed in `.claude/`.
- Proposal lives under `openspec/changes/<change-id>/` (proposal.md, tasks.md, spec deltas;
  design.md when the ADR needs elaborating into mechanism).
- Reference the ADR by number in the proposal. Run `openspec validate <change-id>` before
  showing it to me.
- Wait for my "okay / approved / continue" on the proposal before implementing.

### 3. Apply with TDD
- Implement the approved proposal task-by-task from `tasks.md`, test-first:
  write the failing test → make it pass → refactor. Table-driven Go tests, `go test ./...`
  green before claiming done.
- Keep commits aligned to tasks; tick off `tasks.md` as you go.
- When the change is fully applied and verified, archive it:
  `openspec archive <change-id>` (updates `openspec/specs/`).

**State which gate you're in at the start of every piece of work.** If I ask for code and
no ADR/proposal exists, propose the ADR first instead of silently coding.

## Project conventions
- Go 1.x, standard layout: entrypoints in `cmd/`, packages under `internal/` / `pkg/` as
  they appear. `gofmt` everything; no new deps without noting why in the proposal.
- Verify with `go build ./...` and `go test ./...`.
- Docs of record: `docs/VISION.md` (direction), `docs/adr/` (decisions),
  `openspec/specs/` (current behavior specs), `openspec/changes/` (in-flight work).
