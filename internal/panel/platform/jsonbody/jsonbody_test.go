package jsonbody_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sort"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// nest is depth objects, the innermost holding a scalar member.
func nest(depth int) string {
	return strings.Repeat(`{"a":`, depth) + `1` + strings.Repeat(`}`, depth)
}

func TestParse(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		code   apierrors.Code
		detail string
	}{
		{"object", `{"a":"x","n":1,"o":{"b":[true,null]}}`, "", ""},
		{"depth at the limit", nest(jsonbody.MaxDepth), "", ""},
		{"too deep", nest(jsonbody.MaxDepth + 1), apierrors.BadRequest, "The request body is nested too deeply."},
		// TASK-0231: MaxDepth counts objects and arrays, so an empty object
		// one level below the limit is refused like a non-empty one.
		{"too deep empty", strings.Repeat(`{"a":`, jsonbody.MaxDepth) + `{}` + strings.Repeat(`}`, jsonbody.MaxDepth), apierrors.BadRequest, "The request body is nested too deeply."},
		{"duplicate", `{"a":1,"a":2}`, apierrors.BadRequest, "The request body has a duplicate member."},
		{"duplicate nested", `{"o":{"a":1,"\u0061":2}}`, apierrors.BadRequest, "The request body has a duplicate member."},
		// GA-02: a lone surrogate escape is not valid JSON text (RFC 8259
		// § 8.2); it must not be decoded to U+FFFD.
		{"lone surrogate", `{"a":"\ud800"}`, apierrors.BadRequest, "The request body is not valid JSON."},
		{"invalid UTF-8", "{\"a\":\"\xff\"}", apierrors.BadRequest, "The request body is not valid JSON."},
		{"trailing", `{} {}`, apierrors.BadRequest, "The request body is not valid JSON."},
		{"malformed", `{"a":`, apierrors.BadRequest, "The request body is not valid JSON."},
		{"not an object", `[1]`, apierrors.ValidationFailed, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			obj, err := jsonbody.Parse([]byte(c.in))
			if c.code == "" {
				if err != nil || obj == nil {
					t.Fatalf("Parse(%q) = %v, %v", c.in, obj, err)
				}
				return
			}
			if got := problem.CodeOf(err); got != c.code {
				t.Fatalf("Parse(%q) code = %q (%v), want %q", c.in, got, err, c.code)
			}
			if pe, ok := errors.AsType[*problem.Error](err); c.detail != "" && (!ok || pe.Detail != c.detail) {
				t.Fatalf("Parse(%q) = %v, want detail %q", c.in, err, c.detail)
			}
		})
	}
}

func TestParseValues(t *testing.T) {
	obj, err := jsonbody.Parse([]byte(`{"s":"x","n":12,"b":false,"z":null,"a":[1],"o":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	if obj["s"] != "x" || obj["n"] != json.Number("12") || obj["b"] != false || obj["z"] != nil {
		t.Fatalf("scalars %#v", obj)
	}
	if a, ok := obj["a"].([]any); !ok || len(a) != 1 || a[0] != json.Number("1") {
		t.Fatalf("array %#v", obj["a"])
	}
	if o, ok := obj["o"].(jsonbody.Object); !ok || len(o) != 0 {
		t.Fatalf("object %#v", obj["o"])
	}
}

// Task: TASK-0733 AC-01 AC-03
func TestList(t *testing.T) {
	boom := errors.New("boom")
	const cut = ""
	for name, c := range map[string]struct {
		items []any
		err   error
		deaf  bool // list ignores the errors of each
		want  string
	}{
		"empty":                                    {want: `{"data":[]}`},
		"two":                                      {items: []any{"<a>", map[string]int{"b": 1}}, want: `{"data":["\u003ca\u003e",{"b":1}]}`},
		"an error before all":                      {err: boom, want: "failed: boom"},
		"a first item that does not encode":        {items: []any{func() {}, 1}, want: "failed: json: unsupported type: func()"},
		"an error after the first":                 {items: []any{1}, err: boom, want: cut},
		"a second item that does not encode":       {items: []any{1, func() {}}, want: cut},
		"an item that does not encode, unnoticed":  {items: []any{1, func() {}, 2}, deaf: true, want: cut},
		"a large list with an error after the end": {items: []any{strings.Repeat("x", 1<<20)}, err: boom, want: cut},
	} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			mux := http.NewServeMux()
			mux.HandleFunc("GET /lists/{id}", func(w http.ResponseWriter, r *http.Request) {
				jsonbody.List(w, r, slog.New(slog.NewTextHandler(&log, nil)), func(each func(any) error) error {
					for _, v := range c.items {
						if err := each(v); err != nil && !c.deaf {
							return err
						}
					}
					return c.err
				}, func(err error) { http.Error(w, "failed: "+err.Error(), http.StatusTeapot) })
			})
			s := httptest.NewServer(mux)
			defer s.Close()
			var body []byte
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.URL+"/lists/of-somebody", nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := s.Client().Do(req)
			if err == nil {
				body, err = io.ReadAll(res.Body)
				_ = res.Body.Close()
			}
			s.Close() // after it nobody writes to the log
			// Nobody else learns why a list was cut.
			if logged := log.String(); strings.Count(logged, `msg="answer cut" route="GET /lists/{id}" error=`) != map[bool]int{true: 1}[c.want == cut] || strings.Contains(logged, "of-somebody") {
				t.Errorf("log: %q", logged)
			}
			if c.want == cut {
				if err == nil || json.Valid(body) {
					t.Errorf("a cut list looks complete: %.100s %v", body, err)
				}
				return
			}
			if err != nil || string(body) != c.want+"\n" {
				t.Fatalf("%q %v, want %q", body, err, c.want)
			}
			if status := res.StatusCode; strings.HasPrefix(c.want, "failed") != (status == http.StatusTeapot) {
				t.Errorf("%d %s", status, body)
			} else if status == http.StatusOK && (res.Header.Get("Content-Type") != "application/json" || res.Header.Get("Cache-Control") != "no-store") {
				t.Errorf("%v", res.Header)
			}
		})
	}
}

// A page is a list with the cursor behind it.
//
// Task: TASK-0746 AC-03
func TestPage(t *testing.T) {
	next := "a<b"
	for name, c := range map[string]struct {
		items []any
		next  *string
		err   error
		want  string // "" is a connection that ends early
	}{
		"empty":                   {want: `{"data":[],"next_cursor":null}`},
		"the last":                {items: []any{1, "<"}, want: `{"data":[1,"\u003c"],"next_cursor":null}`},
		"one before":              {items: []any{1}, next: &next, want: `{"data":[1],"next_cursor":"a\u003cb"}`},
		"an error before all":     {err: errors.New("boom"), want: "failed: boom"},
		"an error after an entry": {items: []any{1}, next: &next, err: errors.New("boom")},
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			defer func() {
				if cut := recover() != nil; cut != (c.want == "") {
					t.Errorf("cut: %v", cut)
				}
				if got := w.Body.String(); c.want != "" && got != c.want+"\n" || c.want == "" && json.Valid([]byte(got)) {
					t.Errorf("%q, want %q", got, c.want)
				}
			}()
			jsonbody.Page(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), slog.New(slog.DiscardHandler), func(each func(any) error) (*string, error) {
				for _, v := range c.items {
					if err := each(v); err != nil {
						return nil, err
					}
				}
				return c.next, c.err
			}, func(err error) { http.Error(w, "failed: "+err.Error(), http.StatusTeapot) })
		})
	}
}

// filled is an object of size bytes with a list that repeats item as often as
// fits, but at most n times. The rest is a text, so that the size is exact.
func filled(item string, n, size int) string {
	const start, middle, end = `{"list":[`, `],"text":"`, `"}`
	n = min(n, (size-len(start)-len(middle)-len(end))/(len(item)+1))
	list := strings.TrimSuffix(strings.Repeat(item+",", n), ",")
	return start + list + middle + strings.Repeat("x", size-len(start)-len(list)-len(middle)-len(end)) + end
}

// members is an object with n members of the smallest value.
func members(n int) string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf(`"%x":0`, i)
	}
	return "{" + strings.Join(names, ",") + "}"
}

// A body with too many values is refused where it has them: what follows is
// not even looked at.
//
// Task: TASK-0756 AC-01
func TestAttackTooManyValues(t *testing.T) {
	refused := func(name string, err error) {
		t.Helper()
		e, ok := errors.AsType[*problem.Error](err)
		if !ok || e.Code != apierrors.BadRequest || e.Detail != "The request body has too many values." {
			t.Errorf("%s: %v", name, err)
		}
	}
	list := func(n int) string { return `{"a":[` + strings.TrimSuffix(strings.Repeat("0,", n), ",") }
	const outside = 8 + 2 + 1 // the object, the name and the list
	if _, err := jsonbody.Parse([]byte(list(jsonbody.MaxValues-outside) + "]}")); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	_, err := jsonbody.Parse([]byte(list(jsonbody.MaxValues-outside+1) + ` and no JSON after it`))
	refused("over the limit", err)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(list(jsonbody.MaxValues)+"]}"))
	r.Header.Set("Content-Type", "application/json")
	_, err = jsonbody.Read(r)
	refused("a request", err)
	if _, err := jsonbody.ParseUpTo([]byte(list(jsonbody.MaxValues)+"]}"), 2*jsonbody.MaxValues); err != nil {
		t.Errorf("a route with a higher limit: %v", err)
	}
	// Short texts alone never get there.
	if _, err := jsonbody.Parse([]byte(filled(`"a"`, 64<<10, 64<<10))); err != nil {
		t.Errorf("64 KiB of short texts: %v", err)
	}
}

// What a decoded body holds is bound to its size, whatever it is made of.
//
// Task: TASK-0756 AC-02
func TestAttackDecodedBodies(t *testing.T) {
	live := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc) //nolint:gosec // far below the limit
	}
	for name, item := range map[string]string{
		"numbers":        "0",
		"texts":          `"a"`,
		"empty lists":    "[]",
		"lists":          "[0]",
		"longer lists":   "[0,0,0,0,0]",
		"empty objects":  "{}",
		"objects":        `{"a":0}`,
		"nested objects": `{"a":{}}`,
		"9 members":      members(9),
		"113 members":    members(113),
		"897 members":    members(897),
	} {
		for _, c := range []struct{ size, limit int }{{64 << 10, jsonbody.MaxValues}, {4 << 20, jsonbody.MaxValues}, {1 << 20, format.MaxValues}} {
			size := c.size
			// As many of them as are not refused, and a text for the rest.
			refused := sort.Search(min(size/len(item), 2*c.limit), func(n int) bool {
				_, err := jsonbody.ParseUpTo([]byte(`{"list":[`+strings.Repeat(item+",", n)+`0],"text":""}`), c.limit)
				return err != nil
			})
			body := []byte(filled(item, refused-1, size))
			before := live()
			obj, err := jsonbody.ParseUpTo(body, c.limit)
			held := live() - before
			if err != nil {
				t.Fatalf("%s, %d bytes: %v", name, size, err)
			}
			if limit := int64(max(1<<20, 4*size)); held > limit {
				t.Errorf("%s: %d bytes hold %d, more than %d", name, size, held, limit)
			}
			t.Logf("%-14s %7d bytes hold %.2f MiB", name, size, float64(held)/(1<<20))
			runtime.KeepAlive(obj)
			runtime.KeepAlive(body)
		}
	}
}
