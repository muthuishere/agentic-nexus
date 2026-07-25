package selfext

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// maxContentBytes caps a single agent-authored file. Self-extension writes
// manifests, skills, and wiki prose — not payloads.
const maxContentBytes = 256 << 10

// allowedExts is the whitelist for agent-authored files. Executable shapes
// (.sh, .go, .py, ...) are deliberately absent: an agent may write text the
// platform validates, never code the host would run.
var allowedExts = map[string]bool{
	".md": true, ".markdown": true, ".txt": true,
	".yaml": true, ".yml": true, ".json": true,
}

// safeSegment validates one path element used as a folder/agent name.
func safeSegment(kind, name string) error {
	if name == "" {
		return fmt.Errorf("%s name is required", kind)
	}
	if err := checkComponent(name); err != nil {
		return fmt.Errorf("%s name %q: %w", kind, name, err)
	}
	return nil
}

// checkComponent rejects every path element the platform will not write:
// traversal, hidden/dotted names (.git, .env, .ctxoptimize), secret stores
// (vault), separators, and anything outside a conservative charset.
func checkComponent(seg string) error {
	switch seg {
	case "", ".":
		return fmt.Errorf("empty path component")
	case "..":
		return fmt.Errorf("path component %q escapes the tree", seg)
	}
	if strings.HasPrefix(seg, ".") {
		return fmt.Errorf("hidden path component %q is not writable", seg)
	}
	if strings.Contains(strings.ToLower(seg), ".env") {
		return fmt.Errorf("path component %q looks like an env/secret file", seg)
	}
	if strings.EqualFold(seg, "vault") {
		return fmt.Errorf("path component %q is a secret store", seg)
	}
	for _, r := range seg {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.' || r == '-' || r == '_':
		default:
			return fmt.Errorf("path component %q contains an unsupported character %q", seg, r)
		}
	}
	return nil
}

// validateRelPath rejects an agent-supplied path on its own terms — before any
// tree is involved — so each tool can validate its own path argument.
func validateRelPath(rel string) error {
	if strings.TrimSpace(rel) == "" {
		return fmt.Errorf("path is required")
	}
	if strings.ContainsAny(rel, "\x00") {
		return fmt.Errorf("path component contains a NUL byte")
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "~") {
		return fmt.Errorf("absolute path %q is not allowed; use a path relative to the project tree", rel)
	}
	if strings.Contains(rel, "..") {
		return fmt.Errorf("path %q contains %q", rel, "..")
	}
	for _, seg := range strings.Split(rel, "/") {
		if err := checkComponent(seg); err != nil {
			return err
		}
	}
	return nil
}

// resolveInTree turns an agent-supplied relative path into an absolute path
// confined to root. Traversal, absolute paths, hidden components, and symlinks
// that leave the tree are all rejected — this is the only door agent-authored
// writes go through.
func resolveInTree(root, rel string) (string, error) {
	if err := validateRelPath(rel); err != nil {
		return "", err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	abs := filepath.Join(rootAbs, filepath.Clean(rel))
	if abs != rootAbs && !strings.HasPrefix(abs, rootAbs+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q resolves outside the project tree", rel)
	}
	if err := checkNoSymlink(rootAbs, abs); err != nil {
		return "", err
	}
	return abs, nil
}

// checkNoSymlink verifies that neither the target nor any component between
// root and the target is a symlink, and that the deepest existing ancestor
// still resolves inside root.
func checkNoSymlink(rootAbs, abs string) error {
	realRoot, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return fmt.Errorf("resolve project tree %s: %w", rootAbs, err)
	}
	for p := abs; len(p) > len(rootAbs); p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue // not created yet — nothing to resolve
			}
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("path component %s is a symlink; symlinks are not writable", filepath.Base(p))
		}
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			return err
		}
		if real != realRoot && !strings.HasPrefix(real, realRoot+string(filepath.Separator)) {
			return fmt.Errorf("path component %s resolves outside the project tree (symlink escape)", filepath.Base(p))
		}
	}
	return nil
}

// checkTextContent enforces the extension whitelist, the size cap, and that
// the payload is real UTF-8 text.
func checkTextContent(rel string, content []byte) error {
	ext := strings.ToLower(filepath.Ext(rel))
	if !allowedExts[ext] {
		return fmt.Errorf("file %q has an unsupported extension %q (allowed: .md, .markdown, .txt, .yaml, .yml, .json)", rel, ext)
	}
	if len(content) > maxContentBytes {
		return fmt.Errorf("content is too large: %d bytes (max %d)", len(content), maxContentBytes)
	}
	if !utf8.Valid(content) {
		return fmt.Errorf("content is not valid UTF-8 text")
	}
	return nil
}
