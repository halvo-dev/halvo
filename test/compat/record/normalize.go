package record

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/halvo/halvo/test/compat/redact"
)

//go:embed normalization.json
var normalizationJSON []byte

// normalization is the committed list of values that may differ between two
// recordings.
type normalization struct {
	Comment  string `json:"comment"`
	Patterns []struct {
		Kind  string `json:"kind"`
		Match string `json:"match"`
		re    *regexp.Regexp
	} `json:"patterns"`
	Fields []normalField `json:"fields"`
}

// normalField is a value that differs in the fixtures of the named routes,
// or of every route.
type normalField struct {
	Kind   string   `json:"kind"`
	Routes []string `json:"routes,omitempty"`
	Path   string   `json:"path"`
	Reason string   `json:"reason"`
}

func loadNormalization() (*normalization, error) {
	var n normalization
	if err := json.Unmarshal(normalizationJSON, &n); err != nil {
		return nil, fmt.Errorf("normalization.json: %w", err)
	}
	for i := range n.Patterns {
		re, err := regexp.Compile(n.Patterns[i].Match)
		if err != nil {
			return nil, fmt.Errorf("normalization.json: %w", err)
		}
		n.Patterns[i].re = re
	}
	return &n, nil
}

func (n *normalization) field(route string, path []string) (string, bool) {
	for _, f := range n.Fields {
		if len(f.Routes) > 0 && !slices.Contains(f.Routes, route) {
			continue
		}
		want := strings.Split(f.Path, ".")
		if len(want) > len(path) {
			continue
		}
		tail, ok := path[len(path)-len(want):], true
		for i := range want {
			ok = ok && (want[i] == "*" || want[i] == tail[i])
		}
		if ok {
			return f.Kind, true
		}
	}
	return "", false
}

// apply replaces every normalized value by its kind. A null stays a null:
// a field that is empty in one recording only is a real difference.
func (n *normalization) apply(route string, v any, path []string) any {
	if v == nil {
		return nil
	}
	if kind, ok := n.field(route, path); ok {
		return "<" + kind + ">"
	}
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = n.apply(route, e, append(slices.Clone(path), k))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = n.apply(route, e, append(slices.Clone(path), "[]"))
		}
		return out
	case string:
		for _, p := range n.Patterns {
			v = p.re.ReplaceAllString(v, "<"+p.Kind+">")
		}
		return v
	default:
		return v
	}
}

// Compare lists the differences of two recordings that the normalization
// list does not cover, one line per value.
func Compare(a, b string) ([]string, error) {
	n, err := loadNormalization()
	if err != nil {
		return nil, err
	}
	left, err := readAll(a)
	if err != nil {
		return nil, err
	}
	right, err := readAll(b)
	if err != nil {
		return nil, err
	}
	if len(left) == 0 {
		return nil, errors.New("no fixture below " + a)
	}
	var out []string
	for _, name := range sortedKeys(left) {
		r, ok := right[name]
		if !ok {
			out = append(out, name+": only in the first recording")
			continue
		}
		// A name is <dialect>/<route>/<case>.json.
		route := filepath.Base(filepath.Dir(name))
		diffValues(n.apply(route, left[name], nil), n.apply(route, r, nil), name+":", &out)
	}
	for _, name := range sortedKeys(right) {
		if _, ok := left[name]; !ok {
			out = append(out, name+": only in the second recording")
		}
	}
	return out, nil
}

func diffValues(a, b any, path string, out *[]string) {
	switch x := a.(type) {
	case map[string]any:
		if y, ok := b.(map[string]any); ok {
			keys := sortedKeys(x)
			for k := range y {
				if _, ok := x[k]; !ok {
					keys = append(keys, k)
				}
			}
			slices.Sort(keys)
			for _, k := range keys {
				xv, inX := x[k]
				yv, inY := y[k]
				if inX != inY {
					*out = append(*out, fmt.Sprintf("%s %s: only in one recording", path, k))
					continue
				}
				diffValues(xv, yv, path+" "+k, out)
			}
			return
		}
	case []any:
		if y, ok := b.([]any); ok && len(x) == len(y) {
			for i := range x {
				diffValues(x[i], y[i], fmt.Sprintf("%s [%d]", path, i), out)
			}
			return
		}
	}
	if textOf(a) != textOf(b) {
		*out = append(*out, fmt.Sprintf("%s: %.120q and %.120q", path, textOf(a), textOf(b)))
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// readAll reads every fixture below dir by its relative name.
func readAll(dir string) (map[string]any, error) {
	out := map[string]any{}
	fsys := os.DirFS(dir)
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".json") || d.Name() == redact.LogName {
			return err
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		if out[path], err = redact.Decode(data); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("fixtures: %w", err)
	}
	return out, nil
}
