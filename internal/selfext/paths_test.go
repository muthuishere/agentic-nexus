package selfext

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveInTreeTable(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "agents")
	if err := os.MkdirAll(filepath.Join(tree, "ok"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(tree, "escape")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(tree, "ok", "link.md")); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		rel     string
		wantErr string
	}{
		{name: "plain file", rel: "ok/agent.yaml"},
		{name: "nested file", rel: "ok/skills/research/SKILL.md"},
		{name: "empty", rel: "", wantErr: "required"},
		{name: "dot dot escape", rel: "../etc/passwd", wantErr: ".."},
		{name: "dot dot in middle", rel: "ok/../../etc/passwd", wantErr: ".."},
		{name: "trailing dot dot", rel: "ok/..", wantErr: ".."},
		{name: "absolute path", rel: "/etc/passwd", wantErr: "absolute"},
		{name: "absolute in tree", rel: tree + "/ok/agent.yaml", wantErr: "absolute"},
		{name: "home tilde", rel: "~/.ssh/id_rsa", wantErr: "absolute"},
		{name: "hidden component", rel: ".git/config", wantErr: "component"},
		{name: "hidden nested component", rel: "ok/.git/config", wantErr: "component"},
		{name: "env file", rel: "ok/.env", wantErr: "component"},
		{name: "named env file", rel: "ok/prod.env", wantErr: "component"},
		{name: "vault dir", rel: "vault/keys.md", wantErr: "component"},
		{name: "nul byte", rel: "ok/a\x00b.md", wantErr: "component"},
		{name: "backslash", rel: `ok\..\..\etc`, wantErr: ".."},
		{name: "symlinked dir component", rel: "escape/evil.md", wantErr: "symlink"},
		{name: "symlinked file target", rel: "ok/link.md", wantErr: "symlink"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			abs, err := resolveInTree(tree, tc.rel)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("want error containing %q, got path %q", tc.wantErr, abs)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if !strings.HasPrefix(abs, tree+string(filepath.Separator)) {
				t.Fatalf("resolved outside tree: %q", abs)
			}
		})
	}
}

func TestSafeSegmentTable(t *testing.T) {
	cases := []struct {
		name    string
		seg     string
		wantErr bool
	}{
		{name: "simple", seg: "researcher"},
		{name: "dashed", seg: "research-bot_2"},
		{name: "empty", seg: "", wantErr: true},
		{name: "dot dot", seg: "..", wantErr: true},
		{name: "slash", seg: "a/b", wantErr: true},
		{name: "hidden", seg: ".git", wantErr: true},
		{name: "space", seg: "my agent", wantErr: true},
		{name: "vault", seg: "vault", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := safeSegment("agent", tc.seg)
			if tc.wantErr != (err != nil) {
				t.Fatalf("segment %q: err=%v wantErr=%v", tc.seg, err, tc.wantErr)
			}
		})
	}
}

func TestCheckTextContentTable(t *testing.T) {
	cases := []struct {
		name    string
		rel     string
		content string
		wantErr string
	}{
		{name: "markdown", rel: "notes/x.md", content: "# hi"},
		{name: "yaml", rel: "a.yaml", content: "k: v"},
		{name: "shell script", rel: "a.sh", content: "echo hi", wantErr: "extension"},
		{name: "go source", rel: "a.go", content: "package main", wantErr: "extension"},
		{name: "no extension", rel: "Makefile", content: "all:", wantErr: "extension"},
		{name: "binary content", rel: "a.md", content: "bad\xff\xfebytes", wantErr: "text"},
		{name: "too large", rel: "a.md", content: strings.Repeat("a", maxContentBytes+1), wantErr: "too large"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkTextContent(tc.rel, []byte(tc.content))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("check: %v", err)
			}
		})
	}
}
