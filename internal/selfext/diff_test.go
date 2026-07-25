package selfext

import (
	"strings"
	"testing"
)

func TestUnifiedDiffTable(t *testing.T) {
	cases := []struct {
		name       string
		old, new   string
		wantLines  []string
		wantAbsent []string
	}{
		{
			name:      "new file",
			old:       "",
			new:       "does: x\n",
			wantLines: []string{"--- /dev/null", "+++ b/agents/a/agent.yaml", "+does: x"},
		},
		{
			name:       "changed line",
			old:        "does: x\nmodel:\n  name: m\n",
			new:        "does: y\nmodel:\n  name: m\n",
			wantLines:  []string{"-does: x", "+does: y", " model:"},
			wantAbsent: []string{"-model:"},
		},
		{
			name:       "appended line",
			old:        "a\n",
			new:        "a\nb\n",
			wantLines:  []string{" a", "+b"},
			wantAbsent: []string{"-a"},
		},
		{
			name: "identical",
			old:  "a\n",
			new:  "a\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := unifiedDiff("agents/a/agent.yaml", []byte(tc.old), []byte(tc.new))
			if tc.old == tc.new {
				if got != "" {
					t.Fatalf("want empty diff, got %q", got)
				}
				return
			}
			for _, want := range tc.wantLines {
				if !strings.Contains(got, want+"\n") {
					t.Fatalf("diff missing %q:\n%s", want, got)
				}
			}
			for _, absent := range tc.wantAbsent {
				if strings.Contains(got, absent+"\n") {
					t.Fatalf("diff should not contain %q:\n%s", absent, got)
				}
			}
		})
	}
}
