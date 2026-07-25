package workflow

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// CompileYAML parses and validates a workflow.yaml into a Graph. Decoding is
// strict — an unknown key is a typo, and a typo must fail loudly rather than be
// silently ignored (same discipline as agent.yaml).
func CompileYAML(src []byte) (*Graph, error) {
	dec := yaml.NewDecoder(bytes.NewReader(src))
	dec.KnownFields(true)
	var g Graph
	if err := dec.Decode(&g); err != nil {
		return nil, fmt.Errorf("parse workflow yaml: %w", err)
	}
	if err := Validate(&g); err != nil {
		return nil, err
	}
	return &g, nil
}

// LoadFile compiles a workflow from disk, choosing the tier by extension:
// .yaml/.yml declarative, .js the goja builder tier. The name defaults to the
// file's base name when the file does not set one.
func LoadFile(path string) (*Graph, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	switch ext := strings.ToLower(filepath.Ext(path)); ext {
	case ".yaml", ".yml":
		// Fill in the implicit name before validation so `name:` stays optional.
		if !hasNameKey(src) {
			src = append([]byte("name: "+base+"\n"), src...)
		}
		g, err := CompileYAML(src)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return g, nil
	case ".js":
		g, err := CompileJS(src, base)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return g, nil
	default:
		return nil, fmt.Errorf("%s: unsupported workflow file type %q (want .yaml, .yml or .js)", path, ext)
	}
}

// hasNameKey reports whether the document declares a top-level name.
func hasNameKey(src []byte) bool {
	for _, line := range strings.Split(string(src), "\n") {
		if strings.HasPrefix(line, "name:") {
			return true
		}
	}
	return false
}
