package main

import (
	"slices"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const spec0012D58HelloFieldCount = 1
const spec0012D58SettingsFieldCount = 1
const spec0012D58SettingsFieldNames = " panel_origins"
const spec0012D58NodeSettingsHighest protoreflect.FieldNumber = 16

var spec0012D58ErrorStatuses = map[apierrors.Code]int{"public_url_root_login_required": 409, "node_capability_missing": 409}

func TestSPEC0012D58ContractDelta(t *testing.T) {
	for code, status := range spec0012D58ErrorStatuses {
		d, ok := apierrors.Describe(code)
		if !ok || d.Status != status {
			t.Fatalf("D58 error %s: %+v", code, d)
		}
	}
	codes, ok := apierrors.OperationErrors("updateSettings")
	if !ok || !slices.Contains(codes, apierrors.PublicUrlRootLoginRequired) || !slices.Contains(codes, apierrors.NodeCapabilityMissing) {
		t.Fatal("updateSettings lacks transition refusals")
	}
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	for _, tc := range []struct {
		message protoreflect.Name
		number  protoreflect.FieldNumber
		name    protoreflect.Name
		kind    protoreflect.Kind
		list    bool
	}{{"HelloRequest", 15, "supports_panel_origins", protoreflect.BoolKind, false}, {"NodeSettings", 16, "panel_origins", protoreflect.StringKind, true}} {
		f := file.Messages().ByName(tc.message).Fields().ByNumber(tc.number)
		if f == nil || f.Name() != tc.name || f.Kind() != tc.kind || f.IsList() != tc.list {
			t.Fatalf("D58 field %s.%d: %v", tc.message, tc.number, f)
		}
	}
	d, ok := activity.Describe(activity.AdminPublicUrlChange)
	if !ok || d.NodeAllowed || d.Scope != "admin" || len(d.Subjects) != 0 || len(d.Properties) != 3 || d.Properties["old_origin"].MaxLen != 255 || d.Properties["new_origin"].MaxLen != 255 || d.Properties["affected_passkeys"].Type != "int" {
		t.Fatalf("D58 security event: %+v", d)
	}
	schemas := lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas")
	p := lookup(lookup(lookup(schemas, "Passkey"), "properties"), "requires_reregistration")
	if p == nil || lookup(p, "type").Value != "boolean" {
		t.Fatal("missing old-RP passkey marker")
	}
}
