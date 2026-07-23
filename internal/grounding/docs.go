package grounding

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/muthuishere/citenexus/golang/bm25"
	"github.com/muthuishere/citenexus/golang/chunker"

	"github.com/muthuishere/agentic-nexus/internal/runtime"
)

// docsExts are the file types indexed from an agent's docs/ corpus.
var docsExts = map[string]bool{".md": true, ".txt": true, ".markdown": true}

const (
	chunkMaxTokens = 220
	chunkOverlap   = 40
	docsTopK       = 3
)

// chunk is one indexed passage with its source path.
type chunk struct {
	source string
	text   string
}

// DocsIndex is a zero-model retrieval index over a folder: files chunked by
// the citenexus chunker, ranked by its BM25 — deterministic, no embedder, no
// network (the citenexus zero-model tier, per ADR 0001 decision 5).
type DocsIndex struct {
	chunks []chunk
}

// BuildDocsIndex indexes every supported file under dir (recursively). A
// missing or empty dir yields an empty index — degrade, never crash.
func BuildDocsIndex(dir string) (*DocsIndex, error) {
	idx := &DocsIndex{}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return idx, nil
	}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !docsExts[strings.ToLower(filepath.Ext(path))] {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			rel = path
		}
		for _, c := range chunker.ChunkText(string(raw), chunkMaxTokens, chunkOverlap) {
			if s := strings.TrimSpace(c); s != "" {
				idx.chunks = append(idx.chunks, chunk{source: rel, text: s})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return idx, nil
}

// Len reports how many passages are indexed.
func (idx *DocsIndex) Len() int { return len(idx.chunks) }

// Query returns the topK passages for query in ranked order.
func (idx *DocsIndex) Query(query string, topK int) []Passage {
	if len(idx.chunks) == 0 {
		return nil
	}
	rows := make([]bm25.Row, len(idx.chunks))
	for i, c := range idx.chunks {
		rows[i] = bm25.Row{EuID: fmt.Sprintf("%d", i), Text: c.text}
	}
	ranked := bm25.Rank(rows, query)
	if topK > 0 && len(ranked) > topK {
		ranked = ranked[:topK]
	}
	out := make([]Passage, 0, len(ranked))
	for _, r := range ranked {
		var i int
		fmt.Sscanf(r.EuID, "%d", &i)
		out = append(out, Passage{Source: idx.chunks[i].source, Text: idx.chunks[i].text})
	}
	return out
}

// DocsTool builds the grounding_docs tool over an index; passages returned to
// the model are also captured into ev (the run's evidence buffer, design D3).
func DocsTool(idx *DocsIndex, ev *Evidence) runtime.Tool {
	return runtime.Tool{
		Name:        "grounding_docs",
		Description: "Retrieve verbatim passages (with source paths) from this agent's docs corpus. Always cite the returned source.",
		InputSchema: runtime.ObjectSchema(map[string]any{
			"query": map[string]any{"type": "string", "description": "what to look up"},
		}, []string{"query"}),
		Execute: func(args map[string]any, _ *runtime.ToolContext) (runtime.ToolResult, error) {
			query, _ := args["query"].(string)
			if strings.TrimSpace(query) == "" {
				return runtime.ErrorResult("grounding_docs: query is required"), nil
			}
			ps := idx.Query(query, docsTopK)
			if len(ps) == 0 {
				return runtime.TextResult("no evidence found in the docs corpus for this query"), nil
			}
			if ev != nil {
				ev.Add(ps...)
			}
			var b strings.Builder
			for i, p := range ps {
				fmt.Fprintf(&b, "[%d] (%s) %s\n", i+1, p.Source, p.Text)
			}
			return runtime.TextResult(b.String()), nil
		},
	}
}
