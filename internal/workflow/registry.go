package workflow

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DefaultDir is where a project keeps its workflows: one file per workflow,
// yaml or js (ADR 0001 decision 6 — a workflow is a FILE).
const DefaultDir = "workflows"

// Registry is the set of workflows loaded from a directory, plus the files that
// failed to compile. A broken workflow is isolated exactly like a broken agent
// folder: it is reported, and it never stops the others from loading.
type Registry struct {
	graphs map[string]*Graph
	files  map[string]string
	errs   []LoadError
}

// LoadError is a workflow file that failed to compile.
type LoadError struct {
	File string
	Err  error
}

func (e LoadError) Error() string { return e.File + ": " + e.Err.Error() }

// LoadDir compiles every workflow file in dir. A missing directory is not an
// error — a project simply has no workflows yet.
func LoadDir(dir string) (*Registry, error) {
	r := &Registry{graphs: map[string]*Graph{}, files: map[string]string{}}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		switch strings.ToLower(filepath.Ext(e.Name())) {
		case ".yaml", ".yml", ".js":
		default:
			continue
		}
		path := filepath.Join(dir, e.Name())
		g, err := LoadFile(path)
		if err != nil {
			r.errs = append(r.errs, LoadError{File: path, Err: err})
			continue
		}
		if prev, ok := r.files[g.Name]; ok {
			r.errs = append(r.errs, LoadError{
				File: path,
				Err:  fmt.Errorf("workflow name %q already defined by %s", g.Name, prev),
			})
			continue
		}
		r.graphs[g.Name] = g
		r.files[g.Name] = path
	}
	return r, nil
}

// Get returns a compiled workflow by name.
func (r *Registry) Get(name string) (*Graph, bool) {
	g, ok := r.graphs[name]
	return g, ok
}

// File returns the file a workflow was compiled from.
func (r *Registry) File(name string) string { return r.files[name] }

// Names lists the loaded workflows, sorted.
func (r *Registry) Names() []string {
	out := make([]string, 0, len(r.graphs))
	for name := range r.graphs {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Errors lists the files that failed to compile.
func (r *Registry) Errors() []LoadError { return r.errs }

// Add registers an already-compiled graph (used when a single file is run
// directly by the CLI, outside the project's workflows directory).
func (r *Registry) Add(g *Graph, file string) {
	if r.graphs == nil {
		r.graphs = map[string]*Graph{}
		r.files = map[string]string{}
	}
	r.graphs[g.Name] = g
	r.files[g.Name] = file
}
