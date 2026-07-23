package kernel

import (
	"fmt"
	"regexp"
	"strings"
)

var refRe = regexp.MustCompile(`\$\{([^}]+)\}`)

// lookupRef resolves a ref path like "steps.fetch.output.body" or "item" /
// "item.field" against prior step outputs and the current foreach item.
func lookupRef(path string, outputs map[string]map[string]any, item any) (any, error) {
	parts := strings.Split(path, ".")
	switch {
	case parts[0] == "item":
		if item == nil {
			return nil, fmt.Errorf("ref %q used outside foreach", path)
		}
		if len(parts) == 1 {
			return item, nil
		}
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("ref %q: item is not an object", path)
		}
		v, ok := m[parts[1]]
		if !ok {
			return nil, fmt.Errorf("ref %q: item has no field %q", path, parts[1])
		}
		return v, nil
	case parts[0] == "steps" && len(parts) == 4 && parts[2] == "output":
		out, ok := outputs[parts[1]]
		if !ok {
			return nil, fmt.Errorf("ref %q: step %q has no recorded output", path, parts[1])
		}
		v, ok := out[parts[3]]
		if !ok {
			return nil, fmt.Errorf("ref %q: output of %q has no field %q", path, parts[1], parts[3])
		}
		return v, nil
	default:
		return nil, fmt.Errorf("unsupported ref %q (want steps.<id>.output.<field> or item[.field])", path)
	}
}

// resolveValue substitutes ${...} refs inside a value. A string that is exactly
// one ref resolves to the raw referenced value (so lists survive); a string with
// embedded refs interpolates them; maps and lists recurse; everything else
// passes through.
func resolveValue(v any, outputs map[string]map[string]any, item any) (any, error) {
	switch t := v.(type) {
	case string:
		m := refRe.FindStringSubmatch(t)
		if m != nil && m[0] == t {
			return lookupRef(m[1], outputs, item)
		}
		var rerr error
		s := refRe.ReplaceAllStringFunc(t, func(match string) string {
			path := match[2 : len(match)-1]
			rv, err := lookupRef(path, outputs, item)
			if err != nil {
				rerr = err
				return match
			}
			return fmt.Sprint(rv)
		})
		return s, rerr
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, mv := range t {
			rv, err := resolveValue(mv, outputs, item)
			if err != nil {
				return nil, err
			}
			out[k] = rv
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, lv := range t {
			rv, err := resolveValue(lv, outputs, item)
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

// resolveWith resolves a step's full input mapping.
func resolveWith(with map[string]any, outputs map[string]map[string]any, item any) (map[string]any, error) {
	in := make(map[string]any, len(with))
	for k, v := range with {
		rv, err := resolveValue(v, outputs, item)
		if err != nil {
			return nil, err
		}
		in[k] = rv
	}
	return in, nil
}
