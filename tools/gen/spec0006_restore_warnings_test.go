package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// D112: warnings extend the frozen outcome without moving its original fields.
func TestSPEC0006RestoreWarningProto(t *testing.T) {
	message := daemonv1.File_halvo_daemon_v1_node_link_proto.Messages().ByName("RestoreOutcome")
	for name, number := range map[string]protoreflect.FieldNumber{
		"phase_reached": 1, "bytes": 2, "files": 3,
		"skipped_absolute_symlinks": 4, "skipped_sample": 5,
	} {
		field := message.Fields().ByName(protoreflect.Name(name))
		if field == nil || field.Number() != number {
			t.Fatalf("RestoreOutcome.%s must retain field %d", name, number)
		}
	}
	count := message.Fields().ByName("skipped_absolute_symlinks")
	sample := message.Fields().ByName("skipped_sample")
	if count.Kind() != protoreflect.Uint32Kind || count.IsList() || sample.Kind() != protoreflect.StringKind || !sample.IsList() {
		t.Fatal("restore warnings must be a uint32 count and repeated string sample")
	}
	text := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	declaration := regexp.MustCompile(`(?m)^\s*repeated string skipped_sample = 5;[^\n]*`).FindString(text)
	if !strings.Contains(declaration, "<= 16 entries") || !strings.Contains(declaration, "<= 256 UTF-8 bytes") {
		t.Fatal("the protobuf sample must document the same cardinality and byte bounds as OpenAPI")
	}
}

// Older results may omit or null either warning field. The same Restore read
// model serves the restore responses and server polling after restore_state clears.
func TestSPEC0006RestoreWarningSchemas(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	restore := lookup(schemas, "Restore")
	props := lookup(restore, "properties")
	count := lookup(props, "skipped_absolute_symlinks")
	sample := lookup(props, "skipped_sample")
	if count == nil || sample == nil {
		t.Fatal("Restore must expose skipped-symlink warnings")
	}
	for _, name := range []string{"skipped_absolute_symlinks", "skipped_sample"} {
		if slices.Contains(names(lookup(restore, "required")), name) {
			t.Fatalf("Restore.%s must remain optional for older results", name)
		}
	}
	if !slices.Equal(names(lookup(count, "type")), []string{"integer", "null"}) || lookup(count, "minimum").Value != "0" || lookup(count, "maximum").Value != "4294967295" {
		t.Fatal("restore count must permit null and the uint32 range")
	}
	if !slices.Equal(names(lookup(sample, "type")), []string{"array", "null"}) || lookup(sample, "maxItems").Value != "16" {
		t.Fatal("restore sample must permit null and at most 16 entries")
	}
	item := lookup(sample, "items")
	if lookup(item, "minLength").Value != "1" || lookup(item, "maxLength").Value != "256" || !strings.Contains(lookup(item, "description").Value, "UTF-8 bytes") {
		t.Fatal("restore sample entries must be nonempty and bounded to 256 UTF-8 bytes")
	}
	pattern, err := regexp.Compile(lookup(item, "pattern").Value)
	if err != nil {
		t.Fatal(err)
	}
	controls, err := regexp.Compile(lookup(lookup(item, "not"), "pattern").Value)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"link", "dir/リンク", "dir with spaces/.link"} {
		if !pattern.MatchString(value) || controls.MatchString(value) {
			t.Errorf("relative sample path rejected: %q", value)
		}
	}
	for _, value := range []string{"", "/absolute/link", "dir/\nlink", "dir/\x00link", "dir/\x1blink", "dir/\x7flink", "dir/\u0085link", "dir/link\n"} {
		if pattern.MatchString(value) && !controls.MatchString(value) {
			t.Errorf("absolute or control-bearing sample path accepted: %q", value)
		}
	}
	server := lookup(schemas, "Server")
	result := lookup(lookup(server, "properties"), "restore_result")
	if result == nil || slices.Contains(names(lookup(server, "required")), "restore_result") {
		t.Fatal("Server.restore_result must remain optional")
	}
	variants := lookup(result, "oneOf")
	if variants == nil || len(variants.Content) != 2 || lookup(variants.Content[0], "$ref").Value != "#/components/schemas/Restore" || lookup(variants.Content[1], "type").Value != "null" {
		t.Fatal("Server.restore_result must reuse the nullable Restore read model")
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	for _, id := range []string{"restoreBackup", "restoreAdminBackup"} {
		response := lookup(lookup(lookup(lookup(lookup(operationNode(t, paths, id), "responses"), "202"), "content"), "application/json"), "schema")
		if lookup(response, "$ref").Value != "#/components/schemas/Restore" {
			t.Fatalf("%s must expose the shared Restore read model", id)
		}
	}
}
