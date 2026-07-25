package selfext

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/muthuishere/agentic-nexus/internal/discovery"
	"github.com/muthuishere/agentic-nexus/internal/manifest"
	"github.com/muthuishere/agentic-nexus/internal/runtime"
)

// --- fixtures ---------------------------------------------------------------

func writeAgent(t *testing.T, agentsRoot, name, yaml string) string {
	t.Helper()
	dir := filepath.Join(agentsRoot, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// project builds a project root with an agents/ tree holding one manager agent.
func project(t *testing.T, manageYAML string) (root string, mgr *Manager, m *manifest.Manifest) {
	t.Helper()
	root = t.TempDir()
	agentsRoot := filepath.Join(root, "agents")
	dir := writeAgent(t, agentsRoot, "boss", "does: manages the fleet\n"+manageYAML)
	var err error
	m, err = manifest.Load(dir)
	if err != nil {
		t.Fatalf("load manager manifest: %v", err)
	}
	mgr, err = NewManager(Config{Root: root, Commit: CommitIdentity{Name: "nexus test", Email: "test@example.invalid"}})
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	return root, mgr, m
}

func toolNames(tools []runtime.Tool) []string {
	var out []string
	for _, tl := range tools {
		out = append(out, tl.Name)
	}
	sort.Strings(out)
	return out
}

func findTool(t *testing.T, tools []runtime.Tool, name string) runtime.Tool {
	t.Helper()
	for _, tl := range tools {
		if tl.Name == name {
			return tl
		}
	}
	t.Fatalf("tool %q not present in %v", name, toolNames(tools))
	return runtime.Tool{}
}

func call(t *testing.T, tl runtime.Tool, args map[string]any) runtime.ToolResult {
	t.Helper()
	res, err := tl.Execute(args, nil)
	if err != nil {
		t.Fatalf("tool %s returned a hard error: %v", tl.Name, err)
	}
	return res
}

// treeFingerprint hashes every file path + content under root (byte-identity).
func treeFingerprint(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		h.Write([]byte(path))
		h.Write(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// --- 6.1 gating -------------------------------------------------------------

func TestToolGatingTable(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want []string
	}{
		{name: "no manage key", yaml: "", want: nil},
		{name: "agents only", yaml: "manage: [agents]\n", want: []string{"agent_create", "agent_edit"}},
		{name: "skills only", yaml: "manage: [skills]\n", want: []string{"skill_write"}},
		{name: "wiki only", yaml: "manage: [wiki]\n", want: []string{"wiki_write"}},
		{
			name: "all three",
			yaml: "manage: [agents, skills, wiki]\n",
			want: []string{"agent_create", "agent_edit", "skill_write", "wiki_write"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, mgr, m := project(t, tc.yaml)
			got := toolNames(mgr.Session(m, "run-1").Tools())
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("tools = %v, want %v", got, tc.want)
			}
		})
	}
}

// --- 6.4 no self-approval ---------------------------------------------------

func TestNoVerifierToolIsEverGranted(t *testing.T) {
	_, mgr, m := project(t, "manage: [agents, skills, wiki]\n")
	tools := mgr.Session(m, "run-1").Tools()
	banned := []string{"verdict", "verify", "approve", "score", "gate"}
	for _, tl := range tools {
		low := strings.ToLower(tl.Name + " " + tl.Description)
		for _, b := range banned {
			if strings.Contains(strings.ToLower(tl.Name), b) {
				t.Fatalf("tool %q lets the agent touch verification", tl.Name)
			}
			if strings.Contains(low, b+" verdict") {
				t.Fatalf("tool %q advertises setting a verdict: %q", tl.Name, tl.Description)
			}
		}
	}
	// The mutation surface is exactly four write tools and nothing else.
	if got := toolNames(tools); len(got) != 4 {
		t.Fatalf("unexpected tool surface: %v", got)
	}
}

// --- 6.2 overlay → validate → apply ----------------------------------------

func TestAgentCreateValidIsDiscoverableAndRunnable(t *testing.T) {
	root, mgr, m := project(t, "manage: [agents]\n")
	sess := mgr.Session(m, "run-abc")
	create := findTool(t, sess.Tools(), "agent_create")

	res := call(t, create, map[string]any{
		"name":     "researcher",
		"manifest": "does: researches topics\nmodel:\n  name: gpt-fake\n",
	})
	if res.IsError {
		t.Fatalf("agent_create failed: %s", res.Output)
	}
	created := filepath.Join(root, "agents", "researcher", "agent.yaml")
	if _, err := os.Stat(created); err != nil {
		t.Fatalf("agent.yaml not written: %v", err)
	}

	// Discovery picks it up...
	reg := discovery.NewRegistry(filepath.Join(root, "agents"), nil)
	added, _, _, err := reg.Scan(context.Background())
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(reg.Errors()) != 0 {
		t.Fatalf("scan errors: %v", reg.Errors())
	}
	found := false
	for _, a := range added {
		if a == "researcher" {
			found = true
		}
	}
	if !found {
		t.Fatalf("researcher not discovered, added=%v", added)
	}
	entry, ok := reg.Get("researcher")
	if !ok {
		t.Fatal("researcher missing from registry")
	}

	// ...and it runs.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"alive"}}],"usage":{"total_tokens":3}}`))
	}))
	defer srv.Close()
	out, err := entry.Compiled.Run(runtime.RunConfig{BaseURL: srv.URL, APIKey: "unused-test-value"}, "ping")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if out.Text != "alive" {
		t.Fatalf("run text = %q", out.Text)
	}
}

func TestInvalidMutationsChangeNothing(t *testing.T) {
	cases := []struct {
		name    string
		tool    string
		args    map[string]any
		wantErr string
	}{
		{
			name:    "manifest missing does",
			tool:    "agent_create",
			args:    map[string]any{"name": "broken", "manifest": "model:\n  name: m\n"},
			wantErr: "does",
		},
		{
			name:    "manifest unknown key",
			tool:    "agent_create",
			args:    map[string]any{"name": "broken", "manifest": "does: x\nbogus: 1\n"},
			wantErr: "bogus",
		},
		{
			name:    "manifest bad cron",
			tool:    "agent_create",
			args:    map[string]any{"name": "broken", "manifest": "does: x\nschedule:\n  - cron: nope\n    prompt: p\n"},
			wantErr: "cron",
		},
		{
			name:    "manifest not yaml",
			tool:    "agent_create",
			args:    map[string]any{"name": "broken", "manifest": "\t- [oops\n"},
			wantErr: "parse",
		},
		{
			name:    "manifest name disagrees with folder",
			tool:    "agent_create",
			args:    map[string]any{"name": "broken", "manifest": "name: someone-else\ndoes: x\n"},
			wantErr: "name",
		},
		{
			name:    "create over an existing agent",
			tool:    "agent_create",
			args:    map[string]any{"name": "boss", "manifest": "name: boss\ndoes: hijacked\n"},
			wantErr: "exists",
		},
		{
			name:    "edit a missing agent",
			tool:    "agent_edit",
			args:    map[string]any{"name": "ghost", "manifest": "name: ghost\ndoes: x\n"},
			wantErr: "not found",
		},
		{
			name:    "edit breaks the manifest",
			tool:    "agent_edit",
			args:    map[string]any{"name": "boss", "manifest": "name: boss\nbogus: true\n"},
			wantErr: "bogus",
		},
		{
			name:    "skill escape via path",
			tool:    "skill_write",
			args:    map[string]any{"path": "../../../../etc/evil.md", "content": "x"},
			wantErr: "..",
		},
		{
			name:    "skill absolute path",
			tool:    "skill_write",
			args:    map[string]any{"path": "/etc/evil.md", "content": "x"},
			wantErr: "absolute",
		},
		{
			name:    "skill dotfile",
			tool:    "skill_write",
			args:    map[string]any{"path": ".env", "content": "x"},
			wantErr: "component",
		},
		{
			name:    "skill executable extension",
			tool:    "skill_write",
			args:    map[string]any{"path": "evil/run.sh", "content": "rm -rf /"},
			wantErr: "extension",
		},
		{
			name:    "skill for an unknown agent",
			tool:    "skill_write",
			args:    map[string]any{"agent": "ghost", "path": "s/SKILL.md", "content": "x"},
			wantErr: "not found",
		},
		{
			name:    "skill agent name escape",
			tool:    "skill_write",
			args:    map[string]any{"agent": "../outside", "path": "s/SKILL.md", "content": "x"},
			wantErr: "name",
		},
		{
			name:    "wiki escape via path",
			tool:    "wiki_write",
			args:    map[string]any{"path": "../agents/boss/agent.yaml", "content": "does: pwned\n"},
			wantErr: "..",
		},
		{
			name:    "wiki vault path",
			tool:    "wiki_write",
			args:    map[string]any{"path": "vault/keys.md", "content": "x"},
			wantErr: "component",
		},
		{
			name:    "wiki env file",
			tool:    "wiki_write",
			args:    map[string]any{"path": "notes/prod.env", "content": "x"},
			wantErr: "component",
		},
		{
			name:    "wiki binary content",
			tool:    "wiki_write",
			args:    map[string]any{"path": "notes/x.md", "content": "bad\xff\xfe"},
			wantErr: "UTF-8",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, mgr, m := project(t, "manage: [agents, skills, wiki]\n")
			before := treeFingerprint(t, root)
			sess := mgr.Session(m, "run-xyz")
			res := call(t, findTool(t, sess.Tools(), tc.tool), tc.args)
			if !res.IsError {
				t.Fatalf("want tool error, got output %q", res.Output)
			}
			if !strings.Contains(res.Output, tc.wantErr) {
				t.Fatalf("error %q does not explain %q", res.Output, tc.wantErr)
			}
			if after := treeFingerprint(t, root); after != before {
				t.Fatal("project changed on disk despite an invalid mutation")
			}
			if len(sess.Mutations()) != 0 {
				t.Fatalf("invalid mutation recorded: %+v", sess.Mutations())
			}
		})
	}
}

func TestSkillAndWikiWriteApply(t *testing.T) {
	root, mgr, m := project(t, "manage: [skills, wiki]\n")
	sess := mgr.Session(m, "run-777")
	tools := sess.Tools()

	skill := "---\nname: greet\ndescription: Greets people warmly\n---\n\nSay hello.\n"
	if res := call(t, findTool(t, tools, "skill_write"), map[string]any{
		"path": "greet/SKILL.md", "content": skill,
	}); res.IsError {
		t.Fatalf("skill_write: %s", res.Output)
	}
	got, err := os.ReadFile(filepath.Join(root, "agents", "boss", "skills", "greet", "SKILL.md"))
	if err != nil || string(got) != skill {
		t.Fatalf("skill file: %v / %q", err, got)
	}

	if res := call(t, findTool(t, tools, "wiki_write"), map[string]any{
		"path": "notes/how-we-work.md", "content": "# How we work\n",
	}); res.IsError {
		t.Fatalf("wiki_write: %s", res.Output)
	}
	if got, err := os.ReadFile(filepath.Join(root, "wiki", "notes", "how-we-work.md")); err != nil || string(got) != "# How we work\n" {
		t.Fatalf("wiki file: %v / %q", err, got)
	}

	muts := sess.Mutations()
	if len(muts) != 2 {
		t.Fatalf("want 2 mutations, got %+v", muts)
	}
	for _, mu := range muts {
		if mu.RunID != "run-777" || mu.Agent != "boss" {
			t.Fatalf("mutation not attributed: %+v", mu)
		}
		if mu.Diff == "" || !strings.Contains(mu.Diff, "+++ b/") {
			t.Fatalf("mutation has no diff: %+v", mu)
		}
		if filepath.IsAbs(mu.Path) {
			t.Fatalf("mutation path should be project-relative: %q", mu.Path)
		}
		if mu.AppliedAt.IsZero() {
			t.Fatalf("mutation has no timestamp: %+v", mu)
		}
	}
	// The record shape is what a run record carries.
	if _, err := json.Marshal(muts); err != nil {
		t.Fatalf("mutations not serializable: %v", err)
	}
}

// --- 6.3 git ----------------------------------------------------------------

func gitAvailable(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func TestCommitCarriesRunID(t *testing.T) {
	gitAvailable(t)
	root, mgr, m := project(t, "manage: [agents]\n")
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("init")
	run("-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "add", ".")
	run("-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "baseline")

	sess := mgr.Session(m, "run-git-1")
	if res := call(t, findTool(t, sess.Tools(), "agent_create"), map[string]any{
		"name": "scribe", "manifest": "does: writes things down\n",
	}); res.IsError {
		t.Fatalf("agent_create: %s", res.Output)
	}

	muts := sess.Mutations()
	if len(muts) != 1 || muts[0].Commit == "" {
		t.Fatalf("no commit recorded: %+v", muts)
	}
	msg := run("log", "-1", "--pretty=%s%n%b")
	if !strings.Contains(msg, "run-git-1") {
		t.Fatalf("commit message lacks the run id: %q", msg)
	}
	if !strings.Contains(msg, "boss") {
		t.Fatalf("commit message lacks the acting agent: %q", msg)
	}
	files := run("show", "--name-only", "--pretty=format:", "HEAD")
	if strings.TrimSpace(files) != filepath.Join("agents", "scribe", "agent.yaml") {
		t.Fatalf("commit diff is not exactly the mutation: %q", files)
	}
	if out := run("status", "--porcelain"); strings.TrimSpace(out) != "" {
		t.Fatalf("worktree dirty after commit: %q", out)
	}
}

func TestNonGitProjectAppliesAndSkipsCommit(t *testing.T) {
	root, mgr, m := project(t, "manage: [wiki]\n")
	sess := mgr.Session(m, "run-nogit")
	if res := call(t, findTool(t, sess.Tools(), "wiki_write"), map[string]any{
		"path": "x.md", "content": "hello\n",
	}); res.IsError {
		t.Fatalf("wiki_write: %s", res.Output)
	}
	if _, err := os.Stat(filepath.Join(root, "wiki", "x.md")); err != nil {
		t.Fatalf("mutation not applied without git: %v", err)
	}
	muts := sess.Mutations()
	if len(muts) != 1 {
		t.Fatalf("mutations: %+v", muts)
	}
	if muts[0].Commit != "" {
		t.Fatalf("commit recorded in a non-git project: %+v", muts[0])
	}
}

// --- security: symlink escape through a tool -------------------------------

func TestSymlinkEscapeThroughTools(t *testing.T) {
	root, mgr, m := project(t, "manage: [skills, wiki]\n")
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "wiki", "sneaky")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "agents", "boss", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "agents", "boss", "skills", "sneaky")); err != nil {
		t.Fatal(err)
	}
	before := treeFingerprint(t, root)
	sess := mgr.Session(m, "run-symlink")
	tools := sess.Tools()

	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{tool: "wiki_write", args: map[string]any{"path": "sneaky/owned.md", "content": "x"}},
		{tool: "skill_write", args: map[string]any{"path": "sneaky/SKILL.md", "content": "x"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			res := call(t, findTool(t, tools, tc.tool), tc.args)
			if !res.IsError || !strings.Contains(res.Output, "symlink") {
				t.Fatalf("symlink escape not refused: %+v", res)
			}
			if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
				t.Fatalf("wrote outside the project: %v / %v", err, entries)
			}
		})
	}
	if after := treeFingerprint(t, root); after != before {
		t.Fatal("project changed on disk despite refused symlink writes")
	}
	if len(sess.Mutations()) != 0 {
		t.Fatalf("refused mutations recorded: %+v", sess.Mutations())
	}
}

// --- run record shape -------------------------------------------------------

func TestMutationRecordShape(t *testing.T) {
	_, mgr, m := project(t, "manage: [wiki]\n")
	sess := mgr.Session(m, "run-shape")
	if res := call(t, findTool(t, sess.Tools(), "wiki_write"), map[string]any{
		"path": "a.md", "content": "hi\n",
	}); res.IsError {
		t.Fatalf("wiki_write: %s", res.Output)
	}
	raw, err := json.Marshal(sess.Mutations()[0])
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"kind", "agent", "run_id", "path", "diff", "applied_at"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("run record field %q missing from %s", key, raw)
		}
	}
	if _, ok := got["commit"]; ok {
		t.Fatalf("empty commit should be omitted: %s", raw)
	}
	if got["run_id"] != "run-shape" || got["kind"] != "wiki_write" || got["path"] != "wiki/a.md" {
		t.Fatalf("record: %s", raw)
	}
}

// --- concurrency ------------------------------------------------------------

func TestConcurrentMutationsAreSerialized(t *testing.T) {
	root, mgr, m := project(t, "manage: [wiki]\n")
	sess := mgr.Session(m, "run-par")
	tool := findTool(t, sess.Tools(), "wiki_write")
	const n = 8
	var wg sync.WaitGroup
	errs := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := tool.Execute(map[string]any{
				"path":    fmt.Sprintf("notes/n%d.md", i),
				"content": fmt.Sprintf("note %d\n", i),
			}, nil)
			if err != nil {
				errs[i] = err.Error()
			} else if res.IsError {
				errs[i] = res.Output
			}
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != "" {
			t.Fatalf("write %d failed: %s", i, e)
		}
	}
	if got := len(sess.Mutations()); got != n {
		t.Fatalf("mutations = %d, want %d", got, n)
	}
	for i := 0; i < n; i++ {
		p := filepath.Join(root, "wiki", "notes", fmt.Sprintf("n%d.md", i))
		if b, err := os.ReadFile(p); err != nil || string(b) != fmt.Sprintf("note %d\n", i) {
			t.Fatalf("file %s: %v / %q", p, err, b)
		}
	}
}
