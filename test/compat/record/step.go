package record

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// Step is one request to a panel. With a Case its exchange becomes the
// fixture <ID>/<Case>.json; without one it only prepares the next steps.
type Step struct {
	// ID is a route of the inventory, or an error row for a request that
	// belongs to no route. Row names the error row a route's case covers.
	ID, Case, Row string
	Key           string
	Method        string
	// Path is below /api, with {name} for a saved value, and may carry a
	// query.
	Path   string
	Body   any
	Raw    []byte
	Accept string
	// Want lists the accepted statuses; the first 2xx ones by default.
	Want []int
	// Save stores values of the answer under a name, by a path such as
	// data.0.attributes.id.
	Save map[string]string
	// Until repeats the request until the value at the path has the given
	// text. A missing value has the text "<none>".
	Until [2]string
	// Repeat sends the request until it answers with this status.
	Repeat int
	// Hook runs before the request.
	Hook []Op
	// After runs after the request, whatever its answer was.
	After []Op
}

// Op is one operation of stack/hook.php.
type Op struct {
	SQL     string         `json:"sql,omitempty"`
	Params  []any          `json:"params,omitempty"`
	Artisan string         `json:"artisan,omitempty"`
	Args    map[string]any `json:"args,omitempty"`
	Env     string         `json:"env,omitempty"`
	Value   string         `json:"value,omitempty"`
	// Save stores the result: the inserted ID, or the first column of the
	// first row.
	Save string `json:"-"`
}

// Ref is a saved value in a request body or an SQL parameter; it keeps its
// JSON type.
type Ref string

// obj is a JSON object of a request.
type obj = map[string]any

func (s *Step) key(k string) *Step                  { s.Key = k; return s }
func (s *Step) row(r string) *Step                  { s.Row = r; return s }
func (s *Step) want(codes ...int) *Step             { s.Want = codes; return s }
func (s *Step) before(ops ...Op) *Step              { s.Hook = append(s.Hook, ops...); return s }
func (s *Step) after(ops ...Op) *Step               { s.After = append(s.After, ops...); return s }
func (s *Step) until(path, text string) *Step       { s.Until = [2]string{path, text}; return s }
func (s *Step) untilStatus(code int) *Step          { s.Repeat = code; return s }
func (s *Step) raw(body []byte, codes ...int) *Step { s.Raw = body; s.Want = codes; return s }
func (s *Step) save(name, path string) *Step {
	if s.Save == nil {
		s.Save = map[string]string{}
	}
	s.Save[name] = path
	return s
}

func (s *Step) accepts(code int) bool {
	if len(s.Want) == 0 {
		return code >= 200 && code < 300
	}
	for _, w := range s.Want {
		if w == code {
			return true
		}
	}
	return false
}

// MatchesRoute reports whether method and path (without /api and query) are
// a request to the route.
func (r Route) MatchesRoute(method, path string) bool {
	base := "client"
	if strings.HasPrefix(r.ID, "A") {
		base = "application"
	}
	want := strings.Split(strings.Trim(base+r.Path, "/"), "/")
	got := strings.Split(strings.Trim(path, "/"), "/")
	if method != r.Method || len(want) != len(got) {
		return false
	}
	for i := range want {
		if want[i] != got[i] && !strings.HasPrefix(want[i], "{") {
			return false
		}
	}
	return true
}

// lookup finds a dotted path in a decoded JSON value. Path parts that are
// numbers index lists; "key=value" picks the first list element whose
// attribute has that text.
func lookup(v any, path string) (any, bool) {
	if path == "" {
		return v, true
	}
	for _, part := range strings.Split(path, ".") {
		switch t := v.(type) {
		case map[string]any:
			next, ok := t[part]
			if !ok {
				return nil, false
			}
			v = next
		case []any:
			if name, text, ok := strings.Cut(part, "="); ok {
				found := false
				for _, e := range t {
					got, ok := lookup(e, "attributes")
					if !ok {
						got = e
					}
					if m, ok := got.(map[string]any); ok && text == textOf(m[name]) {
						v, found = e, true
						break
					}
				}
				if !found {
					return nil, false
				}
				continue
			}
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(t) {
				return nil, false
			}
			v = t[i]
		default:
			return nil, false
		}
	}
	return v, true
}

func textOf(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case string:
		return v
	case json.Number:
		return v.String()
	default:
		return fmt.Sprint(v)
	}
}

// expand replaces {name} by a saved value.
func expand(s string, vars map[string]any) (string, error) {
	var missing []string
	for i := strings.IndexByte(s, '{'); i >= 0; {
		j := strings.IndexByte(s[i:], '}')
		if j < 0 {
			break
		}
		name := s[i+1 : i+j]
		v, ok := vars[name]
		if !ok {
			missing = append(missing, name)
		}
		text := textOf(v)
		s = s[:i] + text + s[i+j+1:]
		next := strings.IndexByte(s[i+len(text):], '{')
		if next < 0 {
			break
		}
		i += len(text) + next
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("no saved value %q", missing)
	}
	return s, nil
}

// resolve replaces every Ref in a request value.
func resolve(v any, vars map[string]any) (any, error) {
	switch v := v.(type) {
	case Ref:
		got, ok := vars[string(v)]
		if !ok {
			return nil, fmt.Errorf("no saved value %q", string(v))
		}
		return got, nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			r, err := resolve(e, vars)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			r, err := resolve(e, vars)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	default:
		return v, nil
	}
}

// keepHeaders is the header subset of a fixture: what a client of the
// panels acts on. Everything else depends on the web server in front.
var keepHeaders = []string{"Content-Type", "Retry-After", "Allow", "X-Ratelimit-Limit", "Location"}

func headerSubset(h http.Header) map[string]any {
	out := map[string]any{}
	for _, k := range keepHeaders {
		if v := h.Get(k); v != "" {
			out[strings.ToLower(k)] = v
		}
	}
	return out
}
