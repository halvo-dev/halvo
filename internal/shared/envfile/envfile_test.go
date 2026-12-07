package envfile

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestParseAccepts(t *testing.T) {
	data := "# comment\n\n  # indented comment\nHALVOD_LISTEN=:8443\r\nHALVOD_A=\"two words\"\nHALVOD_B='x=y#z'\nHALVOD_EMPTY=\nHALVOD_Q=\"\"\n"
	got, err := Parse([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{{"HALVOD_LISTEN", ":8443", 4}, {"HALVOD_A", "two words", 5}, {"HALVOD_B", "x=y#z", 6}, {"HALVOD_EMPTY", "", 7}, {"HALVOD_Q", "", 8}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestParseLimits(t *testing.T) {
	var many strings.Builder
	for i := range MaxKeys {
		fmt.Fprintf(&many, "K%d=v\n", i)
	}
	if _, err := Parse([]byte(many.String())); err != nil {
		t.Fatalf("%d keys must pass: %v", MaxKeys, err)
	}
	if _, err := Parse([]byte("A=" + strings.Repeat("v", MaxValueBytes))); err != nil {
		t.Fatalf("a value of MaxValueBytes must pass: %v", err)
	}
	if _, err := Parse([]byte("A=\"" + strings.Repeat("v", MaxValueBytes) + "\"")); err != nil {
		t.Fatalf("a quoted value of MaxValueBytes must pass: %v", err)
	}
	if _, err := Parse([]byte(strings.Repeat("#", MaxBytes))); err != nil {
		t.Fatalf("MaxBytes must pass: %v", err)
	}
}

func TestParseRefuses(t *testing.T) {
	var tooMany strings.Builder
	for i := range MaxKeys + 1 {
		fmt.Fprintf(&tooMany, "K%d=v\n", i)
	}
	for name, tc := range map[string]struct {
		data, key, reason string
	}{
		"oversize":            {strings.Repeat("#", MaxBytes+1), "", "larger than"},
		"too many keys":       {tooMany.String(), fmt.Sprintf("K%d", MaxKeys), "more than 64 keys"},
		"duplicate":           {"A=1\nB=2\nA=3\n", "A", "duplicate key"},
		"value too long":      {"LONG=" + strings.Repeat("v", MaxValueBytes+1), "LONG", "longer than"},
		"quoted too long":     {"LONG='" + strings.Repeat("v", MaxValueBytes+1) + "'", "LONG", "longer than"},
		"no equals":           {"JUSTAKEY\n", "", "not KEY=VALUE"},
		"lower-case key":      {"halvod_x=1\n", "", "not KEY=VALUE"},
		"export":              {"export A=1\n", "", "not KEY=VALUE"},
		"leading space":       {" A=1\n", "", "not KEY=VALUE"},
		"space before equals": {"A =1\n", "", "not KEY=VALUE"},
		"semicolon comment":   {"; comment\n", "", "not KEY=VALUE"},
		"key too long":        {"A" + strings.Repeat("B", 64) + "=1\n", "", "not KEY=VALUE"},
		"expansion":           {"A=${HOME}/x\n", "A", "$ in the value"},
		"bare dollar":         {"A=$HOME\n", "A", "$ in the value"},
		"quoted expansion":    {"A=\"$(id)\"\n", "A", "$ in the value"},
		"single-quoted $":     {"A='$x'\n", "A", "$ in the value"},
		"command":             {"A=`id`\n", "A", "backtick"},
		"escape":              {"A=\"a\\nb\"\n", "A", "backslash"},
		"continuation":        {"A=abc\\\nB=1\n", "A", "backslash"},
		"unterminated":        {"A=\"abc\n", "A", "unterminated quote"},
		"mixed quotes":        {"A=\"abc'\n", "A", "unterminated quote"},
		"lone quote":          {"A=\"\n", "A", "unterminated quote"},
		"two pairs":           {"A=\"a\"\"b\"\n", "A", "quote inside a quoted value"},
		"quote in bare":       {"A=ab\"c\"\n", "A", "quote inside a bare value"},
		"space in bare":       {"A=a b\n", "A", "whitespace in a bare value"},
		"trailing space":      {"A=ab \n", "A", "whitespace in a bare value"},
		"inline comment":      {"A=1 # one\n", "A", "whitespace in a bare value"},
		"control":             {"A=a\x01b\n", "A", "control character"},
		"carriage return":     {"A=a\rb\n", "A", "control character"},
		"nul":                 {"A=a\x00b\n", "", "not UTF-8"},
		"cr in comment":       {"# c\rHALVOD_TOKEN=abc\n", "", "carriage return inside a line"},
		"cr hides duplicate":  {"A=1\n# c\rA=2\n", "", "carriage return inside a line"},
		"cr in blank line":    {"A=1\n  \r  \nB=2\n", "", "carriage return inside a line"},
		"cr before key":       {"\rA=1\n", "", "carriage return inside a line"},
		"cr at eof":           {"A=1\n#000\r", "", "carriage return inside a line"},
		"cr then crlf":        {"A=1\r\r\n", "A", "carriage return inside a line"},
		"control in comment":  {"# a\x0bb\nA=1\n", "", "control character"},
		"del in comment":      {"# a\x7f\n", "", "control character"},
		"c1 in value":         {"A=a\u0085b\n", "A", "control character"},
		"c1 in comment":       {"# \u0085A=1\n", "", "control character"},
		"comment backslash":   {"# continued \\\nA=1\n", "", "comment ends in a backslash"},
		"bom":                 {"\uFEFFA=1\n", "", "byte order mark (save the file as UTF-8 without BOM)"},
		"bom later":           {"A=1\n\uFEFF# x\n", "", "byte order mark inside the file"},
		"invalid utf-8":       {"A=\xff\n", "", "not UTF-8"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.data))
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
			var e *Error
			if !errors.As(err, &e) || e.Key != tc.key || !strings.Contains(e.Reason, tc.reason) {
				t.Fatalf("got %#v, want key %q and reason %q", e, tc.key, tc.reason)
			}
		})
	}
}

// TestErrorNeverShowsValue: a refusal names the key, never the value (S-13).
func TestErrorNeverShowsValue(t *testing.T) {
	for _, data := range []string{"PASSWORD=hunter2 x\n", "PASSWORD='hunter2\n", "PASSWORD=$hunter2\n", "PASSWORD=" + strings.Repeat("hunter2", 1000) + "\n"} {
		_, err := Parse([]byte(data))
		if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "PASSWORD") {
			t.Fatalf("%q: %v", data, err)
		}
	}
}

// systemdModel reads the files Parse accepts the way systemd's
// EnvironmentFile= does (src/basic/env-file.c: lines end at \n or \r,
// comments start with # or ;, whitespace around keys is dropped, one pair
// of quotes is removed); last assignment wins. It is only exact for inputs
// without backslashes, $ and inner quotes, which Parse refuses anyway.
func systemdModel(data string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.FieldsFunc(data, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.TrimLeft(line, " \t")
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = strings.TrimLeft(value, " \t")
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		} else {
			value = strings.TrimRight(value, " \t")
		}
		out[strings.TrimSpace(key)] = value
	}
	return out
}

// TestSystemdModel: on the review M1 inputs the model sees what systemd
// sees, so the differential in FuzzEnvFile would have caught them.
func TestSystemdModel(t *testing.T) {
	if m := systemdModel("# c\rHALVOD_TOKEN=abc\n"); m["HALVOD_TOKEN"] != "abc" {
		t.Fatalf("%v", m)
	}
	if m := systemdModel("A=1\n# c\rA=2\n"); m["A"] != "2" {
		t.Fatalf("%v", m)
	}
	if m := systemdModel("# c\nA='x y'\r\nB=\n"); len(m) != 2 || m["A"] != "x y" || m["B"] != "" {
		t.Fatalf("%v", m)
	}
}

// FuzzEnvFile: Parse never panics, never accepts more than its limits, and
// every accepted value is free of what systemd would interpret (D52, S-07).
// TASK-0138 wires it into task attack.
func FuzzEnvFile(f *testing.F) {
	for _, seed := range []string{"", "A=1\n", "A=\"x y\"\r\nB='z'\n", "# c\nA=\n", "A=${B}\n", "A=1\nA=2\n", strings.Repeat("A", MaxBytes+1), "A=\"\n", "A=\\\n",
		"# c\rHALVOD_TOKEN=abc\n", "A=1\n# c\rA=2\n", "# c \\\nA=1\n", "\uFEFFA=1\n", "A=a\u0085b\n"} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		entries, err := Parse(data)
		if err != nil {
			if entries != nil || !errors.Is(err, ErrInvalid) {
				t.Fatalf("refusal %v returned entries or the wrong error", err)
			}
			return
		}
		if len(data) > MaxBytes || len(entries) > MaxKeys {
			t.Fatal("accepted beyond the limits")
		}
		if strings.Contains(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r") {
			t.Fatal("accepted a CR outside a CRLF line end")
		}
		// Differential: systemd reads the same assignments (review M1).
		model := systemdModel(string(data))
		if len(model) != len(entries) {
			t.Fatalf("systemd sees %d assignments, Parse %d", len(model), len(entries))
		}
		seen := map[string]bool{}
		for _, e := range entries {
			if v, ok := model[e.Key]; !ok || v != e.Value {
				t.Fatalf("systemd reads %s differently", e.Key)
			}
			if seen[e.Key] || !keyPattern.MatchString(e.Key) {
				t.Fatalf("bad key %q", e.Key)
			}
			seen[e.Key] = true
			if len(e.Value) > MaxValueBytes || strings.ContainsAny(e.Value, "$\\`\"'\n\r\x00") {
				t.Fatalf("bad value for %s", e.Key)
			}
		}
	})
}
