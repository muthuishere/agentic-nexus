package selfext

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// commitFile stages exactly one path and commits exactly that path, so an
// agent-authored commit can never sweep up unrelated work in the tree. It
// returns the commit sha, or "" when the project is not a git repository (or
// git is not installed) — the mutation still applied, the record just has no
// commit.
func (mgr *Manager) commitFile(abs, msg string) (string, error) {
	bin, err := exec.LookPath("git")
	if err != nil {
		return "", nil // no git binary: apply-only, cleanly
	}
	repo, ok := gitRepoRoot(bin, mgr.root)
	if !ok {
		return "", nil // not a repo: apply-only, cleanly
	}
	if _, err := gitRun(bin, repo, nil, "add", "--", abs); err != nil {
		return "", fmt.Errorf("git add: %w", err)
	}
	var cfg []string
	if mgr.commit.Name != "" {
		cfg = append(cfg, "-c", "user.name="+mgr.commit.Name)
	}
	if mgr.commit.Email != "" {
		cfg = append(cfg, "-c", "user.email="+mgr.commit.Email)
	}
	if _, err := gitRun(bin, repo, cfg, "commit", "-m", msg, "--", abs); err != nil {
		return "", fmt.Errorf("git commit: %w", err)
	}
	out, err := gitRun(bin, repo, nil, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("git rev-parse: %w", err)
	}
	return strings.TrimSpace(out), nil
}

// gitRepoRoot resolves the repository containing dir, if any.
func gitRepoRoot(bin, dir string) (string, bool) {
	out, err := gitRun(bin, dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", false
	}
	root := strings.TrimSpace(out)
	if root == "" {
		return "", false
	}
	return filepath.Clean(root), true
}

// gitRun invokes git in dir; cfg holds any -c overrides (placed before the
// subcommand). Only stderr is surfaced on failure, and only messages git itself
// produced.
func gitRun(bin, dir string, cfg []string, args ...string) (string, error) {
	full := append([]string{"-C", dir}, append(cfg, args...)...)
	cmd := exec.Command(bin, full...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		return "", fmt.Errorf("%v: %s", err, detail)
	}
	return stdout.String(), nil
}
