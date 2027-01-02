package replay_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/test/compat/record"
)

// sequence is what one integration sends to a panel, see
// test/compat/sequences/README.md.
type sequence struct {
	Integration string            `json:"integration"`
	Sources     []string          `json:"sources"`
	Documented  string            `json:"documented"`
	Assumed     string            `json:"assumed"`
	Headers     map[string]string `json:"headers"`
	Steps       []call            `json:"steps"`
}

type call struct {
	Name    string            `json:"name"`
	Only    string            `json:"only"`
	Basis   string            `json:"basis"`
	Key     string            `json:"key"`
	Request string            `json:"request"`
	Body    any               `json:"body"`
	Status  int               `json:"status"`
	Expect  map[string]any    `json:"expect"`
	Save    map[string]string `json:"save"`
}

func readSequence(t testing.TB, file string) sequence {
	t.Helper()
	data, err := fs.ReadFile(os.DirFS(filepath.Dir(file)), filepath.Base(file))
	if err != nil {
		t.Fatal(err)
	}
	var s sequence
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	d.UseNumber()
	if err := d.Decode(&s); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return s
}

// The integrations work with Halvo from their first request to the end of a
// service: each gets the answers that it reads, in both dialects.
//
// Task: TASK-0532 AC-02 (SPEC-0016 AC-11)
func TestIntegrations(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("..", "sequences", "*.json"))
	if err != nil || len(files) < 6 {
		t.Fatalf("%d sequences: %v", len(files), err)
	}
	for _, d := range record.Dialects {
		t.Run(d.String(), func(t *testing.T) {
			t.Parallel()
			for _, file := range files {
				s := readSequence(t, file)
				t.Run(strings.TrimSuffix(filepath.Base(file), ".json"), func(t *testing.T) {
					w := newWorld(t, d, t.TempDir())
					_ = w.runner.Run(t.Context(), append(record.Seed(d), setup(d)...))
					if t.Failed() {
						t.FailNow()
					}
					// A shop creates accounts without a password, and Halvo sends
					// their owners a link to set one.
					w.must(w.set("mail.host", settings.Change{Value: "smtp.example.test"}))
					w.must(w.set("mail.from_address", settings.Change{Value: "panel@example.com"}))
					maps.Copy(w.runner.Vars, map[string]any{
						"image": "ghcr.io/pterodactyl/yolks:alpine", "node_count": json.Number(strconv.Itoa(len(w.nodes))),
						"admin_email": w.admin.Email, "owner_email": w.users["owner"].Email,
					})
					for _, c := range s.Steps {
						if c.Only != "" && c.Only != d.Dir() {
							continue
						}
						if err := w.call(t.Context(), s.Headers, c); err != nil {
							t.Fatalf("%s: %s, %s: %v", s.Integration, c.Name, c.Request, err)
						}
					}
				})
			}
		})
	}
}

// Every sequence names the documentation it is made from, and every step
// where it comes from.
func TestSequencesNameTheirSources(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("..", "sequences", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		s := readSequence(t, file)
		if s.Integration == "" || len(s.Sources) == 0 || s.Documented == "" || s.Assumed == "" {
			t.Errorf("%s: the integration, its sources, what they say or what is assumed is missing", file)
		}
		for _, c := range s.Steps {
			if !slices.Contains([]string{"documented", "SPEC-0016", "assumed"}, c.Basis) {
				t.Errorf("%s: %s: the basis is %q", file, c.Name, c.Basis)
			}
		}
	}
}

func (w *world) call(ctx context.Context, headers map[string]string, c call) error {
	method, path, ok := strings.Cut(c.Request, " ")
	if !ok {
		return fmt.Errorf("no request: %q", c.Request)
	}
	path = fmt.Sprint(w.fill(path + " ")) // never a single value
	var body io.Reader = http.NoBody
	if c.Body != nil {
		data, err := json.Marshal(w.fill(c.Body))
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	r, err := http.NewRequestWithContext(ctx, method, w.URL+strings.TrimSpace(path), body)
	if err != nil {
		return err
	}
	r.Header.Set("Accept", "application/json")
	if c.Body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	for name, value := range headers {
		r.Header.Set(name, value)
	}
	key := c.Key
	if key == "" {
		key = "app"
	}
	r.Header.Set("Authorization", fmt.Sprintf("Bearer %v", w.runner.Vars["key_"+key]))
	res, err := w.runner.Client.Do(r)
	if err != nil {
		return err
	}
	text, err := io.ReadAll(res.Body)
	if err = errors.Join(err, res.Body.Close()); err != nil {
		return err
	}
	if res.StatusCode != c.Status {
		return fmt.Errorf("status %d instead of %d: %.600s", res.StatusCode, c.Status, text)
	}
	var answer any
	if len(text) > 0 {
		d := json.NewDecoder(bytes.NewReader(text))
		d.UseNumber()
		if err := d.Decode(&answer); err != nil {
			return fmt.Errorf("%w: %.300s", err, text)
		}
	}
	for at, want := range c.Expect {
		got, ok := valueAt(answer, fmt.Sprint(w.fill(at)))
		if want = w.fill(want); !ok || want == "*" && got == nil || want != "*" && !same(got, want) {
			return fmt.Errorf("%s is %v, not %v: %.600s", at, got, want, text)
		}
	}
	for name, at := range c.Save {
		got, ok := valueAt(answer, at)
		if !ok {
			return fmt.Errorf("no %s: %.600s", at, text)
		}
		w.runner.Vars[name] = got
	}
	return nil
}

func same(a, b any) bool {
	return reflect.DeepEqual(a, b) || reflect.TypeOf(a) == reflect.TypeOf(b) && fmt.Sprint(a) == fmt.Sprint(b)
}

var placeholder = regexp.MustCompile(`\{([a-z0-9_]+)(\|text)?\}`)

// fill puts the saved values into a body. A text that is only the name of one
// becomes the value itself.
func (w *world) fill(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = w.fill(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = w.fill(e)
		}
		return out
	case string:
		if m := placeholder.FindStringSubmatch(v); m != nil && m[0] == v && m[2] == "" {
			if value, ok := w.runner.Vars[m[1]]; ok {
				return value
			}
		}
		return placeholder.ReplaceAllStringFunc(v, func(s string) string {
			value, ok := w.runner.Vars[placeholder.FindStringSubmatch(s)[1]]
			if !ok {
				w.t.Fatalf("no value %s", s)
			}
			return fmt.Sprint(value)
		})
	default:
		return v
	}
}

// valueAt is the value at a path such as data.0.attributes.id. In a list
// id=7 is the element with this attribute.
func valueAt(v any, at string) (any, bool) {
	for part := range strings.SplitSeq(at, ".") {
		switch now := v.(type) {
		case map[string]any:
			e, ok := now[part]
			if !ok {
				return nil, false
			}
			v = e
		case []any:
			if part == "length" {
				v = json.Number(strconv.Itoa(len(now)))
				continue
			}
			if name, text, ok := strings.Cut(part, "="); ok {
				at := slices.IndexFunc(now, func(e any) bool {
					got, ok := valueAt(e, "attributes."+name)
					return ok && fmt.Sprint(got) == text
				})
				if at < 0 {
					return nil, false
				}
				v = now[at]
				continue
			}
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(now) {
				return nil, false
			}
			v = now[i]
		default:
			return nil, false
		}
	}
	return v, true
}
