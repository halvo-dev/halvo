package main

import (
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/settings"
)

// task0691NodeSettingsFieldNames is NodeSettings 35.
const task0691NodeSettingsFieldNames = " editor_max_bytes"

// The editor limit travels as one optional number with the bounds of the
// setting, to the node and to the browser, and absent means 4 MiB in both.
//
// Task: TASK-0691 AC-01 AC-03
func TestTASK0691EditorLimit(t *testing.T) {
	f := daemonv1.File_halvo_daemon_v1_node_link_proto.Messages().ByName("NodeSettings").Fields().ByNumber(35)
	if f == nil || string(f.Name()) != strings.TrimSpace(task0691NodeSettingsFieldNames) || f.Kind() != protoreflect.Uint32Kind || !f.HasPresence() || f.IsList() {
		t.Fatalf("NodeSettings.35 = %v", f)
	}
	proto := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	if !strings.Contains(proto, "1–16777216 bytes; absent: 4 MiB.") {
		t.Error("the proto comment lacks the bounds or the default")
	}
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	requireTask0511Optional(t, schemas, map[string][]string{"FilesToken": {"editor_max_bytes"}})
	token := lookup(lookup(lookup(schemas, "FilesToken"), "properties"), "editor_max_bytes")
	setting, ok := settings.Describe("files.editor_max_bytes")
	if !ok || setting.Default != 4<<20 {
		t.Fatalf("files.editor_max_bytes = %+v", setting)
	}
	requireTask0509Value(t, token, "minimum", strconv.FormatInt(setting.Min, 10))
	requireTask0509Value(t, token, "maximum", strconv.FormatInt(setting.Max, 10))
	if text := lookup(token, "description").Value; !strings.Contains(text, "Absent for a node below NodeLink v1.13, which keeps 4 MiB.") {
		t.Errorf("FilesToken.editor_max_bytes: %q", text)
	}
	content := lookup(lookup(lookup(loadPanel(t, "contracts/openapi/daemon.yaml"), "paths"), "/api/servers/{server_id}/fs/content"), "get")
	if text := lookup(content, "description").Value; !strings.Contains(text, "files.editor_max_bytes") || !strings.Contains(text, "429 rate_limited") {
		t.Errorf("readContent does not name its limits: %q", text)
	}
}
