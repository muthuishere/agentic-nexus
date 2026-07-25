package workflow

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

var refRe = regexp.MustCompile(`\$\{([^}]+)\}`)

// Scope is everything a ref may resolve against: prior step outputs, the run
// input, and the current foreach item (design D3 — refs are DATA; the yaml tier
// evaluates no expressions, so reviewing a declarative workflow is reviewing
// data, not code).
type Scope struct {
	Outputs map[string]map[string]any
	Input   map[string]any
	Item    any
	// HasItem distinguishes "inside a foreach with a nil item" from "outside".
	HasItem bool
	// Getenv is injectable; nil means os.Getenv.
	Getenv func(string) string
	// EnvUsed collects the env var NAMES a resolution touched, so the engine can
	// redact their values out of the durable step snapshot. Secret values must
	// never land in the database or a log.
	EnvUsed []string
}

func (s *Scope) getenv(name string) (string, bool) {
	get := s.Getenv
	if get == nil {
		get = os.Getenv
	}
	v := get(name)
	s.EnvUsed = append(s.EnvUsed, name)
	return v, v != ""
}

// Redacted reports whether any env ref was resolved (its value must not be
// persisted verbatim).
func (s *Scope) Redacted() bool { return len(s.EnvUsed) > 0 }

// lookupRef resolves one ref path.
//
//	steps.<id>.output.<field>   a prior step's output field
//	run.input.<field>           the run's input
//	item[.field]                the current foreach item
//	env.<NAME>                  an environment variable (value never persisted)
func (s *Scope) lookupRef(path string) (any, error) {
	parts := strings.Split(path, ".")
	switch {
	case parts[0] == "item":
		if !s.HasItem {
			return nil, fmt.Errorf("ref %q used outside foreach", path)
		}
		if len(parts) == 1 {
			return s.Item, nil
		}
		m, ok := s.Item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("ref %q: item is not an object", path)
		}
		v, ok := m[parts[1]]
		if !ok {
			return nil, fmt.Errorf("ref %q: item has no field %q", path, parts[1])
		}
		return v, nil
	case parts[0] == "steps":
		if len(parts) != 4 || parts[2] != "output" {
			return nil, fmt.Errorf("ref %q: want steps.<id>.output.<field>", path)
		}
		out, ok := s.Outputs[parts[1]]
		if !ok {
			return nil, fmt.Errorf("ref %q: step %q has no recorded output", path, parts[1])
		}
		v, ok := out[parts[3]]
		if !ok {
			return nil, fmt.Errorf("ref %q: output of %q has no field %q", path, parts[1], parts[3])
		}
		return v, nil
	case parts[0] == "run":
		if len(parts) != 3 || parts[1] != "input" {
			return nil, fmt.Errorf("ref %q: want run.input.<field>", path)
		}
		v, ok := s.Input[parts[2]]
		if !ok {
			return nil, fmt.Errorf("ref %q: run input has no field %q", path, parts[2])
		}
		return v, nil
	case parts[0] == "env":
		if len(parts) != 2 || parts[1] == "" {
			return nil, fmt.Errorf("ref %q: want env.<NAME>", path)
		}
		v, ok := s.getenv(parts[1])
		if !ok {
			return nil, fmt.Errorf("ref %q: environment variable %s is not set", path, parts[1])
		}
		return v, nil
	default:
		return nil, fmt.Errorf("unsupported ref %q (want steps.<id>.output.<field>, run.input.<field>, item[.field] or env.<NAME>)", path)
	}
}

// resolveValue substitutes ${...} refs inside a value. A string that is exactly
// one ref resolves to the raw referenced value (so lists and numbers survive);
// a string with embedded refs interpolates them; maps and lists recurse.
//
// An unresolvable ref is an ERROR — never an empty string, which would let a
// broken workflow run on silently wrong input.
func (s *Scope) resolveValue(v any) (any, error) {
	switch t := v.(type) {
	case string:
		if m := refRe.FindStringSubmatch(t); m != nil && m[0] == t {
			return s.lookupRef(m[1])
		}
		var rerr error
		out := refRe.ReplaceAllStringFunc(t, func(match string) string {
			rv, err := s.lookupRef(match[2 : len(match)-1])
			if err != nil {
				rerr = err
				return match
			}
			return fmt.Sprint(rv)
		})
		if rerr != nil {
			return nil, rerr
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, mv := range t {
			rv, err := s.resolveValue(mv)
			if err != nil {
				return nil, err
			}
			out[k] = rv
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, lv := range t {
			rv, err := s.resolveValue(lv)
			if err != nil {
				return nil, err
			}
			out[i] = rv
		}
		return out, nil
	default:
		return v, nil
	}
}

// ResolveWith resolves a step's whole input mapping against the scope.
func (s *Scope) ResolveWith(with map[string]any) (map[string]any, error) {
	in := make(map[string]any, len(with))
	for k, v := range with {
		rv, err := s.resolveValue(v)
		if err != nil {
			return nil, err
		}
		in[k] = rv
	}
	return in, nil
}

// ResolveRef resolves a single ref path (used by branch conditions and foreach
// item lists).
func (s *Scope) ResolveRef(path string) (any, error) { return s.lookupRef(path) }
