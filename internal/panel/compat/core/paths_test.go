package core_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/panel/compat/core"
)

// notPaths are the texts of the file routes that name no file.
var notPaths = map[string]bool{"C34 extension": true, "C38 files.*.mode": true, "C39 url": true}

// put sets the field name of a body to value and makes what is above it.
func put(body map[string]any, name string, value any) {
	head, tail, below := strings.Cut(name, ".")
	if !below {
		body[head] = value
		return
	}
	if tail == "*" {
		body[head] = []any{value}
		return
	}
	member := strings.TrimPrefix(tail, "*.")
	list, _ := body[head].([]any)
	if len(list) == 0 {
		list = []any{map[string]any{}}
	}
	list[0].(map[string]any)[member] = value //nolint:forcetypeassert // made above
	body[head] = list
}

// textsOf are the texts in a decoded body.
func textsOf(v any) []string {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var tree any
	if json.Unmarshal(raw, &tree) != nil {
		return nil
	}
	var out []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			out = append(out, v)
		case []any:
			for _, e := range v {
				walk(e)
			}
		case map[string]any:
			for _, e := range v {
				walk(e)
			}
		}
	}
	walk(tree)
	return out
}

// The name of a file is taken as it is on every file route, in the query, in
// JSON and in a form: with a space or a line break at its end it is another
// file than without. Only an empty one is none. Every other text is trimmed.
//
// Task: TASK-0531 AC-02 (D22, S-12)
func TestAttackNamesOfFilesAreTakenAsTheyAre(t *testing.T) {
	t.Parallel()
	names := []string{"notes ", " notes", "notes\n", "\r\nnotes", "notes\t", "a /b ", "   ", "\n", "notes\u00a0"}
	checked := 0
	for _, route := range compat.Routes() {
		if !strings.Contains(route.Path, "{server}/files/") {
			continue
		}
		for _, p := range route.Parameters {
			if p.InPath || p.Kind != compat.String {
				continue
			}
			if route.ID == "C28" && p.Name != "directory" {
				t.Errorf("%s: is %s a path?", route.ID, p.Name)
			}
			for _, name := range names {
				var got string
				res := ask{t: t, route: route.ID, query: url.Values{p.Name: {name}}.Encode(), body: strings.NewReader("a"), media: "text/plain"}.answer(func(_ context.Context, call *core.Call) (core.Reply, error) {
					got, _ = call.Query.Text(p.Name)
					return core.Reply{}, core.NotImplemented()
				})
				if res.Code != http.StatusNotImplemented || got != name {
					t.Errorf("%s ?%s=%q: %d, %q", route.ID, p.Name, name, res.Code, got)
				}
			}
			checked++
		}
		if route.Request == nil {
			continue
		}
		for _, field := range route.Fields {
			if field.Kind != compat.String && field.Name != "files.*" {
				continue
			}
			for _, name := range names {
				body, form := map[string]any{}, url.Values{}
				for _, other := range route.Fields {
					if other.Kind == compat.String || other.Name == "files.*" {
						value := map[string]string{"url": "https://example.com/a", "files.*.mode": "644", "extension": "zip"}[other.Name]
						if value == "" {
							value = "x"
						}
						if other.Name == field.Name {
							if value = name; notPaths[route.ID+" "+field.Name] {
								value = " " + map[string]string{"url": "https://example.com/a", "files.*.mode": "644", "extension": "zip"}[other.Name] + "\n"
							}
						}
						put(body, other.Name, value)
						key, below, _ := strings.Cut(strings.ReplaceAll(other.Name, "*", "0"), ".")
						if below != "" {
							key += "[" + strings.ReplaceAll(below, ".", "][") + "]"
						}
						form.Set(key, value)
					}
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				for media, sent := range map[string]string{jsonType: string(raw), formType: form.Encode()} {
					target := reflect.New(reflect.TypeOf(route.Request))
					res := ask{t: t, route: route.ID, media: media, body: strings.NewReader(sent), kind: compat.Pelican}.answer(func(_ context.Context, call *core.Call) (core.Reply, error) {
						return core.Reply{}, orPending(core.DecodeInto(call, target.Interface()))
					})
					texts := textsOf(target.Elem().Interface())
					if want := !notPaths[route.ID+" "+field.Name]; res.Code != http.StatusNotImplemented || slices.Contains(texts, name) != want {
						t.Errorf("%s %s %q as %s: %d %s, %q", route.ID, field.Name, name, media, res.Code, res.Body, texts)
					}
				}
			}
			checked++
		}
	}
	if checked < 24 {
		t.Errorf("only %d fields", checked)
	}
	// No name is still none.
	for _, body := range []string{`{"root":"","files":[""]}`, `{"root":"/","files":[]}`} {
		if _, res := decoded[compat.FilesDeleteRequest](t, "C36", jsonType, body, compat.Pterodactyl); res.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", body, res.Code, res.Body)
		}
	}
}
