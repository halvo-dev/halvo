package replay_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/halvo/halvo/test/compat/record"
	"github.com/halvo/halvo/test/compat/redact"
)

// normalization are the values that differ between two recordings of the same
// panel, from the list of the recorder.
type normalization struct {
	Patterns []struct {
		Kind  string `json:"kind"`
		Match string `json:"match"`
	} `json:"patterns"`
	Fields []struct {
		Kind   string   `json:"kind"`
		Routes []string `json:"routes"`
		Path   string   `json:"path"`
	} `json:"fields"`
}

func loadNormalization(t testing.TB) *normalization {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "record", "normalization.json"))
	if err != nil {
		t.Fatal(err)
	}
	var n normalization
	if err := json.Unmarshal(data, &n); err != nil {
		t.Fatal(err)
	}
	return &n
}

// apply replaces the values of the list by their kind. A null stays one: a
// field that is empty on one side only is a difference.
func (n *normalization) apply(route, at string, v any) any {
	if v == nil {
		return nil
	}
	for _, f := range n.Fields {
		if (len(f.Routes) == 0 || slices.Contains(f.Routes, route)) && matches(f.Path, at) {
			return "<" + f.Kind + ">"
		}
	}
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = n.apply(route, at+"."+k, e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = n.apply(route, at+"."+strconv.Itoa(i), e)
		}
		return out
	case string:
		for _, p := range n.Patterns {
			v = regexp.MustCompile(p.Match).ReplaceAllString(v, "<"+p.Kind+">")
		}
		return v
	default:
		return v
	}
}

// matches reports whether the end of a path is pattern, in which * stands for
// one part.
func matches(pattern, at string) bool {
	want, got := strings.Split(pattern, "."), strings.Split(at, ".")
	if len(want) > len(got) {
		return false
	}
	got = got[len(got)-len(want):]
	for i := range want {
		if want[i] != "*" && want[i] != got[i] {
			return false
		}
	}
	return true
}

// absent is the value of a field that one side does not have.
type absent struct{}

func (absent) String() string { return "(absent)" }

// change is one place where Halvo answers something else.
type change struct {
	name, at        string // the case and the path in its fixture
	recorded, halvo any
}

func (c change) String() string { return fmt.Sprintf("%s → %s", show(c.recorded), show(c.halvo)) }

func show(v any) string {
	if a, ok := v.(absent); ok {
		return a.String()
	}
	var out strings.Builder
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)
	return strings.TrimSpace(out.String())
}

func diff(name, at string, recorded, halvo any, out *[]change) {
	switch a := recorded.(type) {
	case map[string]any:
		if b, ok := halvo.(map[string]any); ok {
			keys := maps.Clone(a)
			maps.Copy(keys, b)
			for _, k := range slices.Sorted(maps.Keys(keys)) {
				diff(name, at+"."+k, field(a, k), field(b, k), out)
			}
			return
		}
	case []any:
		if b, ok := halvo.([]any); ok {
			if onlyTexts(a) && onlyTexts(b) { // a set: only what one side has
				for _, v := range a {
					if !slices.Contains(b, v) {
						*out = append(*out, change{name, at + ".-", v, absent{}})
					}
				}
				for _, v := range b {
					if !slices.Contains(a, v) {
						*out = append(*out, change{name, at + ".-", absent{}, v})
					}
				}
				return
			}
			for i := range max(len(a), len(b)) {
				var x, y any = absent{}, absent{}
				if i < len(a) {
					x = a[i]
				}
				if i < len(b) {
					y = b[i]
				}
				diff(name, at+"."+strconv.Itoa(i), x, y, out)
			}
			return
		}
	}
	if !reflect.DeepEqual(recorded, halvo) {
		*out = append(*out, change{name, at, recorded, halvo})
	}
}

func field(m map[string]any, k string) any {
	if v, ok := m[k]; ok {
		return v
	}
	return absent{}
}

func onlyTexts(list []any) bool {
	return !slices.ContainsFunc(list, func(v any) bool { _, ok := v.(string); return !ok })
}

// fixtures reads the ones below a directory by route and case.
func fixtures(t testing.TB, dir string) map[string]any {
	t.Helper()
	out := map[string]any{}
	fsys := os.DirFS(dir)
	files, err := fs.Glob(fsys, "*/*.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			t.Fatal(err)
		}
		fixture, err := redact.Decode(data)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		name := strings.TrimSuffix(file, ".json")
		if err := arrange(name, fixture); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		out[name] = fixture
	}
	return out
}

// arrange gives an answer a form in which the same things are next to each
// other. A file as text becomes its content. A list of things with a name, the
// variables of an egg and the permissions of a role, becomes one by name, and
// its order a value of its own.
func arrange(name string, fixture any) error {
	answer := asObject(asObject(fixture)["response"])
	if text, ok := answer["body_text"].(string); ok && strings.HasPrefix(name, "A49/") {
		var content any
		if err := yaml.Unmarshal([]byte(text), &content); err != nil {
			return err
		}
		data, err := json.Marshal(content)
		if err != nil {
			return err
		}
		if answer["body_text"], err = redact.Decode(data); err != nil {
			return err
		}
	}
	for _, part := range []string{"body", "body_text"} {
		if v, ok := answer[part]; ok {
			answer[part] = byName(v)
		}
	}
	if strings.HasPrefix(name, "C10/") || strings.HasPrefix(name, "C21/") {
		arrangeHistory(asObject(answer["body"]))
	}
	return nil
}

func byName(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			v[k] = byName(e)
		}
	case []any:
		named, order := map[string]any{}, []string{}
		for i, e := range v {
			v[i] = byName(e)
			item := asObject(e)
			if a, ok := item["attributes"].(map[string]any); ok {
				item = a
			}
			key, ok := item["env_variable"].(string)
			if asObject(e)["object"] == "permissions" {
				key, ok = item["name"].(string)
			}
			if ok {
				named[key] = v[i]
				order = append(order, key)
			}
		}
		if len(v) > 0 && len(named) == len(v) {
			named["order"] = strings.Join(order, ", ")
			return named
		}
	}
	return v
}

// arrangeHistory makes the first event of each kind the one that is compared.
// The histories have not the same length, because the panels note different
// things, so the place of an event says nothing.
func arrangeHistory(body map[string]any) {
	list, _ := body["data"].([]any)
	events := map[string]any{}
	for _, e := range list {
		event := strings.ReplaceAll(fmt.Sprint(asObject(asObject(e)["attributes"])["event"]), ".", "/")
		if _, ok := events[event]; !ok {
			events[event] = e
		}
	}
	pages := asObject(asObject(body["meta"])["pagination"])
	whole := fmt.Sprint(pages["total"]) == strconv.Itoa(len(list))
	for _, k := range []string{"total", "count", "total_pages", "links"} {
		pages[k] = "<of the length>"
	}
	body["data"], body["whole"] = events, whole
}

// onlyCommonEvents leaves out what only one side has, unless both show their
// whole history: on a part of it the other events may be on another page.
func onlyCommonEvents(recorded, halvo any) {
	a, b := asObject(asObject(asObject(recorded)["response"])["body"]), asObject(asObject(asObject(halvo)["response"])["body"])
	whole := a["whole"] == true && b["whole"] == true
	delete(a, "whole")
	delete(b, "whole")
	x, y := asObject(a["data"]), asObject(b["data"])
	if whole {
		return
	}
	maps.DeleteFunc(x, func(k string, _ any) bool { _, ok := y[k]; return !ok })
	maps.DeleteFunc(y, func(k string, _ any) bool { _, ok := x[k]; return !ok })
}

// status says what an answer is, for one with another status than the
// recorded: there is no use in comparing the rest.
func status(answer map[string]any) string {
	kind := ""
	body := asObject(answer["body"])
	if list, ok := body["errors"].([]any); ok && len(list) > 0 {
		kind = fmt.Sprint(asObject(list[0])["code"])
	} else if body["object"] != nil {
		kind = fmt.Sprint(body["object"])
	} else if body["code"] != nil {
		kind = fmt.Sprint(body["code"])
	}
	return strings.TrimSpace(fmt.Sprint(answer["status"], " ", kind))
}

func asObject(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// compare reports every difference between two directories of fixtures that
// is not expected, and every expected one that is not there.
func compare(t testing.TB, d record.Dialect, without []string, recorded, halvo string) {
	t.Helper()
	n := loadNormalization(t)
	want, got := fixtures(t, recorded), fixtures(t, halvo)
	var all []change
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if slices.Contains(without, path.Dir(name)) {
			delete(got, name)
			continue
		}
		answer, ok := got[name]
		if !ok {
			t.Errorf("%s is not replayed", name)
			continue
		}
		route := path.Dir(name)
		if route == "C10" || route == "C21" {
			onlyCommonEvents(want[name], answer)
		}
		a, b := asObject(asObject(want[name])["response"]), asObject(asObject(answer)["response"])
		if fmt.Sprint(a["status"]) != fmt.Sprint(b["status"]) {
			all = append(all, change{name, ".response", status(a), status(b)})
			continue
		}
		diff(name, "", n.apply(route, "", want[name]), n.apply(route, "", answer), &all)
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("%s has no recording", name)
		}
	}
	found := len(all)
	all = unexpected(t, d, without, all)
	groups := map[string][]string{}
	for _, c := range all {
		key := regexp.MustCompile(`\.\d+`).ReplaceAllString(c.at, ".*") + ": " + c.String()
		if !slices.Contains(groups[key], c.name) {
			groups[key] = append(groups[key], c.name)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(groups)) {
		t.Errorf("%.700s\n\t%d: %.300s", key, len(groups[key]), strings.Join(groups[key], " "))
	}
	t.Logf("%s: %d fixtures replayed, %d places with an expected difference", d, len(got), found-len(all))
}
