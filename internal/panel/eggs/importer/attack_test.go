package importer_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

type attackExpect struct {
	Reject string `json:"reject"`
	Issue  *struct {
		Severity string `json:"severity"`
		Code     string `json:"code"`
		Target   string `json:"target"`
		Source   string `json:"source"`
	} `json:"issue"`
	LiteralDefault *string  `json:"literal_default"`
	LiteralEdit    *string  `json:"literal_edit"`
	Patterns       []string `json:"patterns"`
	StopSignal     string   `json:"stop_signal"`
	// ShellLine is the one startup template of an egg imported in shell mode.
	ShellLine string `json:"shell_line"`
}

// AC-11: every case of the attack corpus gets its expected rejection or
// issue; placeholders in defaults and edit values survive unevaluated. Shell
// syntax in a startup line is neither split nor evaluated: the egg shows shell
// mode and its line as the source has it (D67).
// AC: SPEC-0002 AC-11
// Task: TASK-0564 AC-01
func TestAttackCorpus(t *testing.T) {
	data, err := os.ReadFile("testdata/attack/expect.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases map[string]attackExpect
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob("testdata/attack/*")
	for _, f := range files {
		if base := filepath.Base(f); base != "expect.json" {
			if _, ok := cases[base]; !ok {
				t.Errorf("%s has no expected outcome", base)
			}
		}
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			src, err := os.ReadFile(filepath.Join("testdata/attack", name)) //nolint:gosec // names from the committed manifest
			if err != nil {
				t.Fatal(err)
			}
			markers := []string{"original"}
			if strings.Contains(string(src), importer.FormatPTDLv2) {
				markers = append(markers, importer.FormatPLCNv1, importer.FormatPLCNv2)
			}
			for _, marker := range markers {
				t.Run(marker, func(t *testing.T) {
					data := src
					if marker != "original" {
						// The markers have equal lengths, preserving size-limit attacks.
						data = []byte(strings.ReplaceAll(string(src), importer.FormatPTDLv2, marker))
					}
					start := time.Now()
					res, err := importer.Import(data, importer.Options{})
					if elapsed := time.Since(start); elapsed > 2*time.Second {
						t.Errorf("took %v", elapsed)
					}
					if want.Reject != "" {
						var se *importer.SourceError
						if !errors.As(err, &se) || !strings.Contains(se.Detail, want.Reject) {
							t.Fatalf("got %v, want egg_source_invalid with %q", err, want.Reject)
						}
						if strings.Contains(se.Detail, "lol") || len(se.Detail) > 200 {
							t.Errorf("detail quotes source text: %q", se.Detail)
						}
						return
					}
					if err != nil {
						t.Fatalf("rejected: %v", err)
					}
					d := res.Definition
					switch {
					case want.Issue != nil:
						expectIssue(t, res, want.Issue.Severity, want.Issue.Code, want.Issue.Source, want.Issue.Target)
					case want.LiteralDefault != nil:
						if d.Variables[0].Default != *want.LiteralDefault || res.ErrorCount != 0 {
							t.Errorf("default %q, errors %d\n%s", d.Variables[0].Default, res.ErrorCount, dump(res))
						}
					case want.LiteralEdit != nil:
						if d.ConfigFiles[0].Edits[0].Value != *want.LiteralEdit || res.ErrorCount != 0 {
							t.Errorf("edit value %q\n%s", d.ConfigFiles[0].Edits[0].Value, dump(res))
						}
					case want.Patterns != nil:
						if !slices.Equal(d.Variables[0].Rules.Patterns, want.Patterns) {
							t.Errorf("patterns %q", d.Variables[0].Rules.Patterns)
						}
					case want.StopSignal != "":
						if deref(d.Stop.Signal) != want.StopSignal || res.ErrorCount != 0 || res.WarningCount != 0 {
							t.Errorf("stop %+v\n%s", d.Stop, dump(res))
						}
					default:
						t.Fatal("case without expectation")
					}
					if shell := want.ShellLine != ""; d != nil && res.ErrorCount == 0 && d.Shell() != shell {
						t.Errorf("shell mode %v, want %v", d.Shell(), shell)
					} else if shell && (res.ErrorCount > 0 || !slices.Equal(d.Startup[0].Argv, []string{want.ShellLine})) {
						t.Errorf("startup %q, want the source line %q\n%s", d.Startup[0].Argv, want.ShellLine, dump(res))
					}
					// S3: without error issues the definition passes the validator.
					if res.ErrorCount == 0 && d != nil && len(format.Validate(*d)) > 0 {
						t.Errorf("clean import fails validation: %v", format.Validate(*d))
					}
				})
			}
		})
	}
}

func rejectWith(t *testing.T, src []byte, detail string) {
	t.Helper()
	_, err := importer.Import(src, importer.Options{})
	var se *importer.SourceError
	if !errors.As(err, &se) || !strings.Contains(se.Detail, detail) {
		t.Fatalf("got %v, want egg_source_invalid with %q", err, detail)
	}
}

func accept(t *testing.T, src []byte) importer.Result {
	t.Helper()
	res, err := importer.Import(src, importer.Options{})
	if err != nil {
		t.Fatalf("rejected at the boundary: %v", err)
	}
	return res
}

// AC-09: every import parsing limit is accepted at the boundary and rejected
// at boundary + 1 (the + 1 cases are files of the attack corpus too).
// AC: SPEC-0002 AC-09
func TestAttackLimits(t *testing.T) {
	// Source size.
	padded := func(n int) []byte {
		b := source(t, func(m map[string]any) { m["_comment"] = "" })
		return []byte(strings.Replace(string(b), `"_comment":""`, `"_comment":"`+strings.Repeat("x", n-len(b))+`"`, 1))
	}
	if b := padded(2 << 20); len(b) != 2<<20 {
		t.Fatalf("padding: %d", len(b))
	}
	accept(t, padded(2<<20))
	rejectWith(t, padded(2<<20+1), "larger than 2 MiB")
	// Depth: the deepest node of root(1) → x(2) → k arrays → 0 is k + 2.
	nest := func(k int) []byte {
		return []byte(`{"meta":{"version":"PTDL_v2"},"x":` + strings.Repeat("[", k) + "0" + strings.Repeat("]", k) + "}")
	}
	accept(t, nest(30))
	rejectWith(t, nest(31), "nested deeper than 32")
	yamlNest := func(k int) []byte {
		return []byte("meta: {version: PTDL_v2}\nx: " + strings.Repeat("[", k) + "0" + strings.Repeat("]", k) + "\n")
	}
	accept(t, yamlNest(30))
	rejectWith(t, yamlNest(31), "nested deeper than 32")
	// Nodes: root, meta, version, x and n elements.
	nodes := func(n int) []byte {
		return []byte(`{"meta":{"version":"PTDL_v2"},"x":[` + strings.TrimSuffix(strings.Repeat("0,", n), ",") + "]}")
	}
	accept(t, nodes(19999-4)) // below the limit of 20 000 before lists of 256 values
	accept(t, nodes(25000-4))
	rejectWith(t, nodes(25000-3), "more than 25000 nodes")
	// Embedded JSON strings: ≤ 256 KiB, depth cumulative (the string sits at
	// depth 3: root, config, files).
	embedded := func(s string) []byte {
		return source(t, func(m map[string]any) { obj(m, "config")["files"] = s })
	}
	fill := func(n int) string { return `{"a":"` + strings.Repeat("x", n-8) + `"}` }
	if len(fill(256<<10)) != 256<<10 {
		t.Fatal("fill")
	}
	accept(t, embedded(fill(256<<10)))
	rejectWith(t, embedded(fill(256<<10+1)), "larger than 256 KiB")
	embNest := func(k int) string { return `{"a":` + strings.Repeat("[", k) + "0" + strings.Repeat("]", k) + "}" }
	accept(t, embedded(embNest(28)))
	rejectWith(t, embedded(embNest(29)), "nested deeper than 32")
	// Integers.
	ints := func(s string) []byte { return []byte(`{"meta":{"version":"PTDL_v2"},"x":` + s + "}") }
	accept(t, ints("9007199254740991"))
	accept(t, ints("-9007199254740991"))
	rejectWith(t, ints("9007199254740992"), "outside ±(2^53 − 1)")
	rejectWith(t, ints("-9007199254740992"), "outside ±(2^53 − 1)")
	rejectWith(t, ints("1e300"), "outside ±(2^53 − 1)")
	rejectWith(t, []byte("meta: {version: PTDL_v2}\nx: 9007199254740992\n"), "outside ±(2^53 − 1)")
	// Laravel rules: ≤ 64 per variable, each ≤ 2 KiB; in: ≤ 256 values.
	rules := func(r any) []byte { return source(t, func(m map[string]any) { variable(m, 0)["rules"] = r }) }
	accept(t, rules(strings.TrimSuffix(strings.Repeat("string|", 64), "|")))
	rejectWith(t, rules(strings.TrimSuffix(strings.Repeat("string|", 65), "|")), "more than 64 rules")
	long := func(n int) string { return "regex:/" + strings.Repeat("a", n-8) + "/" }
	if len(long(2048)) != 2048 {
		t.Fatal("long")
	}
	accept(t, rules([]any{"required", long(2048)}))
	rejectWith(t, rules([]any{"required", long(2049)}), "longer than 2 KiB")
	in := func(n int) string {
		v := make([]string, n)
		for i := range v {
			v[i] = strconv.Itoa(i)
		}
		return "in:" + strings.Join(v, ",")
	}
	accept(t, rules(in(256)))
	rejectWith(t, rules(in(257)), "more than 256 values")
	// Issues: ≤ 500, then issues_truncated; the counts are complete.
	many := source(t, func(m map[string]any) {
		var f []any
		for range 600 {
			f = append(f, "unknown")
		}
		m["features"] = f
	})
	res := accept(t, many)
	if len(res.Issues) != 500 || !res.Truncated || res.WarningCount != 600 {
		t.Fatalf("issues %d truncated %v warnings %d", len(res.Issues), res.Truncated, res.WarningCount)
	}
	baseIssues := len(accept(t, source(t, nil)).Issues)
	exact := accept(t, source(t, func(m map[string]any) {
		var f []any
		for range 500 - baseIssues {
			f = append(f, "unknown")
		}
		m["features"] = f
	}))
	if len(exact.Issues) != 500 || exact.Truncated {
		t.Fatalf("500 issues: %d truncated %v", len(exact.Issues), exact.Truncated)
	}
	for _, i := range res.Issues {
		if len(i.Detail) > importer.MaxDetailBytes {
			t.Fatalf("detail over 512 bytes")
		}
	}
}

// AC-09: the 2 s deadline is checked inside the loops (injected clock).
// AC: SPEC-0002 AC-09
func TestAttackDeadline(t *testing.T) {
	start := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	calls := 0
	now := func() time.Time {
		calls++
		if calls == 1 {
			return start
		}
		return start.Add(2 * time.Second)
	}
	big := []byte(`{"meta":{"version":"PTDL_v2"},"x":[` + strings.TrimSuffix(strings.Repeat("0,", 5000), ",") + "]}")
	_, err := importer.Import(big, importer.Options{Now: now})
	var se *importer.SourceError
	if !errors.As(err, &se) || !strings.Contains(se.Detail, "2 s") {
		t.Fatalf("deadline not enforced: %v", err)
	}
	if calls > 200 {
		t.Fatalf("parsing went on after the deadline: %d clock reads", calls)
	}
	// Just before the deadline everything passes.
	ok := func() time.Time { return start.Add(time.Second) }
	if _, err := importer.Import(source(t, nil), importer.Options{Now: ok}); err != nil {
		t.Fatal(err)
	}
}

// AC-09: hostile documents are rejected within 100 ms.
// AC: SPEC-0002 AC-09
func TestAttackFastRejection(t *testing.T) {
	cases := map[string]string{
		"billion laughs":            "yaml-billion-laughs.yaml",
		"10 000 nested arrays JSON": "nested-10000-arrays.json",
		"10 000 nested arrays YAML": "nested-10000-arrays.yaml",
		"1 MiB nested embedded":     "nested-embedded-1mib.json",
	}
	for name, file := range cases {
		src, err := os.ReadFile(filepath.Join("testdata/attack", file)) //nolint:gosec // fixed testdata names
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = importer.Import(src, importer.Options{})
		elapsed := time.Since(start)
		var se *importer.SourceError
		if !errors.As(err, &se) {
			t.Errorf("%s: accepted", name)
		}
		if elapsed > raceFactor*100*time.Millisecond {
			t.Errorf("%s: rejected after %v, want < 100 ms", name, elapsed)
		}
	}
}

// TASK-0017 review, should-fix 1: YAML numbers obey the same limits as
// JSON numbers, also in floating-point notation and in ignored fields.
func TestNumberLimitsAcrossEncodings(t *testing.T) {
	cases := []struct {
		value string
		ok    bool
	}{
		{"9007199254740991", true},
		{"-9007199254740991", true},
		{"9007199254740991.0", true},
		{"9.007199254740991e15", true},
		{"1.5", true},
		{"1e3", true},
		{"9007199254740992", false},
		{"9007199254740992.0", false},
		{"1.0e+30", false},
		{"-1.0e+30", false},
		{"1e300", false},
	}
	for _, c := range cases {
		for enc, src := range map[string]string{
			"json": `{"meta":{"version":"PLCN_v3"},"x":` + c.value + `}`,
			"yaml": "meta: {version: PLCN_v3}\nx: " + c.value + "\n",
		} {
			_, err := importer.Import([]byte(src), importer.Options{})
			var se *importer.SourceError
			if rejected := errors.As(err, &se); rejected == c.ok {
				t.Errorf("%s %s: %v, want ok=%v", enc, c.value, err, c.ok)
			}
		}
	}
	for _, special := range []string{".inf", "-.Inf", "+.INF", ".nan", ".NaN"} {
		if _, err := importer.Import([]byte("meta: {version: PLCN_v3}\nx: "+special+"\n"), importer.Options{}); err == nil {
			t.Errorf("YAML %s accepted", special)
		}
	}
}

// TASK-0017 review, should-fix 2: the same native source gives the same
// issues in the same order (unknown members are reported sorted).
func TestNativeImportDeterministic(t *testing.T) {
	native, _ := format.Canonical(format.TestServer())
	src := strings.Replace(string(native), `"tags":[]`, `"tags":[],"bad_c":1,"bad_a":2,"bad_b":3`, 1)
	var first []string
	for i := range 50 {
		res, err := importer.Import([]byte(src), importer.Options{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, is := range res.Issues {
			got = append(got, deref(is.SourcePointer))
		}
		if i == 0 {
			first = got
			if !slices.Equal(got, []string{"/bad_a", "/bad_b", "/bad_c"}) {
				t.Fatalf("issues %v, want sorted unknown members", got)
			}
			continue
		}
		if !slices.Equal(got, first) {
			t.Fatalf("run %d: %v, first %v", i, got, first)
		}
	}
}

// GA-02 (TASK-0231): the JSON reader is strictjson; a lone surrogate escape
// is invalid instead of decoding to U+FFFD, in the source and in an
// embedded JSON string alike.
func TestLoneSurrogateRejected(t *testing.T) {
	rejectWith(t, []byte(`{"meta":{"version":"PTDL_v2"},"x":"\ud800"}`), "not valid JSON")
	rejectWith(t, []byte(`{"meta":{"version":"PTDL_v2"},"\udfff":1}`), "not valid JSON")
	rejectWith(t, source(t, func(m map[string]any) { obj(m, "config")["files"] = `{"a":"\ud800"}` }), "not valid JSON")
	rejectWith(t, []byte(`{"meta":{"version":"PTDL_v2"},"x":1,"\u0078":2}`), "Duplicate keys")
}
