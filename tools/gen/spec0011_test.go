package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	activity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/shared/ids"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// SPEC-0011 AC-01 (TASK-0103): the 17 operations with their generated rule,
// access class, transfer annotation, owner task, error codes and bodies;
// the error codes and the permissions with their implications (D42).
// AC: SPEC-0011 AC-01
func TestSPEC0011OperationsAndCatalogs(t *testing.T) {
	if len(spec0011Manifest) != 17 || len(spec0011ErrorStatuses) != 11 || len(spec0011PermissionKeys) != 4 {
		t.Fatal("SPEC-0011 delta counts")
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	owners := map[string]int{}
	for _, op := range spec0011Manifest {
		owners[op.Owner]++
		rules := permissions.OperationRules(op.ID)
		codes, ok := apierrors.OperationErrors(op.ID)
		if len(rules) != 1 || rules[0].Authenticated != op.Authenticated || rules[0].Method != op.Method || rules[0].Path != op.Path ||
			rules[0].Permission != op.Permission || rules[0].None || !ok || !slices.Equal(codes, withSpec0012Errors(op.ID, op.Errors)) {
			t.Errorf("%s generated rule/error drift: %+v %v", op.ID, rules, codes)
		}
		if class, ok := permissions.OperationClass(op.ID); !ok || string(class) != op.Class {
			t.Errorf("%s access class %q, want %q", op.ID, class, op.Class)
		}
		if permissions.TransferConflict(op.ID) != (op.Transfer == transferConflict) {
			t.Errorf("%s transfer annotation, want %s", op.ID, op.Transfer)
		}
		node := operationNode(t, paths, op.ID)
		if !strings.HasPrefix(lookup(node, "description").Value, op.Owner+" implements this SPEC-0011 operation") {
			t.Errorf("%s owner", op.ID)
		}
		success := lookup(lookup(node, "responses"), fmt.Sprint(op.Status))
		if success == nil {
			t.Fatalf("%s success %d", op.ID, op.Status)
		}
		for _, c := range []struct{ part, want string }{{"requestBody", op.Request}, {"response", op.Response}} {
			part := lookup(node, c.part)
			if c.part == "response" {
				part = success
			}
			schema := lookup(lookup(lookup(part, "content"), "application/json"), "schema")
			if c.want != "" && (lookup(schema, "$ref") == nil || lookup(schema, "$ref").Value != componentPrefix+c.want) {
				t.Errorf("%s %s schema, want %s", op.ID, c.part, c.want)
			}
			if c.want == "" && schema != nil {
				t.Errorf("%s unexpected %s body", op.ID, c.part)
			}
		}
	}
	if !maps.Equal(owners, map[string]int{"TASK-0105": 8, "TASK-0106": 9}) {
		t.Errorf("owners %v", owners)
	}
	for code, status := range spec0011ErrorStatuses {
		d, ok := apierrors.Describe(code)
		if !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) || strings.TrimSpace(d.Title) == "" {
			t.Errorf("%s = %+v", code, d)
		}
	}
	// D41(4): reused, not added.
	for _, code := range []apierrors.Code{"server_busy", "backup_repository_busy"} {
		if _, frozen := frozenErrorCodes(t)[string(code)]; !frozen {
			t.Errorf("%s must be an existing code", code)
		}
	}
	for _, key := range spec0011PermissionKeys {
		d, ok := permissions.Describe(key)
		if !ok || d.DescriptionEN == "" || d.DescriptionDE == "" {
			t.Errorf("%s = %+v", key, d)
		}
	}
	// D42 and SPEC-0010 § Permission implications.
	for key, want := range map[permissions.Permission]struct {
		implies    []permissions.Permission
		nodeScoped bool
		scope      permissions.Scope
		targets    []permissions.GrantTarget
	}{
		"admin.servers.transfer": {[]permissions.Permission{"admin.servers.read"}, true, permissions.AdminScope, []permissions.GrantTarget{"admin_role", "api_key"}},
		"admin.mounts.manage":    {[]permissions.Permission{"admin.mounts.read"}, false, permissions.AdminScope, []permissions.GrantTarget{"admin_role", "api_key"}},
		"admin.mounts.read":      {nil, false, permissions.AdminScope, []permissions.GrantTarget{"admin_role", "api_key"}},
		"server.mounts.update":   {nil, false, permissions.ServerScope, []permissions.GrantTarget{"admin_role", "api_key", "subuser"}},
	} {
		d, _ := permissions.Describe(key)
		if !slices.Equal(d.Implies, want.implies) || d.NodeScoped != want.nodeScoped || d.Scope != want.scope || !slices.Equal(d.GrantableTo, want.targets) {
			t.Errorf("%s = %+v", key, d)
		}
	}
	if got := permissions.Expand("admin.servers.transfer"); !slices.Contains(got, "admin.servers.read") {
		t.Errorf("admin.servers.transfer expands to %v", got)
	}
}

func frozenErrorCodes(t *testing.T) map[string]bool {
	t.Helper()
	entries, err := parseErrors(strings.NewReader(contractText(t, spec0010ErrorsFile)))
	if err != nil {
		t.Fatal(err)
	}
	return keySet(entries, func(e errorEntry) string { return e.Code })
}

// D29: every operation carries x-halvo-transfer; the conflict set is exactly
// the reviewed earlier operations plus the conflicting SPEC-0011 operations,
// each lists server_transferring, and no read is ever in conflict.
func TestSPEC0011TransferAnnotations(t *testing.T) {
	want := slices.Clone(spec0011ConflictOperations)
	for _, op := range slices.Concat(task0508Operations, task0509Operations, task0510Operations, task0511Operations, task0512Operations, task0514Operations, task0666Operations) {
		if op.Transfer == transferConflict {
			want = append(want, op.ID)
		}
	}
	for _, op := range task0450Manifest { // SPEC-0015 D38, D39 (TASK-0450)
		if op.Transfer == transferConflict {
			want = append(want, op.ID)
		}
	}
	for _, op := range spec0011Manifest {
		if op.Transfer == transferConflict {
			want = append(want, op.ID)
		}
	}
	slices.Sort(want)
	if got := permissions.TransferConflictOperations(); !slices.Equal(got, want) {
		t.Errorf("conflict set %v, want %v", got, want)
	}
	operations, err := validateOpenAPIText(t, contractText(t, "contracts/openapi/panel.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range operations {
		if op.Transfer != transferConflict && op.Transfer != transferAllowed {
			t.Errorf("%s: x-halvo-transfer %q", op.ID, op.Transfer)
		}
		conflict := op.Transfer == transferConflict
		if conflict != slices.Contains(op.Errors, "server_transferring") && op.ID != "startServerTransfer" {
			t.Errorf("%s: server_transferring is listed exactly by conflict operations", op.ID)
		}
		if conflict && (op.Method == "GET" || op.Method == "HEAD") {
			t.Errorf("%s: a read in conflict", op.ID)
		}
		if conflict != permissions.TransferConflict(op.ID) {
			t.Errorf("%s: generated TransferConflict drift", op.ID)
		}
	}
	// D29: reads, the console read and subuser management work during a
	// transfer; cancel, revert and the batch routes act on the transfer.
	for _, id := range []string{"getServer", "createConsoleToken", "getSftpDetails", "createSubuser", "updateSubuser", "deleteSubuser", "cancelServerTransfer", "revertServerTransfer", "createTransferBatch", "cancelTransferBatch"} {
		if permissions.TransferConflict(id) {
			t.Errorf("%s must be allowed during a transfer", id)
		}
	}
	// A second transfer is refused (D29); a batch names the server instead.
	if !permissions.TransferConflict("startServerTransfer") {
		t.Error("startServerTransfer is a conflict operation")
	}
	if codes, _ := apierrors.OperationErrors("createTransferBatch"); !slices.Contains(codes, "transfer_exists") {
		t.Error("createTransferBatch lacks transfer_exists")
	}
	if codes, _ := apierrors.OperationErrors("cancelServerTransfer"); !slices.Contains(codes, "transfer_committing") {
		t.Error("cancelServerTransfer lacks transfer_committing (D9)")
	}
}

func TestAttackSPEC0011TransferAnnotationValidator(t *testing.T) {
	base := contractText(t, "contracts/openapi/panel.yaml")
	for _, tc := range []struct{ name, text, want string }{
		{"missing annotation", inOperation(t, base, "powerServer", "      x-halvo-transfer: conflict\n", ""), "powerServer: missing x-halvo-transfer"},
		{"unknown value", inOperation(t, base, "getServerTransfer", "x-halvo-transfer: allowed", "x-halvo-transfer: ignored"), "must be conflict or allowed"},
		{"boolean value", inOperation(t, base, "getServerTransfer", "x-halvo-transfer: allowed", "x-halvo-transfer: true"), "must be conflict or allowed"},
		{"conflict on a read", inOperation(t, base, "getServerTransfer", "x-halvo-transfer: allowed", "x-halvo-transfer: conflict"), "a safe method is never in the transfer conflict state"},
		{"conflict without its code", inOperation(t, base, "setServerMounts", "server_transferring, ", ""), `shared code "server_transferring"`},
		{"misspelled extension", inOperation(t, base, "setServerMount", "x-halvo-transfer: conflict", "x-halvo-transfers: conflict"), "unknown extension"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			operations, err := validateOpenAPIText(t, tc.text)
			if err == nil {
				err = checkTransferAnnotations(operations)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// D23, D39–D41: the NodeLink v1.9 numbers and messages, the node binding of
// every new command (S-04), the secrets and bounds (S-07, S-13); no version
// constant is bumped here (TASK-0105, TASK-0107).
func TestSPEC0011NodeLinkNumbers(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	field := func(message string, number protoreflect.FieldNumber) protoreflect.FieldDescriptor {
		t.Helper()
		m := file.Messages().ByName(protoreflect.Name(message))
		if m == nil {
			t.Fatalf("missing %s", message)
		}
		return m.Fields().ByNumber(number)
	}
	for _, c := range []struct {
		message string
		number  protoreflect.FieldNumber
		name    protoreflect.Name
		kind    protoreflect.Kind
		target  protoreflect.Name // message or enum type
		list    bool
	}{
		{"Command", 40, "prepare_transfer_in", protoreflect.MessageKind, "PrepareTransferIn", false},
		{"Command", 41, "transfer_out", protoreflect.MessageKind, "TransferOut", false},
		{"Command", 42, "commit_transfer_in", protoreflect.MessageKind, "CommitTransferIn", false},
		{"Command", 43, "cancel_transfer", protoreflect.MessageKind, "CancelTransfer", false},
		{"CommandResult", 14, "prepare_transfer_in", protoreflect.MessageKind, "PrepareTransferInOutcome", false},
		{"CommandResult", 15, "commit_transfer_in", protoreflect.MessageKind, "CommitTransferInOutcome", false},
		{"CommandResult", 16, "transfer_out", protoreflect.MessageKind, "TransferOutOutcome", false},
		{"CommandResult", 17, "cancel_transfer", protoreflect.MessageKind, "CancelTransferOutcome", false},
		{"ConnectRequest", 22, "transfer_progress", protoreflect.MessageKind, "TransferProgress", false},
		{"HelloRequest", 14, "data_tls_spki_sha256", protoreflect.BytesKind, "", false},
		{"TransferOut", 6, "target_spki_sha256", protoreflect.BytesKind, "", false},
		{"ServerSpec", 24, "mounts", protoreflect.MessageKind, "Mount", true},
		{"StartOutcome", 7, "skipped_mounts", protoreflect.MessageKind, "SkippedMount", true},
		{"CancelTransferOutcome", 1, "state", protoreflect.EnumKind, "CancelTransferState", false},
		{"PrepareTransferIn", 10, "repository", protoreflect.MessageKind, "RepositoryAccess", false},
	} {
		f := field(c.message, c.number)
		if f == nil || f.Name() != c.name || f.Kind() != c.kind || f.IsList() != c.list {
			t.Errorf("%s.%d = %v", c.message, c.number, f)
			continue
		}
		switch c.kind {
		case protoreflect.MessageKind:
			if f.Message().Name() != c.target {
				t.Errorf("%s.%s type %s", c.message, c.name, f.Message().Name())
			}
		case protoreflect.EnumKind:
			if f.Enum().Name() != c.target {
				t.Errorf("%s.%s type %s", c.message, c.name, f.Enum().Name())
			}
		}
	}
	for _, oneof := range []struct {
		message, oneof string
		numbers        []protoreflect.FieldNumber
	}{{"Command", "action", []protoreflect.FieldNumber{40, 41, 42, 43}}, {"ConnectRequest", "msg", []protoreflect.FieldNumber{22}}} {
		for _, n := range oneof.numbers {
			if o := field(oneof.message, n).ContainingOneof(); o == nil || string(o.Name()) != oneof.oneof {
				t.Errorf("%s.%d is not in oneof %s", oneof.message, n, oneof.oneof)
			}
		}
	}
	state := file.Enums().ByName("CancelTransferState").Values()
	for number, name := range map[protoreflect.EnumNumber]protoreflect.Name{0: "CANCEL_TRANSFER_STATE_UNSPECIFIED", 1: "CANCEL_TRANSFER_STATE_STAGING", 2: "CANCEL_TRANSFER_STATE_PUBLISHED", 3: "CANCEL_TRANSFER_STATE_UNKNOWN"} {
		if v := state.ByNumber(number); v == nil || v.Name() != name {
			t.Errorf("CancelTransferState %d", number)
		}
	}
	if state.Len() != 4 {
		t.Errorf("CancelTransferState has %d values (D37: staging|published|unknown)", state.Len())
	}
	// D41(1): SPEC-0012 continues at Command 44, CommandResult 18 and
	// ConnectRequest 23 (TestSPEC0012NodeLinkNumbers), SPEC-0013 D28 at
	// ServerSpec 25–26 (TestSPEC0013NodeLinkNumbers), SPEC-0014 D55 at
	// ServerSpec 27–29 and ConnectRequest 25–26 (TestSPEC0014NodeLinkNumbers).
	for message, highest := range map[string]protoreflect.FieldNumber{"Command": task0415CommandHighest, "CommandResult": 18, "ConnectRequest": 26, "HelloRequest": 14 + spec0012D58HelloFieldCount, "ServerSpec": 29, "StartOutcome": 7} {
		m := file.Messages().ByName(protoreflect.Name(message))
		top := protoreflect.FieldNumber(0)
		for i := range m.Fields().Len() {
			top = max(top, m.Fields().Get(i).Number())
		}
		// SPEC-0015 D35 (TASK-0350): a lower bound. Later fields are their
		// specs' to check; a removed or renumbered field fails buf breaking.
		if top < highest {
			t.Errorf("%s highest field %d, want at least %d", message, top, highest)
		}
	}
	text := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	// S-04: every new command documents its node binding.
	for _, binding := range []string{
		"PrepareTransferIn prepare_transfer_in = 40;",
		"TransferOut transfer_out = 41;",
		"CommitTransferIn commit_transfer_in = 42;",
		"CancelTransfer cancel_transfer = 43;",
	} {
		i := strings.Index(text, binding)
		if i < 0 {
			t.Fatalf("missing %s", binding)
		}
		lines := strings.Split(text[:i], "\n")
		var comment []string
		for j := len(lines) - 2; j >= 0 && strings.HasPrefix(strings.TrimSpace(lines[j]), "//"); j-- {
			comment = append([]string{strings.TrimPrefix(strings.TrimSpace(lines[j]), "// ")}, comment...)
		}
		joined := strings.Join(comment, " ")
		if !strings.Contains(joined, "sent only on transfer.") && !strings.Contains(joined, "accepted only from the node it was sent") {
			t.Errorf("%s: no node binding documented: %q", binding, joined)
		}
	}
	flat := regexp.MustCompile(`\n[ \t]*// ?`).ReplaceAllString(text, " ")
	for _, requirement := range []string{
		"SPEC-0011 D39 ships v1.9",
		"exactly 32 bytes; the daemon sends a new Hello after every certificate change",
		"a secret on both sides, never logged (S-13)",
		"(credential and password are secrets, never logged, S-13)",
		"safehttp.PinnedPeer(ctx, target_url, target_spki_sha256)",
		"repeated Mount mounts = 24;",
		"≤ 32 admin-defined mounts",
		"≤ 32, one per refused mount",
		"≤ 255 bytes per segment, ≤ 4096 bytes in total",
		"every segment at most 255 bytes and the whole path at most 4096 bytes",
		"C1 U+0080–U+009F",
		"an unsigned 64-bit big-endian value in 0–9223372036854775807",
		"supersedes SPEC-0002's \"no mounts\"",
		// D47(1)–(3), (5).
		"so restic check runs before verified",
		"never persisted in plaintext",
		"open exactly one request",
		"never needs a second token",
		"a separate repository staging directory for --backups-dir",
		"spaces, non-ASCII names and dot-prefixed names are allowed",
	} {
		if !strings.Contains(flat, requirement) {
			t.Errorf("proto lacks %q", requirement)
		}
	}
	if strings.Count(text, "≤ 255 bytes per segment, ≤ 4096 bytes in total") != 2 {
		t.Error("both mount paths are bounded per segment and in total (D47(5))")
	}
}

// containsKey reports whether a YAML tree has a mapping key name.
func containsKey(n *yaml.Node, name string) bool {
	if n == nil {
		return false
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			if n.Content[i].Value == name {
				return true
			}
		}
	}
	for _, c := range n.Content {
		if containsKey(c, name) {
			return true
		}
	}
	return false
}

// S-07: mounts ≤ 32, batch ≤ 100, mount path segments ≤ 255 bytes and paths
// ≤ 4096 bytes (D47(5)), lists bounded.
func TestSPEC0011SchemaBounds(t *testing.T) {
	schemas := lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas")
	prop := func(schema, name string) *yaml.Node {
		t.Helper()
		p := lookup(lookup(lookup(schemas, schema), "properties"), name)
		if p == nil {
			t.Fatalf("%s.%s missing", schema, name)
		}
		return p
	}
	for _, c := range []struct {
		schema, property string
		maxItems         string
	}{
		{"ServerMountsUpdate", "mount_ids", "32"},
		{"TransferBatchCreate", "server_ids", "100"},
		{"TransferBatch", "transfers", "100"},
		{"TransferList", "data", "100"},
		{"MountList", "data", "100"},
		{"ServerMountList", "data", "256"},
		{"Mount", "node_ids", "256"},
		{"Mount", "egg_ids", "256"},
		{"MountCreate", "node_ids", "256"},
		{"MountUpdate", "egg_ids", "256"},
	} {
		if got := lookup(prop(c.schema, c.property), "maxItems"); got == nil || got.Value != c.maxItems {
			t.Errorf("%s.%s maxItems, want %s", c.schema, c.property, c.maxItems)
		}
	}
	// D16, D32, D47(5): UTF-8 names, normalized segments, every segment at
	// most 255 bytes, the path at most 4096 bytes. The schema bounds
	// characters (255 per segment, 4096 in total); the byte counts are the
	// handlers' (a 128 × "é" segment matches the pattern but is 256 bytes).
	long := strings.Repeat("a", 128) + "/" + strings.Repeat("b", 128) // two valid segments, > 255 bytes in total
	seg255, seg256 := strings.Repeat("s", 255), strings.Repeat("s", 256)
	for name, c := range map[string]struct{ accept, refuse []string }{
		"MountSourcePath": {
			accept: []string{"/srv/halvo/mounts/maps", "/srv/halvo/mounts/.cache", "/srv/halvo/mounts/café", "/srv/halvo/mounts/shared data", "/srv/...", "/srv/..x",
				"/" + long, "/srv/" + seg255, "/srv/." + seg255[1:], "/srv/.." + seg255[2:], "/srv/" + strings.Repeat("é", 128)},
			refuse: []string{"srv/maps", "/", "/srv/../etc", "/srv/./x", "/srv/..", "/srv/.", "/srv//x", "/srv/x/", "/srv/a\x00b", "/srv/a\nb", "/srv/a\x7fb",
				"/srv/a\u0085b", "/srv/a\u009fb", "/srv/" + seg256, "/srv/." + seg256[1:]},
		},
		"MountTargetPath": {
			// SPEC-0017 D6 (TASK-0513): targets outside /mnt/ are valid paths; the
			// denylist is a rule of the panel and the daemon (TestTASK0513MountTargets).
			accept: []string{"/mnt/maps", "/mnt/shared data", "/mnt/.cache", "/mnt/données", "/mnt/" + long, "/mnt/" + seg255, "/mnt", "/home/container/x", "/data/maps"},
			refuse: []string{"mnt/maps", "/", "/mnt/", "/mnt/..", "/mnt/../etc", "/mnt//a", "/mnt/a/", "/mnt/a\u0085", "/mnt/" + seg256},
		},
	} {
		s := lookup(schemas, name)
		description := strings.Join(strings.Fields(lookup(s, "description").Value), " ")
		if lookup(s, "maxLength").Value != "4096" || !strings.Contains(description, "255") || !strings.Contains(description, "4096 bytes in total") {
			t.Errorf("%s: per-segment 255 and total 4096 bounds", name)
		}
		re, err := regexp.Compile(lookup(s, "pattern").Value)
		if err != nil {
			t.Fatalf("%s pattern: %v", name, err)
		}
		for _, p := range c.accept {
			if !re.MatchString(p) {
				t.Errorf("%s refuses the safe path %q (D47(5))", name, p)
			}
		}
		for _, p := range c.refuse {
			if re.MatchString(p) {
				t.Errorf("%s accepts %q", name, p)
			}
		}
	}
	// No client-visible schema carries a host path (T-P04).
	for _, name := range []string{"ServerMount", "ServerMountList", "Transfer", "TransferBatch"} {
		if containsKey(lookup(schemas, name), "source_path") {
			t.Errorf("%s exposes a host path", name)
		}
	}
	if s := lookup(lookup(schemas, "Server"), "required"); slices.Contains(names(s), "transferring") {
		t.Error("Server.transferring stays optional (additive)")
	}
	// D26; D51 (TASK-0511) adds the selection to a single transfer only.
	for schema, selection := range map[string]bool{"TransferCreate": true, "TransferBatchCreate": false} {
		if lookup(lookup(lookup(schemas, schema), "properties"), "take_node_local_repository") == nil || (lookup(lookup(lookup(schemas, schema), "properties"), "take_backup_ids") != nil) != selection {
			t.Errorf("%s: take_node_local_repository (D26) and take_backup_ids %v (D51)", schema, selection)
		}
	}
}

// D4, D30, D35(3), D44: the transfer stream endpoint documents its scope,
// token binding, measured-size header and body bound; scope transfer exists
// only there; it is a peer endpoint, not part of the browser File API.
func TestSPEC0011DaemonStream(t *testing.T) {
	ep, ok := func() (datapath.Endpoint, bool) {
		for _, e := range datapath.PeerEndpoints() {
			if e.OperationID == "streamTransfer" {
				return e, true
			}
		}
		return datapath.Endpoint{}, false
	}()
	if !ok || ep.Method != "POST" || ep.Path != "/api/transfers/{transfer_id}/stream" || ep.Scope != datapath.ScopeTransfer || len(ep.Perms) != 0 || ep.RouteClass != datapath.RouteTransfer || ep.CredentialFormField != "" {
		t.Fatalf("streamTransfer = %+v", ep)
	}
	if _, inFileAPI := datapath.Lookup("streamTransfer"); inFileAPI {
		t.Error("streamTransfer is in the browser File API")
	}
	for _, code := range []apierrors.Code{"transfer_target_insufficient", "transfer_verification_failed", "not_implemented", "token_invalid", "archive_limit_exceeded"} {
		if !slices.Contains(ep.Errors, code) {
			t.Errorf("streamTransfer lacks %s", code)
		}
	}
	document, err := loadOpenAPI([]byte(daemonContractText(t)))
	if err != nil {
		t.Fatal(err)
	}
	op := operationNode(t, lookup(document, "paths"), "streamTransfer")
	description := lookup(op, "description").Value
	for _, requirement := range []string{
		"exactly transfer", "aud = this node", "srv = the claimed server", "jti = the PrepareTransferIn.token_jti",
		"tokens.DataPathLifetime", "checked at request start only", "PinnedPeer", "any Origin is refused",
		// D47(2): one request per attempt, framed sections, no renewal.
		"Exactly one request per attempt", "only once per attempt (409 conflict)", "no second request and no token renewal",
		`magic "HALVOSEC"`, "[9] kind 1 = data or 2 = repository", "[16:24] the exact bytes", "nothing after the last section",
		// D47(3), D44: separate staging and limits per section.
		"server's data quota", "backup repository budget (backup_local_max_bytes)", "separate repository staging directory",
		"Per section the decompressed tar", "64 KiB of header allowance per entry",
		// D26, D47(1): restic check with the claim's repository access.
		"restic check with PrepareTransferIn.repository",
		// The size field (re-check R2).
		"as an unsigned 64-bit big-endian integer", "Size range: 0–9223372036854775807",
		"a larger value is 422 validation_failed before any admission, conversion, allowance arithmetic or extraction",
		"the data size is at most the server's disk limit", "the repository size at most the node's backup_local_max_bytes",
		"checked arithmetic that saturates at 9223372036854775807 and never wraps",
		"any kind other than 1 or 2", "non-zero reserved bytes", "out of order", "any byte after the last section's member",
	} {
		if !strings.Contains(description, requirement) {
			t.Errorf("streamTransfer description lacks %q", requirement)
		}
	}
	// D47(2): the request has no per-section parameter; sizes travel in the
	// section headers of the one body.
	if parameters := lookup(op, "parameters"); len(parameters.Content) != 1 || lookup(parameters.Content[0], "name").Value != "transfer_id" {
		t.Error("streamTransfer takes only the transfer_id path parameter")
	}
	base := daemonContractText(t)
	for _, tc := range []struct{ name, text, want string }{
		{"transfer scope on a server route", inOperation(t, base, "listEntries", "x-halvo-scope: files.read\n", "x-halvo-scope: transfer\n"), "scope transfer is exactly POST"},
		{"files scope on the stream", inOperation(t, base, "streamTransfer", "x-halvo-scope: transfer\n", "x-halvo-scope: files.write\n"), "scope transfer is exactly POST"},
		{"stream renamed", inOperation(t, base, "streamTransfer", "operationId: streamTransfer\n", "operationId: receiveTransfer\n"), "scope transfer is exactly POST"},
		{"stream on another path", replaceOnce(t, base, "  /api/transfers/{transfer_id}/stream:\n", "  /api/transfers/{transfer_id}/upload:\n"), "is outside"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateDaemonText(t, tc.text); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// The generated strict server carries the stream's path and raw framed body
// (TASK-0107 implements it on the transfer route class).
func TestSPEC0011StreamRoundTrip(t *testing.T) {
	fixture := &roundTripFixture{got: map[string]any{}}
	server := httptest.NewServer(daemonapi.Handler(daemonapi.NewStrictHandler(fixture, nil)))
	t.Cleanup(server.Close)
	transfer := ids.New(ids.Transfer)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/api/transfers/"+transfer+"/stream", bytes.NewReader([]byte("HALVOSEC framed sections")))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	want := struct {
		Request daemonapi.StreamTransferRequestObject
		Body    string
	}{daemonapi.StreamTransferRequestObject{TransferId: transfer}, "HALVOSEC framed sections"}
	if res.StatusCode != http.StatusNoContent || !reflect.DeepEqual(fixture.got["streamTransfer"], want) {
		t.Fatalf("%d %#v", res.StatusCode, fixture.got["streamTransfer"])
	}
}

// D41(5) and SPEC-0008 D14: the two settings keys; the frozen SPEC-0010 keys
// unchanged.
func TestSPEC0011Settings(t *testing.T) {
	if d, ok := settings.Describe(settings.TransfersConcurrency); !ok || d.Type != "int" || fmt.Sprint(d.Default) != "2" || d.Min != 1 || d.Max != 10 || d.Secret || d.RootOnly {
		t.Errorf("transfers.concurrency = %+v", d)
	}
	if d, ok := settings.Describe(settings.MailNotifyTransferFinished); !ok || d.Type != "bool" || d.Default != true || d.Secret {
		t.Errorf("mail.notify.transfer_finished = %+v", d)
	}
	frozen, err := parseSettings(strings.NewReader(contractText(t, spec0010Baseline+"/settings.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	// The frozen SPEC-0011 tree (TASK-0103); TestSPEC0012Settings pins the
	// current catalog against it.
	current, err := parseSettings(strings.NewReader(contractText(t, spec0011Baseline+"/settings.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	now := map[string]settingEntry{}
	for _, e := range current {
		now[e.Key] = e
	}
	for _, e := range frozen {
		a, _ := json.Marshal(e)
		b, _ := json.Marshal(now[e.Key])
		if string(a) != string(b) {
			t.Errorf("frozen SPEC-0010 key %s changed", e.Key)
		}
	}
	if len(current) != len(frozen)+spec0011SettingCount {
		t.Errorf("%d settings, want %d + %d", len(current), len(frozen), spec0011SettingCount)
	}
}

// D13, D42: the ten events with their subjects, emitter and mail; the new
// subject types and prefixes; the frozen SPEC-0010 events unchanged; the only
// new not_recorded operation is the daemon stream (the panel records the
// transfer events from the command results), every new panel write records.
func TestSPEC0011ActivityDelta(t *testing.T) {
	baseline, err := parseActivityCatalog(strings.NewReader(contractText(t, spec0010Baseline+"/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	// The frozen SPEC-0011 tree (TASK-0103); TestSPEC0012ActivityDelta pins
	// the current catalog against it.
	current, err := parseActivityCatalog(strings.NewReader(contractText(t, spec0011Baseline+"/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	if len(spec0011Events) != spec0011EventCount || len(current.Events) != len(baseline.Events)+spec0011EventCount {
		t.Fatalf("%d events, want %d + %d", len(current.Events), len(baseline.Events), spec0011EventCount)
	}
	now := map[string]activityEntry{}
	for _, e := range current.Events {
		now[e.Name] = e
	}
	for _, e := range baseline.Events {
		a, _ := json.Marshal(e)
		b, _ := json.Marshal(now[e.Name])
		if string(a) != string(b) {
			t.Errorf("frozen event %s changed", e.Name)
		}
	}
	for name, want := range spec0011Events {
		e, ok := now[name]
		mail := ""
		if ok && e.Mail != nil {
			mail = *e.Mail
		}
		if !ok || !slices.Equal(e.Subjects, want.subjects) || e.EmittedBy != want.emittedBy || mail != want.mail || e.NodeAllowed || !e.Webhook {
			t.Errorf("%s = %+v", name, e)
		}
		d, ok := activity.Describe(activity.Name(name))
		if !ok || d.Mail != want.mail {
			t.Errorf("generated %s = %+v", name, d)
		}
	}
	if !slices.Contains(activityMailTemplates, "transfer_finished") {
		t.Error("transfer_finished is a notification template (D42)")
	}
	for subject, prefix := range map[string]ids.Prefix{"transfer": ids.Transfer, "transfer_batch": ids.TransferBatch, "mount": ids.Mount} {
		if got, ok := activity.SubjectPrefix(subject); !ok || got != string(prefix) {
			t.Errorf("subject %s prefix %q", subject, got)
		}
	}
	wantNotRecorded := append(slices.Clone(baseline.NotRecorded), "streamTransfer")
	slices.Sort(wantNotRecorded)
	if !slices.Equal(current.NotRecorded, wantNotRecorded) {
		t.Errorf("not_recorded %v, want the frozen list plus streamTransfer", current.NotRecorded)
	}
}

// D39: the contract is additive to the frozen SPEC-0010 tree (TASK-0090),
// and dropping or changing a frozen operation is refused.
func TestAttackSPEC0011FrozenBaseline(t *testing.T) {
	base, err := loadBaseline(baselineInputs{
		openAPI:     strings.NewReader(contractText(t, spec0010OpenAPIFile)),
		errors:      strings.NewReader(contractText(t, spec0010ErrorsFile)),
		permissions: strings.NewReader(contractText(t, spec0010PermissionsFile)),
	})
	if err != nil {
		t.Fatal(err)
	}
	load := func(openAPI string) *contractState {
		t.Helper()
		state, err := loadBaseline(baselineInputs{
			openAPI:     strings.NewReader(openAPI),
			errors:      strings.NewReader(contractText(t, "contracts/errors.yaml")),
			permissions: strings.NewReader(contractText(t, "contracts/permissions.yaml")),
		})
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	text := contractText(t, "contracts/openapi/panel.yaml")
	if err := checkAdditive(base, load(text)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, text, want string }{
		{"frozen code dropped", inOperation(t, text, "powerServer", "server_installing, ", ""), "no longer lists the error code server_installing"},
		{"frozen permission changed", inOperation(t, text, "updateRole", "x-halvo-permission: admin.roles.manage", "x-halvo-permission: admin.servers.transfer"), "updateRole changed its security or permission"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkAdditive(base, load(tc.text)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	daemon, err := loadDaemonContract(strings.NewReader(contractText(t, spec0010Baseline+"/openapi/daemon.yaml")), base.errors, keySet(base.errors, func(e errorEntry) string { return e.Code }))
	if err != nil {
		t.Fatal(err)
	}
	current, err := validateDaemonText(t, daemonContractText(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkDaemonAdditive(daemon, current); err != nil {
		t.Fatal(err)
	}
}

// The SPEC-0010 baseline is integration/m5's contract tree after TASK-0090
// (dce7622).
func TestSPEC0010BaselineHashes(t *testing.T) {
	var hashes map[string]string
	if err := json.Unmarshal([]byte(contractText(t, "tools/gen/testdata/spec0010-baseline-hashes.json")), &hashes); err != nil {
		t.Fatal(err)
	}
	if len(hashes) != 8 {
		t.Fatalf("%d pinned baseline files, want 8", len(hashes))
	}
	for file, want := range hashes {
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(contractText(t, spec0010Baseline+"/"+file)))); got != want {
			t.Errorf("%s hash %s, want %s", file, got, want)
		}
	}
}

// SPEC-0011 adds no access class: every new operation uses application or
// client.
func TestSPEC0011AccessMatrixUnchanged(t *testing.T) {
	if withoutSpec0012AccessClass(t, contractText(t, accessSource)) != contractText(t, spec0010Baseline+"/access.yaml") {
		t.Error("contracts/access.yaml changed")
	}
}
