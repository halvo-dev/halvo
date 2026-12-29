package importer_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// withFiles is the base source with these config files.
func withFiles(t *testing.T, files string) importer.Result {
	t.Helper()
	return run(t, source(t, func(m map[string]any) {
		obj(m, "config")["files"] = files
		m["variables"] = append(m["variables"].([]any), //nolint:forcetypeassert // test fixture
			map[string]any{"name": "World", "env_variable": "world", "default_value": "my world", "user_viewable": true, "user_editable": true, "rules": "nullable"})
	}))
}

// edit renders the parts of an edit that a test compares.
func edit(e format.ConfigEdit) string {
	when := ""
	if e.WhenCurrentEquals != nil {
		when += " == " + *e.WhenCurrentEquals
	}
	if e.WhenCurrentMatches != nil {
		when += " =~ " + *e.WhenCurrentMatches
	}
	return e.Key + when + " -> " + e.Value + " " + e.Type
}

// Every form of an edit that the daemon supports is translated: a regular
// expression as a condition, array elements, xml paths and toml tables.
//
// Task: TASK-0566 AC-02
func TestConfigEditsTranslate(t *testing.T) {
	for _, c := range []struct{ parser, find, want string }{
		{"yaml", `{"servers.*.address":{"regex:^(127\\.0\\.0\\.1|localhost)(:\\d{1,5})?$":"{{config.docker.interface}}$2"}}`,
			`servers.*.address =~ ^(127\.0\.0\.1|localhost)(:\d{1,5})?$ -> {{node.gateway_ipv4}}$2 auto`},
		{"json", `{"a":{"regex:^x$":1,"y":true}}`, "a =~ ^x$ -> 1 integer|a == y -> true boolean"},
		{"properties", `{"a":{"regex:^x$":"${1}"}}`, "a =~ ^x$ -> ${1} auto"},
		{"yaml", `{"listeners[0].host":"0.0.0.0","list[].a":"v","[0]":"v","m[1][2]":"v","a\\[0\\]":"v"}`,
			`listeners[0].host -> 0.0.0.0 auto|list[].a -> v auto|[0] -> v auto|m[1][2] -> v auto|a\[0\] -> v auto`},
		{"toml", `{"servers.lobby[1].address":"v","\\[a\\].b":"v"}`, `servers.lobby[1].address -> v auto|\[a\].b -> v auto`},
		{"xml", `{"root.server.@port":"{{server.build.default.port}}","root.*.name":"v","ns:a.b-c":"v"}`,
			"root.server.@port -> {{server.container_port}} auto|root.*.name -> v auto|ns:a.b-c -> v auto"},
	} {
		res := withFiles(t, fmt.Sprintf(`{"f":{"parser":%q,"find":%s}}`, c.parser, c.find))
		var got []string
		for _, e := range def(t, res).ConfigFiles[0].Edits {
			got = append(got, edit(e))
		}
		if s := strings.Join(got, "|"); s != c.want || res.ErrorCount != 0 || hasIssue(res, "warning", "edit_unsupported", "", "") {
			t.Errorf("%s %s:\n got %s\nwant %s\n%s", c.parser, c.find, s, c.want, dump(res))
		}
	}
}

// Keys that no node accepts are left out with a warning, so that the egg can
// still run.
//
// Task: TASK-0566 AC-02
func TestConfigEditsNoNodeAccepts(t *testing.T) {
	for parser, keys := range map[string][]string{
		"json": {"a..b", `a\b`, "a[10000]", strings.Repeat("a.", 64) + "a"},
		"yaml": {"a.<<.b", "<<[0]"},
		"toml": {"a.*", "a[]", "[0].a"},
		"xml":  {"a[0]", "@id", "a.@id.b", "a.1b", "a b", "/root/a"},
	} {
		for _, key := range keys {
			k, err := json.Marshal(key)
			if err != nil {
				t.Fatal(err)
			}
			res := withFiles(t, fmt.Sprintf(`{"f":{"parser":%q,"find":{%s:"v","ok.k":"v"}}}`, parser, k))
			d := def(t, res)
			if len(d.ConfigFiles[0].Edits) != 1 || !hasIssue(res, "warning", "edit_unsupported", "", "") || res.ErrorCount != 0 {
				t.Errorf("%s %q: %+v\n%s", parser, key, d.ConfigFiles[0].Edits, dump(res))
			}
		}
	}
}

// Upstream searches with a pattern as a value, which Halvo has no form for.
//
// Task: TASK-0566 AC-02
func TestPatternIsNoValue(t *testing.T) {
	res := withFiles(t, `{"f":{"parser":"yaml","find":{"a":{"x":"regex:y","y":"z"},"b":"regex:y"}}}`)
	if e := def(t, res).ConfigFiles[0].Edits; len(e) != 1 || edit(e[0]) != "a == y -> z auto" {
		t.Errorf("%+v\n%s", e, dump(res))
	}
	expectIssue(t, res, "warning", "edit_unsupported", "/config/files/f/find/a/x", "")
	expectIssue(t, res, "warning", "edit_unsupported", "/config/files/f/find/b", "")
}

// A placeholder in a file name makes it a template. A name that reads an
// undeclared variable, and a second file of the same name, are left out.
//
// Task: TASK-0566 AC-02
func TestConfigFileNamesTranslate(t *testing.T) {
	const find = `{"parser":"yaml","find":{"a":"v"}}`
	res := withFiles(t, `{"worlds/{{ SERVER_JARFILE }}/x.yml":`+find+`,"{{server.build.env.world}}.yml":`+find+`,"plain.yml":`+find+`,
		"worlds/{{env.SERVER_JARFILE}}/x.yml":`+find+`,"{{NOPE}}.yml":`+find+`,"{{SERVER_JARFILE.yml":`+find+`,"{{var.SERVER_JARFILE}}.yml":`+find+`}`)
	var got []string
	for _, f := range def(t, res).ConfigFiles {
		got = append(got, fmt.Sprint(f.Path, " ", f.PathTemplate))
	}
	if s := strings.Join(got, "|"); s != "worlds/{{var.SERVER_JARFILE}}/x.yml true|{{var.WORLD}}.yml true|plain.yml false" || res.ErrorCount != 0 {
		t.Errorf("files %s\n%s", s, dump(res))
	}
	expectIssue(t, res, "info", "placeholder_rewritten", "/config/files/worlds~1{{ SERVER_JARFILE }}~1x.yml", "/config_files/0/path")
	expectIssue(t, res, "warning", "duplicate", "/config/files/worlds~1{{env.SERVER_JARFILE}}~1x.yml", "")
	expectIssue(t, res, "warning", "path_invalid", "/config/files/{{NOPE}}.yml", "")
	expectIssue(t, res, "warning", "path_invalid", "/config/files/{{SERVER_JARFILE.yml", "")
	// The source has its own names; Halvo's mean nothing there.
	expectIssue(t, res, "warning", "path_invalid", "/config/files/{{var.SERVER_JARFILE}}.yml", "")
	// "my world" has a blank, which no node takes in a file name.
	expectIssue(t, res, "warning", "path_invalid", "/config/files/{{server.build.env.world}}.yml", "/config_files/1/path")
	if hasIssue(res, "warning", "path_invalid", "", "/config_files/0/path") {
		t.Errorf("a default that fits is reported:\n%s", dump(res))
	}
}

// The deadline ends the import between two costly patterns (S-07).
//
// Task: TASK-0566 AC-02
func TestPatternsStayWithinBudget(t *testing.T) {
	conditions := map[string]string{}
	for i := range 40 {
		conditions[fmt.Sprintf("regex:%s%d", strings.Repeat(`\PL`, 300), i)] = "v"
	}
	find, err := json.Marshal(map[string]any{"f": map[string]any{"parser": "yaml", "find": map[string]any{"k": conditions}}})
	if err != nil {
		t.Fatal(err)
	}
	data := source(t, func(m map[string]any) { obj(m, "config")["files"] = string(find) })
	reads := func(limit int) (n int, err error) {
		start := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
		_, err = importer.Import(data, importer.Options{Now: func() time.Time {
			if n++; n > limit {
				return start.Add(time.Hour)
			}
			return start
		}})
		return n, err
	}
	all, err := reads(1 << 20)
	if err != nil || all < len(conditions) {
		t.Fatalf("%d clock reads for %d patterns (%v)", all, len(conditions), err)
	}
	var se *importer.SourceError
	if n, err := reads(all - len(conditions)/2); !errors.As(err, &se) || n >= all {
		t.Errorf("the patterns pass the deadline: %d reads, %v", n, err)
	}
}

// An ini key that no node takes is left out with a warning.
//
// Task: TASK-0566 AC-02
func TestINIKeysThatNoNodeTakes(t *testing.T) {
	res := withFiles(t, `{"x.ini":{"parser":"ini","find":{"a.b.c":"1","server.*":"1","server.a=b":"1","/Script/Engine.GameSession.MaxPlayers":"1","/Script/Engine\\.GameSession.MaxPlayers":"2","server.a[0]":"3"}}}`)
	var keys []string
	for _, e := range def(t, res).ConfigFiles[0].Edits {
		keys = append(keys, e.Key)
	}
	if want := []string{`/Script/Engine\.GameSession.MaxPlayers`, "server.a[0]"}; !slices.Equal(keys, want) || res.ErrorCount != 0 {
		t.Errorf("keys %q, want %q\n%s", keys, want, dump(res))
	}
	for _, p := range []string{"a.b.c", "server.*", "server.a=b", "~1Script~1Engine.GameSession.MaxPlayers"} {
		expectIssue(t, res, "warning", "edit_unsupported", "/config/files/x.ini/find/"+p, "")
	}
}

// The report names the files in which a pattern starts to work.
//
// Task: TASK-0566 AC-02
func TestNewPatternConditionsAreReported(t *testing.T) {
	const find = `","find":{"a":{"regex:^x":"1","y":"2"}}}`
	for parser, want := range map[string]bool{"properties": true, "ini": true, "file": true, "xml": true, "json": false, "yaml": false, "toml": false} {
		res := withFiles(t, `{"f":{"parser":"`+parser+find+`}`)
		if got := hasIssue(res, "info", "edit_unsupported", "/config/files/f/find", "/config_files/0/edits"); got != want || res.ErrorCount != 0 || hasIssue(res, "warning", "edit_unsupported", "", "") {
			t.Errorf("%s: reported %v, want %v\n%s", parser, got, want, dump(res))
		}
	}
	res := withFiles(t, `{"f":{"parser":"ini","find":{"a":{"y":"2"}}}}`)
	if hasIssue(res, "info", "edit_unsupported", "", "") {
		t.Errorf("a literal condition is reported:\n%s", dump(res))
	}
}

// Every pattern of a source counts, and those beyond the bound of an egg are
// left out. Neither this nor the refusal of a native egg reads the clock: the
// result is the same on every machine (S-07).
//
// Task: TASK-0566 AC-02
func TestCostlyPatternsTogether(t *testing.T) {
	costly := func(i int) string { return fmt.Sprintf(`(?i)[%s%d]`, strings.Repeat(`\pL`, 220), i) }
	conditions := map[string]string{}
	for i := range 10 {
		conditions["regex:"+costly(i)] = "v"
	}
	find, err := json.Marshal(map[string]any{"f": map[string]any{"parser": "yaml", "find": map[string]any{"k": conditions}}})
	if err != nil {
		t.Fatal(err)
	}
	started, err := json.Marshal(map[string]any{"done": []string{"regex:" + costly(10), "Done"}})
	if err != nil {
		t.Fatal(err)
	}
	res := run(t, source(t, func(m map[string]any) {
		obj(m, "config")["files"], obj(m, "config")["startup"] = string(find), string(started)
	}))
	d := def(t, res)
	if len(d.Started.Regexes)+len(d.ConfigFiles[0].Edits) != 4 || res.ErrorCount != 0 || res.WarningCount != 7 {
		t.Errorf("%d started patterns, %d conditions\n%s", len(d.Started.Regexes), len(d.ConfigFiles[0].Edits), dump(res))
	}

	native := d.Clone()
	for i := range 80 {
		p := costly(i)
		native.ConfigFiles[0].Edits = append(native.ConfigFiles[0].Edits, format.ConfigEdit{Key: "k", Value: "v", Type: "auto", WhenCurrentMatches: &p})
	}
	data, err := format.Canonical(native)
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	res, err = importer.Import(data, importer.Options{Now: func() time.Time { reads++; return now }})
	if err != nil || res.ErrorCount == 0 {
		t.Fatalf("a native egg beyond the bound: %v\n%s", err, dump(res))
	}
	small, err := format.Canonical(d)
	if err != nil {
		t.Fatal(err)
	}
	before := reads
	if res, err = importer.Import(small, importer.Options{Now: func() time.Time { reads++; return now }}); err != nil || res.ErrorCount != 0 {
		t.Errorf("a native egg within the bound: %v\n%s", err, dump(res))
	}
	if reads-before > 5 {
		t.Errorf("%d clock reads", reads-before)
	}
}
