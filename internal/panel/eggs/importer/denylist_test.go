package importer_test

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

func denylistSource(t *testing.T, marker, raw string, yaml bool) []byte {
	t.Helper()
	data := source(t, func(m map[string]any) {
		obj(m, "meta")["version"] = marker
		if marker == importer.FormatPTDLv1 {
			m["image"] = "ghcr.io/pterodactyl/yolks:java_21"
		}
		if marker == importer.FormatPLCNv3 {
			m["startup_commands"] = map[string]any{"Default": m["startup"]}
			delete(m, "startup")
		}
	})
	src := strings.Replace(string(data), `"file_denylist":[]`, `"file_denylist":`+raw, 1)
	if yaml {
		// A YAML comment selects the YAML parser; the JSON flow map is valid YAML.
		src = "# YAML source\n" + src
	}
	return []byte(src)
}

func denylistIssues(res importer.Result) []importer.Issue {
	return slices.DeleteFunc(slices.Clone(res.Issues), func(i importer.Issue) bool {
		return !strings.HasPrefix(deref(i.SourcePointer), "/file_denylist")
	})
}

// AC: SPEC-0002 AC-08
// Task: TASK-0416 AC-1
// Task: TASK-0416 AC-5
func TestDenylistNumericObject(t *testing.T) {
	for _, marker := range []string{importer.FormatPTDLv1, importer.FormatPTDLv2, importer.FormatPLCNv1, importer.FormatPLCNv2, importer.FormatPLCNv3} {
		for _, yaml := range []bool{false, true} {
			t.Run(marker+"/yaml="+strconv.FormatBool(yaml), func(t *testing.T) {
				res := run(t, denylistSource(t, marker, `{"10":"c","0":"a","2":"b"}`, yaml))
				if got := def(t, res).FileDenylist; !slices.Equal(got, []string{"a", "b", "c"}) {
					t.Errorf("denylist = %v, want [a b c]", got)
				}
				issues := denylistIssues(res)
				if len(issues) != 1 || issues[0].Severity != importer.SeverityInfo || issues[0].Code != importer.CodeFieldIgnored ||
					deref(issues[0].SourcePointer) != "/file_denylist" || deref(issues[0].TargetPointer) != "/file_denylist" || issues[0].Detail == "" {
					t.Errorf("want exactly one conversion info issue: %+v", issues)
				}
				if res.ErrorCount != 0 || res.WarningCount != 0 {
					t.Errorf("unexpected issues: %s", dump(res))
				}
				if errs := format.Validate(def(t, res)); len(errs) != 0 {
					t.Errorf("converted definition is invalid: %v", errs)
				}
			})
		}
	}
}

// AC: SPEC-0002 AC-08
// Task: TASK-0416 AC-1
// Task: TASK-0416 AC-5
func TestDenylistObjectBoundaries(t *testing.T) {
	maxInt := strconv.Itoa(int(^uint(0) >> 1))
	for _, raw := range []string{`{}`, `{"` + maxInt + `":"last","0":"first"}`} {
		res := run(t, denylistSource(t, importer.FormatPTDLv2, raw, false))
		want := []string{}
		if raw != `{}` {
			want = []string{"first", "last"}
		}
		if !slices.Equal(def(t, res).FileDenylist, want) {
			t.Errorf("%s: got %v, want %v", raw, def(t, res).FileDenylist, want)
		}
		if raw == `{}` {
			if issues := denylistIssues(res); len(issues) != 0 {
				t.Errorf("empty object should be silent: %+v", issues)
			}
		} else {
			expectIssue(t, res, "info", "field_ignored", "/file_denylist", "/file_denylist")
		}
	}
	// Unquoted block-style YAML integer keys retain their source spelling.
	res := run(t, []byte("meta: {version: PTDL_v2}\nfile_denylist:\n  10: c\n  0: a\n  2: b\n"))
	if !slices.Equal(def(t, res).FileDenylist, []string{"a", "b", "c"}) {
		t.Errorf("YAML integer keys: %v", def(t, res).FileDenylist)
	}
}

// AC: SPEC-0002 AC-08
// Task: TASK-0416 AC-2
func TestDenylistObjectEntryChecks(t *testing.T) {
	values := []any{"ok.txt", "", strings.Repeat("x", format.MaxDenylistBytes+1), "a\x01b", 5, nil, "last.txt"}
	array, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	object := map[string]any{}
	for i, value := range values {
		object[strconv.Itoa(i*2)] = value
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	for _, yaml := range []bool{false, true} {
		got := run(t, denylistSource(t, importer.FormatPLCNv1, string(encoded), yaml))
		want := run(t, denylistSource(t, importer.FormatPLCNv1, string(array), yaml))
		if !slices.Equal(def(t, got).FileDenylist, []string{"ok.txt", "last.txt"}) ||
			!slices.Equal(def(t, got).FileDenylist, def(t, want).FileDenylist) {
			t.Fatalf("entry checks differ: %v / %v", def(t, got).FileDenylist, def(t, want).FileDenylist)
		}
		for i := 1; i < len(values)-1; i++ {
			expectIssue(t, got, "warning", "field_invalid", "/file_denylist/"+strconv.Itoa(i*2), "")
			expectIssue(t, want, "warning", "field_invalid", "/file_denylist/"+strconv.Itoa(i), "")
		}
		if got.WarningCount != want.WarningCount || len(denylistIssues(got)) != len(denylistIssues(want))+1 {
			t.Errorf("object checks differ from array checks: %s / %s", dump(got), dump(want))
		}
	}
}

// AC: SPEC-0002 AC-08
// Task: TASK-0416 AC-3
func TestDenylistObjectLimit(t *testing.T) {
	for _, count := range []int{format.MaxDenylist, format.MaxDenylist + 1} {
		object := map[string]string{}
		want := make([]string, format.MaxDenylist)
		for i := range count {
			value := "file" + strconv.Itoa(i)
			object[strconv.Itoa(i*2)] = value
			if i < len(want) {
				want[i] = value
			}
		}
		encoded, err := json.Marshal(object)
		if err != nil {
			t.Fatal(err)
		}
		res := run(t, denylistSource(t, importer.FormatPTDLv2, string(encoded), false))
		if !slices.Equal(def(t, res).FileDenylist, want) {
			t.Errorf("%d entries: denylist = %v, want %v", count, def(t, res).FileDenylist, want)
		}
		if count > format.MaxDenylist {
			expectIssue(t, res, "warning", "limit_exceeded", "/file_denylist/256", "/file_denylist")
		} else if res.WarningCount != 0 {
			t.Errorf("128 entries should fit: %s", dump(res))
		}
	}
}

// AC: SPEC-0002 AC-08
// Task: TASK-0416 AC-4
func TestDenylistNoncanonicalObject(t *testing.T) {
	for _, key := range []string{"name", "+1", "-1", "01", "00", "1.0", "1e2", " 1", "١", "9223372036854775808"} {
		for _, yaml := range []bool{false, true} {
			t.Run(key+"/yaml="+strconv.FormatBool(yaml), func(t *testing.T) {
				res := run(t, denylistSource(t, importer.FormatPTDLv2, `{"0":"keep.txt","`+key+`":"bad.txt"}`, yaml))
				if len(def(t, res).FileDenylist) != 0 {
					t.Error("noncanonical object was partly retained")
				}
				issues := denylistIssues(res)
				if len(issues) != 1 || issues[0].Severity != "warning" || issues[0].Code != "field_invalid" || deref(issues[0].SourcePointer) != "/file_denylist" {
					t.Errorf("want one field_invalid warning: %+v", issues)
				}
			})
		}
	}
}

// AC: SPEC-0002 AC-07
// Task: TASK-0416 AC-4
func TestDenylistDuplicateKeysRejected(t *testing.T) {
	for _, yaml := range []bool{false, true} {
		rejectWith(t, denylistSource(t, importer.FormatPLCNv1, `{"0":"a","0":"b"}`, yaml), "Duplicate keys are not allowed.")
	}
	rejectWith(t, denylistSource(t, importer.FormatPLCNv1, `{"0": "a", 0: "b"}`, true), "Duplicate keys are not allowed.")
	rejectWith(t, []byte("meta: {version: PLCN_v1}\nfile_denylist:\n  0: a\n  \"0\": b\n"), "Duplicate keys are not allowed.")
}

// AC: SPEC-0002 AC-07
// Task: TASK-0416 AC-1
func TestNativeDenylistRemainsArrayOnly(t *testing.T) {
	native, err := format.Canonical(format.TestServer())
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(string(native), `"file_denylist":[]`, `"file_denylist":{"0":"a"}`, 1)
	res := run(t, []byte(src))
	if res.Definition != nil {
		t.Fatal("native object denylist produced a definition")
	}
	expectIssue(t, res, "error", "field_invalid", "/file_denylist", "/file_denylist")
}

// AC: SPEC-0002 AC-08
// Task: TASK-0416 AC-1
func TestDenylistConversionIsFieldSpecific(t *testing.T) {
	res := run(t, source(t, func(m map[string]any) {
		m["variables"] = map[string]any{"0": variable(m, 0)}
	}))
	expectIssue(t, res, "error", "field_invalid", "/variables", "")
	if len(def(t, res).Variables) != 0 {
		t.Error("numeric variable object was converted")
	}
}
