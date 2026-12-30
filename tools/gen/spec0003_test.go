package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/datapath"
	catalogerrors "github.com/halvo/halvo/gen/errors"
	panel "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/gen/ws"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The sixteen SPEC-0003 error codes with their statuses (§ Contract delta →
// Error codes).
var spec0003ErrorStatuses = map[catalogerrors.Code]int{
	"file_exists": 409, "file_changed": 412, "file_type_unsupported": 409, "file_too_large": 413,
	"file_limit_exceeded": 422, "quota_exceeded": 507, "disk_usage_unknown": 503, "file_operation_timeout": 504,
	"archive_invalid": 422, "archive_limit_exceeded": 422, "archive_entry_unsafe": 422, "operation_interrupted": 409,
	"operation_canceled": 409, "session_revoked": 401, "authorization_unavailable": 503, "not_implemented": 501,
}

func filesPermission(action, en, de string) permissions.Description {
	return permissions.Description{Key: permissions.Permission("server.files." + action), Group: "files", Action: action, Scope: "server",
		DescriptionEN: en, DescriptionDE: de, GrantableTo: []permissions.GrantTarget{"admin_role", "api_key", "subuser"}}
}

// The seven SPEC-0003 permissions (§ Contract delta → Permissions).
var spec0003Permissions = map[permissions.Permission]permissions.Description{
	"server.files.read":         filesPermission("read", "List folders and see file details.", "Ordner auflisten und Dateidetails ansehen."),
	"server.files.read_content": filesPermission("read_content", "Read and download file contents.", "Dateiinhalte lesen und herunterladen."),
	"server.files.create":       filesPermission("create", "Create files and folders and upload files.", "Dateien und Ordner anlegen und Dateien hochladen."),
	"server.files.update":       filesPermission("update", "Change file contents, move, rename and change permissions.", "Dateiinhalte ändern, verschieben, umbenennen und Rechte ändern."),
	"server.files.delete":       filesPermission("delete", "Delete files and folders.", "Dateien und Ordner löschen."),
	"server.files.archive":      filesPermission("archive", "Create and extract archives.", "Archive erstellen und entpacken."),
	"server.files.sftp":         filesPermission("sftp", "Connect with SFTP.", "Per SFTP verbinden."),
}

func sortedCodes(codes ...catalogerrors.Code) []catalogerrors.Code {
	slices.Sort(codes)
	return codes
}

// The three SPEC-0003 panel operations (§ Contract delta → OpenAPI, panel),
// each with not_implemented for the D26 stubs.
var spec0003Operations = map[string]spec0002Operation{
	"createFilesToken": {"POST", "/api/client/servers/{server_id}/files-token", permissions.ServerFilesRead, sortedCodes(
		"bad_request", "cross_origin_rejected", "internal", "rate_limited", "unauthorized", "validation_failed",
		"not_found", "forbidden", "node_offline", "server_not_ready", "not_implemented")},
	"getSftpDetails": {"GET", "/api/client/servers/{server_id}/sftp", permissions.ServerFilesSftp, sortedCodes(
		"internal", "rate_limited", "unauthorized", "validation_failed", "not_found", "forbidden", "not_implemented")},
	"changePassword": {"POST", "/api/client/account/password", "", sortedCodes(
		"bad_request", "cross_origin_rejected", "internal", "rate_limited", "unauthorized", "validation_failed",
		"invalid_credentials", "conflict", "not_implemented")},
}

// TASK-0021 AC-1: the sixteen codes and seven permissions pass the unchanged
// catalog validators and carry exactly the SPEC-0003 values.
// AC: SPEC-0003 AC-01
func TestGeneratedCatalogsSPEC0003(t *testing.T) {
	if len(spec0003ErrorStatuses) != 16 || len(spec0003Permissions) != 7 {
		t.Fatal("SPEC-0003 lists sixteen codes and seven permissions")
	}
	for code, status := range spec0003ErrorStatuses {
		got, ok := catalogerrors.Describe(code)
		if !ok || got.Status != status || got.Type != "urn:halvo:problem:"+string(code) || strings.TrimSpace(got.Title) == "" {
			t.Errorf("SPEC-0003 code %s = %+v, %v", code, got, ok)
		}
	}
	for key, want := range spec0003Permissions {
		if got, ok := permissions.Describe(key); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, want %+v", key, got, want)
		}
	}
	if !panel.N412.Valid() || !panel.N501.Valid() {
		t.Error("Problem.status lacks 412 or 501")
	}
}

// TASK-0021 AC-1: exactly the three panel operations, with their permission
// and complete error list.
// AC: SPEC-0003 AC-01
func TestOpenAPISPEC0003Operations(t *testing.T) {
	for id, op := range spec0003Operations {
		rules := permissions.OperationRules(id)
		if len(rules) != 1 {
			t.Fatalf("%s has %d rules", id, len(rules))
		}
		rule := rules[0]
		codes, _ := catalogerrors.OperationErrors(id)
		none := op.permission == ""
		if rule.Method != op.method || rule.Path != op.path || rule.Permission != op.permission || rule.None != none || !rule.Authenticated || !slices.Equal(codes, withSpec0005Errors(id, op.errors)) {
			t.Errorf("%s = %+v %v, want %+v", id, rule, codes, op)
		}
	}
	frozen := map[string]bool{}
	for _, rule := range permissions.Rules() {
		frozen[rule.OperationID] = true
	}
	for id := range spec0003Operations {
		delete(frozen, id)
	}
	delete(frozen, "updateNodeSettings")
	delete(frozen, "updateServerResources")
	for id := range spec0005Operations {
		delete(frozen, id)
	}
	for id := range spec0008Operations {
		delete(frozen, id)
	}
	for id := range spec0007Operations {
		delete(frozen, id)
	}
	for id := range spec0006Operations {
		delete(frozen, id)
	}
	for _, op := range spec0009Manifest {
		delete(frozen, op.ID)
	}
	for _, op := range spec0010Manifest {
		delete(frozen, op.ID)
	}
	for _, op := range spec0011Manifest {
		delete(frozen, op.ID)
	}
	for _, op := range spec0012Manifest {
		delete(frozen, op.ID)
	}
	for _, op := range spec0013Manifest {
		delete(frozen, op.ID)
	}
	for _, op := range spec0014Manifest {
		delete(frozen, op.ID)
	}
	for _, op := range task0148Manifest {
		delete(frozen, op.ID)
	}
	for _, op := range spec0015D67Manifest {
		delete(frozen, op.ID)
	}
	for _, id := range task0450IDs() {
		delete(frozen, id)
	}
	for _, op := range task0218Manifest {
		delete(frozen, op.ID)
	}
	for _, op := range task0222Manifest {
		delete(frozen, op.ID)
	}
	for _, op := range task0343Manifest {
		delete(frozen, op.ID)
	}
	delete(frozen, task0491Operation.ID)
	for _, op := range slices.Concat(task0508Operations, task0509Operations, task0510Operations, task0511Operations, task0512Operations, task0514Operations, task0666Operations, task0704Operations) {
		delete(frozen, op.ID)
	}
	if len(frozen) != 24 { // M1 (13) + SPEC-0002 (11) operation IDs
		t.Errorf("operations besides SPEC-0003: %d", len(frozen))
	}
}

// TASK-0021 AC-1: the new schemas are closed with every property required,
// Node gains exactly the two optional SFTP fields, and the bounds of
// § Contract delta hold.
// AC: SPEC-0003 AC-01
func TestOpenAPISPEC0003Schemas(t *testing.T) {
	now, base := componentSchemas(t, "tools/gen/breaking-spec0003/openapi/panel.yaml"), componentSchemas(t, spec0002OpenAPIFile)
	var added []string
	for _, name := range mappingKeys(now) {
		if lookup(base, name) == nil {
			added = append(added, name)
			if err := checkEggObject(lookup(now, name), name); err != nil {
				t.Error(err)
			}
		}
	}
	slices.Sort(added)
	if want := []string{"FilePermission", "FilesAccess", "FilesToken", "FilesTokenRequest", "PasswordChangeRequest", "SftpDetails"}; !slices.Equal(added, want) {
		t.Errorf("new schemas = %v, want %v", added, want)
	}
	node, baseNode := lookup(now, "Node"), lookup(base, "Node")
	gained := slices.DeleteFunc(mappingKeys(lookup(node, "properties")), func(name string) bool { return lookup(lookup(baseNode, "properties"), name) != nil })
	if !slices.Equal(gained, []string{"sftp_port", "sftp_host_key_fingerprint"}) || !slices.Equal(names(lookup(node, "required")), names(lookup(baseNode, "required"))) {
		t.Errorf("Node gained %v (required %v)", gained, names(lookup(node, "required")))
	}
	// Historical shape above remains frozen; bounds and enum values below
	// must also hold on the live contract before a later freeze.
	now = componentSchemas(t, "contracts/openapi/panel.yaml")
	bound := func(schema, property, key, want string) {
		t.Helper()
		node := lookup(lookup(lookup(lookup(now, schema), "properties"), property), key)
		if node == nil || node.Tag != "!!int" || node.Value != want {
			got := ""
			if node != nil {
				got = node.Value
			}
			t.Errorf("%s.%s %s = %q, want %q", schema, property, key, got, want)
		}
	}
	bound("FilesToken", "token", "maxLength", "4096")
	bound("FilesToken", "base_url", "maxLength", "512")
	bound("FilesToken", "perms", "maxItems", "5")
	bound("PasswordChangeRequest", "current_password", "maxLength", "1024")
	bound("PasswordChangeRequest", "new_password", "maxLength", "1024")
	if got := names(lookup(lookup(now, "FilePermission"), "enum")); !slices.Equal(got, []string{"files.read_content", "files.create", "files.update", "files.delete", "files.archive"}) {
		t.Errorf("FilePermission = %v", got)
	}
	// The generated Go models.
	token := panel.FilesToken{Access: panel.FilesAccessWrite, Perms: []panel.FilePermission{panel.FilePermissionReadContent, panel.FilePermissionArchive}}
	details := panel.SftpDetails{Host: nil, Port: nil, HostKeyFingerprint: nil}
	nodeModel := panel.Node{SftpPort: nil, SftpHostKeyFingerprint: nil}
	if !token.Access.Valid() || !token.Perms[1].Valid() || details.Enabled || nodeModel.SftpPort != nil || !panel.FilesAccessRead.Valid() {
		t.Fatal("generated SPEC-0003 models differ")
	}
	var request panel.PasswordChangeRequest
	if reflect.TypeOf(request.NewPassword).Kind() != reflect.String {
		t.Fatal("PasswordChangeRequest.new_password is not a string")
	}
}

// TASK-0021 AC-1: node_link.proto gains exactly the SPEC-0003 RPCs, messages
// and fields with the listed numbers (none renumbered, D36); revocations
// carry versions, never timestamps (D42, D47).
// AC: SPEC-0003 AC-01
func TestNodeLinkSPEC0003Delta(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	message := func(name string) protoreflect.MessageDescriptor {
		t.Helper()
		m := file.Messages().ByName(protoreflect.Name(name))
		if m == nil {
			t.Fatalf("message %s is missing", name)
		}
		return m
	}
	field := func(msg string, number protoreflect.FieldNumber, name string, kind protoreflect.Kind, repeated bool) protoreflect.FieldDescriptor {
		t.Helper()
		f := message(msg).Fields().ByNumber(number)
		if f == nil || string(f.Name()) != name || f.Kind() != kind || (f.Cardinality() == protoreflect.Repeated) != repeated {
			t.Fatalf("%s.%d = %v, want %s %v repeated=%v", msg, number, f, name, kind, repeated)
		}
		return f
	}
	exactly := func(msg string, want ...string) {
		t.Helper()
		if got := fieldNames(message(msg)); !slices.Equal(got, want) {
			t.Errorf("%s fields = %v, want %v", msg, got, want)
		}
	}
	nodeLink := file.Services().ByName("NodeLink")
	for _, rpc := range [][3]string{
		{"AuthenticateSftp", "AuthenticateSftpRequest", "AuthenticateSftpResponse"},
		{"RenewSftpSessions", "RenewSftpSessionsRequest", "RenewSftpSessionsResponse"},
		{"GetRevocationSnapshot", "GetRevocationSnapshotRequest", "GetRevocationSnapshotResponse"},
	} {
		m := nodeLink.Methods().ByName(protoreflect.Name(rpc[0]))
		if m == nil || string(m.Input().Name()) != rpc[1] || string(m.Output().Name()) != rpc[2] || m.IsStreamingClient() || m.IsStreamingServer() {
			t.Errorf("NodeLink.%s has an unexpected signature", rpc[0])
		}
	}
	if daemonv1connect.NodeLinkAuthenticateSftpProcedure != "/halvo.daemon.v1.NodeLink/AuthenticateSftp" ||
		daemonv1connect.NodeLinkRenewSftpSessionsProcedure != "/halvo.daemon.v1.NodeLink/RenewSftpSessions" ||
		daemonv1connect.NodeLinkGetRevocationSnapshotProcedure != "/halvo.daemon.v1.NodeLink/GetRevocationSnapshot" {
		t.Error("unexpected Connect procedures")
	}

	if field("HelloRequest", 8, "sftp", protoreflect.MessageKind, false).Message().Name() != "SftpInfo" {
		t.Error("HelloRequest.sftp is not an SftpInfo")
	}
	field("HelloRequest", 9, "revocation_cursor", protoreflect.Uint64Kind, false)
	exactly("SftpInfo", "port", "host_key_fingerprint")
	field("SftpInfo", 1, "port", protoreflect.Uint32Kind, false)
	field("SftpInfo", 2, "host_key_fingerprint", protoreflect.StringKind, false)
	if field("HelloResponse", 6, "revocations", protoreflect.MessageKind, true).Message().Name() != "RevocationEntry" {
		t.Error("HelloResponse.revocations is not RevocationEntry")
	}
	field("HelloResponse", 7, "revocation_head", protoreflect.Uint64Kind, false)
	field("HelloResponse", 8, "snapshot_required", protoreflect.BoolKind, false)

	exactly("UserVersion", "user_id", "auth_version")
	field("UserVersion", 1, "user_id", protoreflect.StringKind, false)
	field("UserVersion", 2, "auth_version", protoreflect.Uint64Kind, false)
	exactly("ServerVersion", "server_id", "grant_generation")
	field("ServerVersion", 1, "server_id", protoreflect.StringKind, false)
	field("ServerVersion", 2, "grant_generation", protoreflect.Uint64Kind, false)
	exactly("RevocationEntry", "seq", "user", "server")
	field("RevocationEntry", 1, "seq", protoreflect.Uint64Kind, false)
	user := field("RevocationEntry", 2, "user", protoreflect.MessageKind, false)
	server := field("RevocationEntry", 3, "server", protoreflect.MessageKind, false)
	if user.ContainingOneof() == nil || user.ContainingOneof().Name() != "target" || server.ContainingOneof() != user.ContainingOneof() ||
		user.Message().Name() != "UserVersion" || server.Message().Name() != "ServerVersion" {
		t.Error("RevocationEntry.target is not a oneof of UserVersion and ServerVersion")
	}
	exactly("GetRevocationSnapshotRequest", "page_token")
	field("GetRevocationSnapshotRequest", 1, "page_token", protoreflect.StringKind, false)
	exactly("GetRevocationSnapshotResponse", "users", "servers", "head", "next_page_token")
	field("GetRevocationSnapshotResponse", 1, "users", protoreflect.MessageKind, true)
	field("GetRevocationSnapshotResponse", 2, "servers", protoreflect.MessageKind, true)
	field("GetRevocationSnapshotResponse", 3, "head", protoreflect.Uint64Kind, false)
	field("GetRevocationSnapshotResponse", 4, "next_page_token", protoreflect.StringKind, false)

	exactly("AuthenticateSftpRequest", "username", "server_id", "password", "client_ip")
	field("AuthenticateSftpRequest", 1, "username", protoreflect.StringKind, false)
	field("AuthenticateSftpRequest", 2, "server_id", protoreflect.StringKind, false)
	field("AuthenticateSftpRequest", 3, "password", protoreflect.StringKind, false)
	field("AuthenticateSftpRequest", 4, "client_ip", protoreflect.StringKind, false)
	// SPEC-0009 D42 adds fields 7–9 (TestSPEC0009NodeLinkNumbers).
	exactly("AuthenticateSftpResponse", "user_id", "perms", "authenticated_at", "lease_expires_at", "auth_version", "grant_generation", "auth_method", "ssh_key_id", "key_fingerprint")
	field("AuthenticateSftpResponse", 1, "user_id", protoreflect.StringKind, false)
	field("AuthenticateSftpResponse", 2, "perms", protoreflect.StringKind, true)
	field("AuthenticateSftpResponse", 3, "authenticated_at", protoreflect.MessageKind, false)
	field("AuthenticateSftpResponse", 4, "lease_expires_at", protoreflect.MessageKind, false)
	field("AuthenticateSftpResponse", 5, "auth_version", protoreflect.Uint64Kind, false)
	field("AuthenticateSftpResponse", 6, "grant_generation", protoreflect.Uint64Kind, false)
	exactly("SftpLease", "session_id", "user_id", "server_id", "authenticated_at", "auth_version", "grant_generation", "auth_method", "ssh_key_id", "key_fingerprint")
	field("SftpLease", 1, "session_id", protoreflect.StringKind, false)
	field("SftpLease", 2, "user_id", protoreflect.StringKind, false)
	field("SftpLease", 3, "server_id", protoreflect.StringKind, false)
	field("SftpLease", 4, "authenticated_at", protoreflect.MessageKind, false)
	field("SftpLease", 5, "auth_version", protoreflect.Uint64Kind, false)
	field("SftpLease", 6, "grant_generation", protoreflect.Uint64Kind, false)
	exactly("RenewSftpSessionsRequest", "leases")
	field("RenewSftpSessionsRequest", 1, "leases", protoreflect.MessageKind, true)
	exactly("SftpLeaseRenewal", "session_id", "valid", "perms", "lease_expires_at")
	field("SftpLeaseRenewal", 1, "session_id", protoreflect.StringKind, false)
	field("SftpLeaseRenewal", 2, "valid", protoreflect.BoolKind, false)
	field("SftpLeaseRenewal", 3, "perms", protoreflect.StringKind, true)
	field("SftpLeaseRenewal", 4, "lease_expires_at", protoreflect.MessageKind, false)
	exactly("RenewSftpSessionsResponse", "renewals")
	field("RenewSftpSessionsResponse", 1, "renewals", protoreflect.MessageKind, true)

	revoke := field("Command", 14, "revoke_sessions", protoreflect.MessageKind, false)
	if revoke.ContainingOneof() == nil || revoke.ContainingOneof().Name() != "action" || revoke.Message().Name() != "RevokeSessions" {
		t.Error("revoke_sessions is not in the action oneof")
	}
	exactly("RevokeSessions", "revocation")
	if field("RevokeSessions", 1, "revocation", protoreflect.MessageKind, false).Message().Name() != "RevocationEntry" {
		t.Error("RevokeSessions.revocation is not a RevocationEntry")
	}
	// D42, D47: no clock in any revocation message.
	for _, name := range []string{"HelloRequest", "HelloResponse", "UserVersion", "ServerVersion", "RevocationEntry", "RevokeSessions", "GetRevocationSnapshotRequest", "GetRevocationSnapshotResponse"} {
		fields := message(name).Fields()
		for i := range fields.Len() {
			f := fields.Get(i)
			if f.Number() < 6 && (name == "HelloRequest" || name == "HelloResponse") {
				continue // SPEC-0001 fields
			}
			if f.Kind() == protoreflect.MessageKind && f.Message().FullName() == "google.protobuf.Timestamp" ||
				strings.Contains(string(f.Name()), "not_before") || strings.Contains(string(f.Name()), "revoked_at") {
				t.Errorf("%s.%s is a revocation timestamp (D47)", name, f.Name())
			}
		}
	}
}

// bufBreakingAgainst runs `buf breaking` on a copy of node_link.proto
// against a baseline directory, as `go run ./tools/gen` does.
func bufBreakingAgainst(t *testing.T, proto, against string) ([]byte, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(dir+"/halvo/daemon/v1", 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/buf.yaml", []byte("version: v2\nbreaking:\n  use: [FILE]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/halvo/daemon/v1/node_link.proto", []byte(proto), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	//nolint:gosec // G204: dir is this test's t.TempDir() and against a fixed repository path.
	cmd := exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", dir, "--against", filepath.ToSlash(against))
	cmd.Dir = "../.."
	return cmd.CombinedOutput()
}

// Pinned SHA-256 of SPEC-0002's frozen contract files (TASK-0016's final
// versions on integration/m1, commit c9d929d).
var spec0002BaselineSHA256 = map[string]string{
	"breaking-spec0002/halvo/daemon/v1/node_link.proto": "d417b486994f77c21185e454d5857ef7bb1c76f2f6e04214b44975f32f737328",
	"breaking-spec0002/openapi/panel.yaml":              "cda8cfd176a3d6f4bf56ceb0d6e62227fe53c2f8a1729f245c2c27118b4a0572",
	"breaking-spec0002/errors.yaml":                     "47085b76a2fe147e2612e4fd2ebc3440c5bcf6328a236b91346be5c6cac9ef51",
	"breaking-spec0002/permissions.yaml":                "f80fdd8342b8d81309d47eb6b88dc48ea4c5916a12b5668cb23ed37f47cca2b8",
}

// TASK-0021 AC-1 (D36): the SPEC-0002 baseline is TASK-0016's frozen
// contract; `buf breaking` against it accepts the current proto and rejects a
// renumbered or removed SPEC-0002 field.
// AC: SPEC-0003 AC-01
func TestNodeLinkBreakingSPEC0002(t *testing.T) {
	for name, want := range spec0002BaselineSHA256 {
		data, err := os.ReadFile(name) //nolint:gosec // fixed baseline paths of this package
		if err != nil {
			t.Fatal(err)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != want {
			t.Errorf("%s is not TASK-0016's frozen file", name)
		}
	}
	proto := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	if out, err := bufBreakingAgainst(t, proto, spec0002Baseline); err != nil {
		t.Fatalf("the current contract fails buf breaking against SPEC-0002: %v\n%s", err, out)
	}
	for name, broken := range map[string]string{
		"renumbered SPEC-0002 field": replaceOnce(t, proto, "    InstallServer install_server = 13;\n", "    InstallServer install_server = 15;\n"),
		"removed SPEC-0002 field":    replaceOnce(t, proto, "  bool userns_remap = 7;\n", ""),
		"retyped SPEC-0002 field":    replaceOnce(t, proto, "  bool log_truncated = 3;\n", "  uint32 log_truncated = 3;\n"),
	} {
		t.Run(name, func(t *testing.T) {
			if out, err := bufBreakingAgainst(t, broken, spec0002Baseline); err == nil {
				t.Fatalf("buf breaking accepted the fixture:\n%s", out)
			}
		})
	}
}

// TASK-0021 AC-6 (D36): the panel contract and catalogs extend SPEC-0002's
// frozen contract additively; removing or changing a SPEC-0002 item fails
// generation.
func TestAdditivitySPEC0002(t *testing.T) {
	openAPI, errorsText, permissionsText := contractText(t, "contracts/openapi/panel.yaml"), contractText(t, "contracts/errors.yaml"), contractText(t, "contracts/permissions.yaml")
	check := func(openAPI, errorsText, permissionsText string) error {
		frozen, err := loadBaseline(baselineInputs{
			openAPI: strings.NewReader(contractText(t, spec0002OpenAPIFile)), errors: strings.NewReader(contractText(t, spec0002ErrorsFile)),
			permissions: strings.NewReader(contractText(t, spec0002PermissionsFile)),
		})
		if err != nil {
			t.Fatal(err)
		}
		current, err := loadBaseline(baselineInputs{openAPI: strings.NewReader(openAPI), errors: strings.NewReader(errorsText), permissions: strings.NewReader(permissionsText)})
		if err != nil {
			t.Fatalf("fixture is not a valid contract: %v", err)
		}
		return checkAdditive(frozen, current)
	}
	if err := check(openAPI, errorsText, permissionsText); err != nil {
		t.Fatalf("the current contract is not additive to SPEC-0002: %v", err)
	}
	for _, c := range []struct{ name, openAPI, errors, permissions, want string }{
		{"removed SPEC-0002 property", replaceOnce(t, openAPI, "        userns_remap:\n          description: Docker user namespace remapping on the node; null until the first Hello (SPEC-0002 D29).\n          type: [boolean, 'null']\n", ""), errorsText, permissionsText,
			"components.schemas.Node.properties.userns_remap was removed"},
		{"removed SPEC-0002 enum value", replaceOnce(t, openAPI, "enum: [halvo-test-server, egg_id]", "enum: [halvo-test-server]"), errorsText, permissionsText,
			"components.schemas.Egg: enum value egg_id was removed"},
		{"changed SPEC-0002 error status", openAPI, replaceOnce(t, errorsText, "    title: Egg is used by servers\n    status: 409\n", "    title: Egg is used by servers\n    status: 422\n"), permissionsText,
			"error code egg_in_use changed"},
		{"changed SPEC-0002 permission", openAPI, errorsText, replaceOnce(t, permissionsText, "    description_en: Reinstall any server.\n", "    description_en: Reinstall servers.\n"),
			"permission admin.servers.reinstall changed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := check(c.openAPI, c.errors, c.permissions)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
	// The generator itself refuses such a change.
	inputs := realInputs(t)
	inputs.openAPI = strings.NewReader(replaceOnce(t, openAPI, "enum: [halvo-test-server, egg_id]", "enum: [halvo-test-server]"))
	root := outputFixture(t)
	if err := writeCatalogs(root, inputs); err == nil || !strings.Contains(err.Error(), "not additive") {
		t.Fatalf("generation accepted a SPEC-0002 removal: %v", err)
	}
}

// TASK-0021 AC-1: the console schema gains session_revoked (fatal, 4401).
// AC: SPEC-0003 AC-01
func TestConsoleSessionRevoked(t *testing.T) {
	if !ws.ServerErrorCodeSessionRevoked.Valid() || ws.ServerErrorCodeSessionRevoked != "session_revoked" {
		t.Fatal("ServerError.code lacks session_revoked")
	}
	if _, ok := catalogerrors.Describe(catalogerrors.Code(ws.ServerErrorCodeSessionRevoked)); !ok {
		t.Fatal("session_revoked is not a catalog code")
	}
	if !strings.Contains(contractText(t, "web/ws-types/src/index.ts"), `"session_revoked"`) {
		t.Error("the TS console types lack session_revoked")
	}
	if !strings.Contains(contractText(t, wsSource), "4401 authentication failed, token expired or session revoked") {
		t.Error("the console schema does not document the 4401 close for session_revoked")
	}
}

func daemonContractText(t *testing.T) string { return contractText(t, daemonOpenAPI) }

func validateDaemonText(t *testing.T, text string) ([]dataOperation, error) {
	t.Helper()
	entries, err := parseErrors(strings.NewReader(contractText(t, "contracts/errors.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	return loadDaemonContract(strings.NewReader(text), entries, keySet(entries, func(e errorEntry) string { return e.Code }))
}

func permsText[T ~string](perms []T) string {
	parts := make([]string, len(perms))
	for i, p := range perms {
		parts[i] = string(p)
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func goldenEndpoints(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile("testdata/datapath-endpoints.golden")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	return lines
}

// TASK-0021 AC-2 (D22, S-02): the validated contract and the generated
// endpoint table gen/datapath both equal the golden table of SPEC-0003
// § Contract delta, including the route class and the error lists.
// AC: SPEC-0003 AC-01
func TestDatapathEndpointsGolden(t *testing.T) {
	operations, err := validateDaemonText(t, daemonContractText(t))
	if err != nil {
		t.Fatal(err)
	}
	var validated, generated []string
	for _, op := range operations {
		perms := permsText(op.Perms)
		if op.ByParam != nil {
			var parts []string
			for _, v := range op.ByParam.Values {
				parts = append(parts, op.ByParam.Param+"="+v.Value+":"+permsText(v.Perms))
			}
			perms = strings.Join(parts, " ")
		}
		token := op.CredentialFormField
		if op.CredentialCookie != "" {
			token = "cookie:" + op.CredentialCookie // SPEC-0014 D61
		}
		if op.CredentialQuery != "" {
			token = "query:" + op.CredentialQuery // SPEC-0016 D27
		}
		if token == "" {
			token = "-"
		}
		validated = append(validated, fmt.Sprintf("%s %s %s %s %s %s %s", op.ID, op.Method, op.Path, op.Scope, perms, op.RouteClass, token))
	}
	// SPEC-0011 D4 (TASK-0103): the node-to-node endpoints are rendered apart
	// from the browser File API, in operation ID order like it; so are the
	// SPEC-0014 D61 download-session reads (TASK-0128) and the SPEC-0016 D27
	// link endpoints (TASK-0615).
	generatedEndpoints := slices.Concat(datapath.Endpoints(), datapath.PeerEndpoints(), datapath.SessionEndpoints(), datapath.LinkEndpoints())
	slices.SortFunc(generatedEndpoints, func(a, b datapath.Endpoint) int { return strings.Compare(a.OperationID, b.OperationID) })
	for _, e := range generatedEndpoints {
		perms := permsText(e.Perms)
		if e.PermsParam != "" {
			var parts []string
			for _, v := range e.ParamPerms {
				parts = append(parts, e.PermsParam+"="+v.Value+":"+permsText(v.Perms))
			}
			perms = strings.Join(parts, " ")
		}
		token := e.CredentialFormField
		if e.CredentialCookie != "" {
			token = "cookie:" + e.CredentialCookie
		}
		if e.CredentialQuery != "" {
			token = "query:" + e.CredentialQuery
		}
		if token == "" {
			token = "-"
		}
		generated = append(generated, fmt.Sprintf("%s %s %s %s %s %s %s", e.OperationID, e.Method, e.Path, e.Scope, perms, e.RouteClass, token))
		if len(e.Perms) > 0 && e.PermsParam != "" {
			t.Errorf("%s has both perms and a perms parameter", e.OperationID)
		}
	}
	golden := goldenEndpoints(t)
	golden = append(golden, "getConsoleLog GET /api/servers/{server_id}/console/log console.read [] rest -")
	golden = append(golden, task0615Endpoints...)
	slices.Sort(golden)
	if !slices.Equal(validated, golden) {
		t.Errorf("validated contract:\n%s\nwant:\n%s", strings.Join(validated, "\n"), strings.Join(golden, "\n"))
	}
	if !slices.Equal(generated, golden) {
		t.Errorf("gen/datapath:\n%s\nwant:\n%s", strings.Join(generated, "\n"), strings.Join(golden, "\n"))
	}

	// Error lists: the shared daemon codes, forbidden where perms are
	// required, plus the codes of § Contract delta.
	extra := map[string][]catalogerrors.Code{
		"listEntries":     {"file_type_unsupported"},
		"readContent":     {"forbidden", "file_type_unsupported", "file_too_large"},
		"downloadFile":    {"forbidden", "file_type_unsupported"},
		"writeContent":    {"forbidden", "file_exists", "file_changed", "file_type_unsupported", "quota_exceeded", "disk_reserve_exceeded", "disk_usage_unknown", "file_operation_timeout"},
		"moveEntries":     {"forbidden"},
		"deleteEntries":   {"forbidden"},
		"createDirectory": {"forbidden", "file_exists", "quota_exceeded", "disk_reserve_exceeded", "disk_usage_unknown"},
		"changeMode":      {"forbidden", "file_type_unsupported", "disk_reserve_exceeded"},
		"createArchive":   {"forbidden", "file_exists", "file_type_unsupported"},
		"extractArchive":  {"forbidden", "file_denied", "file_exists", "file_type_unsupported"}, // file_denied: D58 (TASK-0511)
		"listOperations":  {"forbidden"},
		"getOperation":    {"forbidden"},
		"cancelOperation": {"forbidden"},
	}
	shared := []catalogerrors.Code{"bad_request", "internal", "rate_limited", "token_invalid", "token_expired", "session_revoked", "authorization_unavailable", "cross_origin_rejected", "not_found", "server_not_ready", "storage_failed", "storage_migration_required", "validation_failed"}
	for _, e := range datapath.Endpoints() {
		if slices.Contains(spec0014DaemonOperations, e.OperationID) {
			continue // SPEC-0014 (TestSPEC0014DaemonOperations)
		}
		want := sortedCodes(append(slices.Clone(shared), extra[e.OperationID]...)...)
		if spec0004RepairGateWriters[e.OperationID] {
			want = sortedCodes(append(want, "server_busy", "server_restoring")...) // SPEC-0004 D89 and SPEC-0006 D55
		}
		if e.Scope == "files.write" && !slices.Contains(want, "server_restoring") {
			want = sortedCodes(append(want, "server_restoring")...)
		}
		want = sortedCodes(append(want, "server_deleting")...) // SPEC-0005 D47 (TASK-0041 review M4)
		if e.OperationID == "downloadBackup" {
			want = sortedCodes("authorization_unavailable", "bad_request", "cross_origin_rejected", "forbidden", "internal", "not_found", "not_implemented", "rate_limited", "server_not_ready", "session_revoked", "token_expired", "token_invalid", "validation_failed")
		}
		if e.OperationID == "getConsoleLog" {
			want = sortedCodes("authorization_unavailable", "bad_request", "cross_origin_rejected", "internal", "not_found", "not_implemented", "rate_limited", "server_deleting", "server_not_ready", "session_revoked", "token_expired", "token_invalid", "validation_failed")
		}
		if e.OperationID == "writeContent" {
			want = sortedCodes(append(want, "file_too_large")...) // TASK-0509 per-node upload cap
		}
		if !slices.Equal(e.Errors, want) {
			t.Errorf("%s errors = %v, want %v", e.OperationID, e.Errors, want)
		}
		if got, ok := datapath.Lookup(e.OperationID); !ok || got.OperationID != e.OperationID {
			t.Errorf("Lookup(%s) = %v", e.OperationID, ok)
		}
	}
	if len(extra) != 13 || len(datapath.Endpoints()) != 15+len(spec0014DaemonOperations) {
		t.Fatalf("SPEC-0003 lists 13 File API operations, generated %d", len(datapath.Endpoints()))
	}
	mutated := datapath.Endpoints()
	mutated[0].Perms = append(mutated[0].Perms, datapath.PermFilesDelete)
	if fresh := datapath.Endpoints(); len(fresh[0].Perms) != len(datapath.Endpoints()[0].Perms) || slices.Contains(fresh[0].Perms, datapath.PermFilesDelete) {
		t.Fatal("Endpoints exposes mutable state")
	}
}

// TASK-0021 AC-3 (D2, D25): the generated scope enum and per-scope table.
// AC: SPEC-0003 AC-02
func TestDatapathScopes(t *testing.T) {
	if got := datapath.Scopes(); !slices.Equal(got, []datapath.Scope{"console", "files.read", "files.write", "backup.download", "transfer", "install.read", "console.read"}) {
		t.Fatalf("scopes = %v", got)
	}
	want := map[datapath.Scope][]datapath.Perm{
		"console":         {"console.command"},
		"files.read":      {"files.read_content"},
		"files.write":     {"files.create", "files.update", "files.delete", "files.archive", "files.read_content"},
		"backup.download": {},
		"transfer":        {},
		"install.read":    {}, // SPEC-0014 D60
		"console.read":    {}, // TASK-0508 F2-API-02
	}
	for scope, perms := range want {
		got, ok := datapath.AllowedPerms(scope)
		if !ok || !slices.Equal(got, perms) {
			t.Errorf("AllowedPerms(%s) = %v, %v", scope, got, ok)
		}
	}
	for _, old := range []datapath.Scope{"file.upload", "file.download", "files", ""} {
		if _, ok := datapath.AllowedPerms(old); ok {
			t.Errorf("scope %q is known", old)
		}
	}
}

// TASK-0021 AC-3 (SPEC-0003 AC-02): the daemon contract validator rejects
// one fixture per rule. The panel validator is unchanged
// (TestOpenAPIValidatorRejects).
// AC: SPEC-0003 AC-02
func TestDaemonValidatorRejects(t *testing.T) {
	base := daemonContractText(t)
	if _, err := validateDaemonText(t, base); err != nil {
		t.Fatal(err)
	}
	in := func(id, old, new string) string { return inOperation(t, base, id, old, new) }
	for _, c := range []struct{ name, text, want string }{
		{"missing x-halvo-scope", in("listEntries", "      x-halvo-scope: files.read\n", ""), "missing x-halvo-scope"},
		{"unknown scope", in("listEntries", "x-halvo-scope: files.read\n", "x-halvo-scope: files.list\n"), "is not a data-path scope"},
		{"old scope file.download", in("readContent", "x-halvo-scope: files.read\n", "x-halvo-scope: file.download\n"), "is not a data-path scope"},
		{"old scope file.upload", in("writeContent", "x-halvo-scope: files.write\n", "x-halvo-scope: file.upload\n"), "is not a data-path scope"},
		{"scope not a string", in("listEntries", "x-halvo-scope: files.read\n", "x-halvo-scope: [files.read]\n"), "missing x-halvo-scope"},
		{"both perm extensions", in("moveEntries", "      x-halvo-data-perms: [files.update]\n", "      x-halvo-data-perms: [files.update]\n      x-halvo-data-perms-by-param:\n        param: mode\n        values:\n          create: [files.create]\n"), "mutually exclusive"},
		{"neither perm extension", in("listEntries", "      x-halvo-data-perms: []\n", ""), "missing x-halvo-data-perms"},
		{"perms not a list", in("moveEntries", "x-halvo-data-perms: [files.update]\n", "x-halvo-data-perms: files.update\n"), "must be a list"},
		{"unknown perm", in("moveEntries", "x-halvo-data-perms: [files.update]\n", "x-halvo-data-perms: [files.rename]\n"), "unknown permission"},
		{"duplicate perm", in("moveEntries", "x-halvo-data-perms: [files.update]\n", "x-halvo-data-perms: [files.update, files.update]\n"), "duplicate permission"},
		{"write perm in files.read (create)", in("readContent", "x-halvo-data-perms: [files.read_content]\n", "x-halvo-data-perms: [files.read_content, files.create]\n"), "not allowed for scope files.read"},
		{"write perm in files.read (update)", in("listEntries", "x-halvo-data-perms: []\n", "x-halvo-data-perms: [files.update]\n"), "not allowed for scope files.read"},
		{"write perm in files.read (delete)", in("listEntries", "x-halvo-data-perms: []\n", "x-halvo-data-perms: [files.delete]\n"), "not allowed for scope files.read"},
		{"write perm in files.read (archive)", in("downloadFile", "x-halvo-data-perms: [files.read_content]\n", "x-halvo-data-perms: [files.archive]\n"), "not allowed for scope files.read"},
		{"console perm in files.write", in("moveEntries", "x-halvo-data-perms: [files.update]\n", "x-halvo-data-perms: [console.command]\n"), "not allowed for scope files.write"},
		{"file perm in transfer", in("moveEntries", "x-halvo-scope: files.write\n", "x-halvo-scope: transfer\n"), "not allowed for scope transfer"},
		{"by-param not a mapping", in("writeContent", "      x-halvo-data-perms-by-param:\n        param: mode\n", "      x-halvo-data-perms-by-param: mode\n      x-halvo-unused:\n        param: mode\n"), "unknown extension"},
		{"by-param extra key", in("writeContent", "        param: mode\n", "        param: mode\n        field: mode\n"), "exactly the keys param and values"},
		{"by-param unknown parameter", in("writeContent", "        param: mode\n", "        param: kind\n"), "parameter kind is not declared"},
		{"by-param path parameter", in("writeContent", "        param: mode\n        values:\n          create: [files.create]\n          replace: [files.update]\n", "        param: server_id\n        values:\n          create: [files.create]\n"), "must be in the query"},
		{"by-param non-enum parameter", in("writeContent", "        param: mode\n        values:\n          create: [files.create]\n          replace: [files.update]\n", "        param: path\n        values:\n          create: [files.create]\n"), "must have an enum"},
		{"by-param value not in enum", in("writeContent", "          replace: [files.update]\n", "          replace: [files.update]\n          append: [files.update]\n"), "not in the enum of mode"},
		{"by-param value mapped twice", in("writeContent", "          replace: [files.update]\n", "          replace: [files.update]\n          create: [files.create]\n"), "duplicate OpenAPI key"},
		{"by-param enum value unmapped", in("writeContent", "          replace: [files.update]\n", ""), "enum value \"replace\" of mode is not mapped"},
		{"by-param empty perms", in("writeContent", "          replace: [files.update]\n", "          replace: []\n"), "must be a list of permissions"},
		{"by-param perm not allowed", in("writeContent", "          create: [files.create]\n", "          create: [console.command]\n"), "not allowed for scope files.write"},
		{"missing forbidden", in("readContent", ", forbidden,", ","), "lacks the shared code \"forbidden\""},
		{"missing validation_failed", in("listEntries", ", validation_failed]", "]"), "lacks the shared code \"validation_failed\""},
		{"unknown error code", in("listEntries", "x-halvo-errors: [", "x-halvo-errors: [file_vanished, "), "unknown error code"},
		{"unauthorized listed", in("listEntries", "x-halvo-errors: [", "x-halvo-errors: [unauthorized, "), "never unauthorized"},
		{"missing x-halvo-errors", in("listEntries", "      x-halvo-errors: [", "      x-halvo-unlisted: ["), "unknown extension"},
		{"security: [] without token-in-body", in("downloadFile", "      x-halvo-token-in-body: token\n", ""), "needs x-halvo-token-in-body"},
		{"token-in-body not a form field", in("downloadFile", "x-halvo-token-in-body: token\n", "x-halvo-token-in-body: secret\n"), "field secret is not a required property"},
		{"token-in-body not required", replaceOnce(t, base, "      required: [token, path]\n", "      required: [path]\n"), "field token is not a required property"},
		{"token-in-body not a string", replaceOnce(t, base, "      required: [token, path]\n      properties:\n        token:\n          type: string\n", "      required: [token, path]\n      properties:\n        token:\n          type: integer\n"), "field token must be of type string"},
		{"token-in-body with a JSON body", in("downloadFile", "          application/x-www-form-urlencoded:\n", "          application/json:\n"), "exactly one application/x-www-form-urlencoded content"},
		{"token-in-body with bearer security", in("downloadFile", "      security: []\n", "      security:\n        - dataPathToken: []\n"), "only allowed with security: []"},
		{"bearer without security", in("listEntries", "      security:\n        - dataPathToken: []\n", "      security: []\n"), "needs x-halvo-token-in-body"},
		{"session security", in("listEntries", "        - dataPathToken: []\n", "        - session: []\n"), "security must be [{dataPathToken: []}]"},
		{"missing security", in("listEntries", "      security:\n        - dataPathToken: []\n", ""), "security must be declared explicitly"},
		{"scheme not bearer", replaceOnce(t, base, "      type: http\n      scheme: bearer\n", "      type: apiKey\n      in: header\n      name: Authorization\n"), "must be HTTP bearer"},
		{"path outside the File API", replaceOnce(t, base, "  /api/servers/{server_id}/fs/entries:\n", "  /api/servers/{server_id}/console/entries:\n"), "is outside /api/servers/{server_id}/fs/"},
		{"panel path", replaceOnce(t, base, "  /api/servers/{server_id}/fs/entries:\n", "  /api/client/servers/{server_id}/fs/entries:\n"), "is outside"},
		{"route class missing", in("listEntries", "      x-halvo-route-class: rest\n", ""), "x-halvo-route-class must be transfer or rest"},
		{"route class rest for a stream", in("readContent", "x-halvo-route-class: transfer\n", "x-halvo-route-class: rest\n"), "does not match"},
		{"route class transfer for JSON", in("moveEntries", "x-halvo-route-class: rest\n", "x-halvo-route-class: transfer\n"), "does not match"},
		{"panel permission extension", in("listEntries", "      x-halvo-scope: files.read\n", "      x-halvo-scope: files.read\n      x-halvo-permission: server.files.read\n"), "unknown extension"},
		{"path-level parameters", replaceOnce(t, base, "  /api/servers/{server_id}/fs/entries:\n    get:\n", "  /api/servers/{server_id}/fs/entries:\n    parameters: []\n    get:\n"), "path-level parameters are not allowed"},
		{"unsupported body type", in("moveEntries", "          application/json:\n", "          text/plain:\n"), "is not allowed"},
		{"problem enum drift", replaceOnce(t, base, "            - urn:halvo:problem:bad_request\n", ""), "problem.type enum differs"},
		{"duplicate operation ID", in("getOperation", "operationId: getOperation\n", "operationId: listOperations\n"), "duplicate operationId"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := validateDaemonText(t, c.text)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
	// Each shared daemon code is required on its own.
	for _, code := range sharedDaemonCodes {
		t.Run("missing "+code, func(t *testing.T) {
			// moveEntries also lists server_busy (SPEC-0004 D89, TASK-0041).
			listed := sortedStrings(append(slices.Clone(sharedDaemonCodes), "forbidden", "server_busy", "server_deleting", "server_restoring", "storage_failed", "storage_migration_required", "validation_failed"))
			text := inOperation(t, base, "moveEntries", "x-halvo-errors: ["+strings.Join(listed, ", ")+"]",
				"x-halvo-errors: ["+strings.Join(slices.DeleteFunc(slices.Clone(listed), func(c string) bool { return c == code }), ", ")+"]")
			if _, err := validateDaemonText(t, text); err == nil || !strings.Contains(err.Error(), "lacks the shared code \""+code+"\"") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func sortedStrings(values []string) []string {
	slices.Sort(values)
	return values
}

// TASK-0021 AC-3 (D25): files.read_content is accepted in a files.write
// operation, on its own or next to write permissions.
// AC: SPEC-0003 AC-02
func TestDaemonValidatorAccepts(t *testing.T) {
	base := daemonContractText(t)
	for name, text := range map[string]string{
		"read_content with a write perm":    inOperation(t, base, "deleteEntries", "x-halvo-data-perms: [files.delete]\n", "x-halvo-data-perms: [files.delete, files.read_content]\n"),
		"read_content alone in files.write": inOperation(t, base, "moveEntries", "x-halvo-data-perms: [files.update]\n", "x-halvo-data-perms: [files.read_content]\n"),
		"read_content by parameter":         inOperation(t, base, "writeContent", "          replace: [files.update]\n", "          replace: [files.update, files.read_content]\n"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := validateDaemonText(t, text); err != nil {
				t.Fatal(err)
			}
		})
	}
	operations, err := validateDaemonText(t, base)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range operations {
		if op.ID == "createArchive" && !slices.Equal(op.Perms, []string{"files.archive", "files.read_content"}) {
			t.Errorf("createArchive perms = %v (D25)", op.Perms)
		}
	}
}

// TASK-0021 negative case 3 (S-07): daemon.yaml is parsed with the same
// size, depth and alias bounds as the panel contract.
func TestAttackDaemonOpenAPIInputs(t *testing.T) {
	for name, input := range map[string]string{
		"alias bomb":        "a: &a [x, x]\nb: &b [*a, *a]\nc: &c [*b, *b]\nd: [*c, *c]\n",
		"deep flow nesting": strings.Repeat("[", 10000) + strings.Repeat("]", 10000),
		"oversized":         "openapi: 3.1.0\n# " + strings.Repeat("x", maxCatalogBytes) + "\n",
		"binary":            "openapi: !!binary AAAA\npaths: {}\n",
		"merge key":         "openapi: 3.1.0\npaths:\n  <<: {}\n",
		"bidi control":      strings.Replace(daemonContractText(t), "summary: List a directory", "summary: List a \u202edirectory", 1),
		"null document":     "null\n",
		"empty":             "",
		"no paths":          "openapi: 3.1.0\ninfo: {title: x, version: '1'}\ncomponents: {}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := validateDaemonText(t, input); err == nil {
				t.Fatal("hostile daemon OpenAPI input was accepted")
			}
		})
	}
	// A failing daemon contract publishes nothing.
	inputs := realInputs(t)
	inputs.daemonOpenAPI = strings.NewReader(inOperation(t, daemonContractText(t), "listEntries", "      x-halvo-scope: files.read\n", ""))
	root := outputFixture(t)
	if err := regenerate(root, func(stage *os.Root) error { return writeCatalogs(stage, inputs) }); err == nil {
		t.Fatal("an invalid daemon contract was generated")
	}
	assertPreviousOutput(t, root)
}

// TASK-0021 AC-2: the generator owns and stages the daemon outputs, and runs
// buf breaking against both baselines.
// AC: SPEC-0003 AC-01
func TestDaemonGenerationSteps(t *testing.T) {
	var owned []string
	for _, output := range ownedOutputs {
		owned = append(owned, output.path)
	}
	for _, want := range []string{"gen/daemonapi", "gen/datapath", "web/api-client/src/daemon-schema.ts"} {
		if !slices.Contains(owned, want) {
			t.Errorf("%s is not a generated output", want)
		}
	}
	var commands []string
	for _, s := range generationSteps("gen") {
		commands = append(commands, strings.Join(s.build(t.Context()).Args, " "))
	}
	for _, want := range []string{
		"oapi-codegen -config tools/gen/oapi-codegen-daemon.yaml contracts/openapi/daemon.yaml",
		"buf breaking --config tools/gen/buf.yaml --against tools/gen/breaking",
		"buf breaking --config tools/gen/buf.yaml --against tools/gen/breaking-spec0002",
		"openapi-typescript ../../contracts/openapi/daemon.yaml --output " + stagedDaemonSchemaTS,
	} {
		if !slices.ContainsFunc(commands, func(c string) bool { return strings.HasSuffix(c, want) }) {
			t.Errorf("no generation step %q", want)
		}
	}
	if !strings.HasSuffix(contractText(t, "tools/gen/oapi-codegen-daemon.yaml"), "output: gen/.codegen-stage/daemonapi/daemon.gen.go\n") {
		t.Error("the daemon oapi-codegen output is not staged")
	}
}

// TASK-0021 AC-2: the TS types and createDaemonClient.
// AC: SPEC-0003 AC-01
func TestGeneratedDaemonTS(t *testing.T) {
	schema := contractText(t, "web/api-client/src/daemon-schema.ts")
	for _, e := range datapath.Endpoints() {
		if !strings.Contains(schema, "    "+e.OperationID+": {") {
			t.Errorf("daemon-schema.ts lacks %s", e.OperationID)
		}
		if !strings.Contains(schema, "\""+e.Path+"\": {") {
			t.Errorf("daemon-schema.ts lacks %s", e.Path)
		}
	}
	for _, name := range []string{"EntryList: {", "FileOperation: {", "DownloadForm: {", "MoveResults: {", "DeleteResults: {"} {
		if !strings.Contains(schema, name) {
			t.Errorf("daemon-schema.ts lacks %s", name)
		}
	}
	index := contractText(t, "web/api-client/src/index.ts")
	for _, want := range []string{`from "./daemon-schema"`, "export function createDaemonClient(", `credentials: "omit"`} {
		if !strings.Contains(index, want) {
			t.Errorf("index.ts lacks %q", want)
		}
	}
}
