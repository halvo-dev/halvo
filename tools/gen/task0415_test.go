package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// task0415CommandHighest is Command's highest field after SPEC-0006 D122
// (TASK-0415) appended write_profile_chunk = 45 and remove_profile_file = 46;
// the earlier specs' "unchanged" assertions pin this value instead of 44.
const task0415CommandHighest protoreflect.FieldNumber = 46

// AC: SPEC-0006 AC-67
// Task: TASK-0415 AC-03
func TestTASK0415NodeLinkProfileCommands(t *testing.T) {
	cmd := (&daemonv1.Command{}).ProtoReflect().Descriptor()
	for number, name := range map[protoreflect.FieldNumber]string{45: "write_profile_chunk", 46: "remove_profile_file"} {
		f := cmd.Fields().ByNumber(number)
		if f == nil || string(f.Name()) != name || f.ContainingOneof() == nil || f.ContainingOneof().Name() != "action" {
			t.Fatalf("Command field %d is not action.%s", number, name)
		}
	}
	for message, fields := range map[string][]string{
		"WriteProfileChunk": {"name", "offset", "data", "total_size", "sha256"},
		"RemoveProfileFile": {"name"},
	} {
		m := daemonv1.File_halvo_daemon_v1_node_link_proto.Messages().ByName(protoreflect.Name(message))
		if m == nil || m.Fields().Len() != len(fields) {
			t.Fatalf("%s shape changed", message)
		}
		for i, name := range fields {
			if f := m.Fields().ByNumber(protoreflect.FieldNumber(i + 1)); f == nil || string(f.Name()) != name {
				t.Errorf("%s field %d is not %s", message, i+1, name)
			}
		}
	}
}

func task0415BackupInputs(t *testing.T, replace map[int][]byte) [7]io.Reader {
	t.Helper()
	files := []string{
		"contracts/backup/recovery-file.v1.schema.json", "contracts/backup/server-description.v1.schema.json",
		"contracts/backup/repository-paths.v1.yaml", "contracts/backup/recovery-kat.v1.json", "contracts/backup/schema-fixtures.v1.json",
		"contracts/backup/panel-profile.v1.schema.json", "contracts/backup/panel-profile-content.v1.schema.json",
	}
	var in [7]io.Reader
	for i, f := range files {
		data := []byte(contractText(t, f))
		if r, ok := replace[i]; ok {
			data = r
		}
		in[i] = bytes.NewReader(data)
	}
	return in
}

// AC: SPEC-0006 AC-63
// Task: TASK-0415 AC-01
// Task: TASK-0415 AC-03
func TestTASK0415BackupContract(t *testing.T) {
	c, err := readBackupContract(task0415BackupInputs(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	src, err := renderBackupGo(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"type PanelProfile struct", "type PanelProfileContent struct", "const PanelProfileSchema", "const PanelProfileContentSchema", `json:"profile_file" yaml:"profile_file"`} {
		if !bytes.Contains(src, []byte(want)) {
			t.Errorf("generated Go lacks %q", want)
		}
	}
	paths := contractText(t, "contracts/backup/repository-paths.v1.yaml")
	fixtures := contractText(t, "contracts/backup/schema-fixtures.v1.json")
	for name, tc := range map[string]struct {
		index int
		data  string
	}{
		// D118: a profile file inside a repository prefix or with a
		// non-canonical name is refused by the generator.
		"profile path inside .halvo-recovery": {2, strings.Replace(paths, "/srv/backups/.halvo-profile/", "/srv/backups/.halvo-recovery/", 1)},
		"profile name with local time":        {2, strings.Replace(paths, "20261202T100000Z.json\"", "20261202T110000Z.json\"", 1)},
		"profile path without instance":       {2, strings.Replace(paths, `"instance_id": "ins_01m834d12we2e8b2v8d8353hcz"`, `"instance_id": "ins_../../x"`, 1)},
		// A rejecting fixture that would be accepted must fail generation.
		"accepted password hash fixture": {4, strings.Replace(fixtures, `"name": "panel-profile-content password hash on a user",
    "schema": "panel-profile-content",
    "valid": false`, `"name": "panel-profile-content password hash on a user",
    "schema": "panel-profile-content",
    "valid": true`, 1)},
		// Every file schema stays closed.
		"open profile schema":     {5, strings.Replace(contractText(t, "contracts/backup/panel-profile.v1.schema.json"), `"additionalProperties": false`, `"additionalProperties": true`, 1)},
		"unbounded content array": {6, strings.Replace(contractText(t, "contracts/backup/panel-profile-content.v1.schema.json"), `"maxItems": 100000,`, ``, 1)},
	} {
		if tc.data == contractText(t, []string{"", "", "contracts/backup/repository-paths.v1.yaml", "", "contracts/backup/schema-fixtures.v1.json", "contracts/backup/panel-profile.v1.schema.json", "contracts/backup/panel-profile-content.v1.schema.json"}[tc.index]) {
			t.Fatalf("%s: replacement did not apply", name)
		}
		if _, err := readBackupContract(task0415BackupInputs(t, map[int][]byte{tc.index: []byte(tc.data)})); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// SPEC-0006 D117 (TASK-0415 review): the generator applies const and enum
// to null as well, before its null shortcut, like JSON Schema does.
func TestTASK0415NullableEnumConformance(t *testing.T) {
	for _, c := range []struct {
		schema, value string
		ok            bool
	}{
		{`{"type":["string","null"],"enum":["a"]}`, `null`, false},
		{`{"type":["string","null"],"enum":["a",null]}`, `null`, true},
		{`{"type":["string","null"],"enum":["a",null]}`, `"a"`, true},
		{`{"type":["string","null"],"enum":["a",null]}`, `"b"`, false},
		{`{"type":["string","null"],"const":"a"}`, `null`, false},
		{`{"type":["integer","null"],"enum":[1,null]}`, `1`, true},
		{`{"type":["integer","null"],"enum":[1,null]}`, `2`, false},
		{`{"type":["boolean","null"],"enum":[true]}`, `false`, false},
	} {
		schema, err := parseJSONTree([]byte(c.schema), 8)
		if err != nil {
			t.Fatal(err)
		}
		value, err := parseJSONTree([]byte(c.value), 8)
		if err != nil {
			t.Fatal(err)
		}
		if err := validateBackupValue(schema, value, "$"); (err == nil) != c.ok {
			t.Errorf("%s with %s: %v", c.schema, c.value, err)
		}
	}
}
