package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	activity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// SPEC-0012 AC-01 (TASK-0111): the 16 operations with their generated rule,
// access class, owner task, error codes and bodies; the error codes and the
// permissions with their implication (D47(6)).
// AC: SPEC-0012 AC-01
func TestSPEC0012OperationsAndCatalogs(t *testing.T) {
	if len(spec0012Manifest) != 16 || len(spec0012ErrorStatuses) != 18 || len(spec0012PermissionKeys) != 2 {
		t.Fatal("SPEC-0012 delta counts")
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	owners := map[string]int{}
	for _, op := range spec0012Manifest {
		owners[op.Owner]++
		rules := permissions.OperationRules(op.ID)
		codes, ok := apierrors.OperationErrors(op.ID)
		if len(rules) != 1 || rules[0].Authenticated != op.Authenticated || rules[0].Method != op.Method || rules[0].Path != op.Path ||
			rules[0].Permission != op.Permission || rules[0].None != (op.Permission == "") || !ok || !slices.Equal(codes, op.Errors) {
			t.Errorf("%s generated rule/error drift: %+v %v", op.ID, rules, codes)
		}
		if class, ok := permissions.OperationClass(op.ID); !ok || string(class) != op.Class {
			t.Errorf("%s access class %q, want %q", op.ID, class, op.Class)
		}
		// SPEC-0011 D29: nothing of SPEC-0012 changes a server.
		if op.Transfer != transferAllowed || permissions.TransferConflict(op.ID) {
			t.Errorf("%s is in the transfer conflict state", op.ID)
		}
		node := operationNode(t, paths, op.ID)
		if !strings.HasPrefix(lookup(node, "description").Value, "SPEC-0012") {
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
	if !maps.Equal(owners, map[string]int{"TASK-0114": 5, "TASK-0116": 11}) {
		t.Errorf("owners %v", owners)
	}
	for code, status := range spec0012ErrorStatuses {
		d, ok := apierrors.Describe(code)
		if !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) || strings.TrimSpace(d.Title) == "" {
			t.Errorf("%s = %+v", code, d)
		}
	}
	// D47(6) and SPEC-0010 § Permission implications: node-independent.
	for key, want := range map[permissions.Permission][]permissions.Permission{
		"admin.updates.read":   nil,
		"admin.updates.manage": {"admin.updates.read"},
	} {
		d, ok := permissions.Describe(key)
		if !ok || !slices.Equal(d.Implies, want) || d.NodeScoped || d.Scope != permissions.AdminScope || d.Group != "updates" ||
			!slices.Equal(d.GrantableTo, []permissions.GrantTarget{"admin_role", "api_key"}) || d.DescriptionEN == "" || d.DescriptionDE == "" {
			t.Errorf("%s = %+v", key, d)
		}
	}
	if got := permissions.Expand("admin.updates.manage"); !slices.Contains(got, "admin.updates.read") {
		t.Errorf("admin.updates.manage expands to %v", got)
	}
	// D10, D15: starting an update needs sudo mode, so no application key.
	for _, id := range []string{"startPanelUpdate", "startNodeUpdates"} {
		codes, _ := apierrors.OperationErrors(id)
		for _, code := range append([]apierrors.Code{"sudo_required", "api_key_not_allowed", "update_in_progress"}, spec0012VerifierCodes...) {
			if !slices.Contains(codes, code) {
				t.Errorf("%s lacks %s", id, code)
			}
		}
	}
	if codes, _ := apierrors.OperationErrors("startNodeUpdates"); !slices.Contains(codes, "update_panel_first") {
		t.Error("startNodeUpdates lacks update_panel_first (D17)")
	}
	if codes, _ := apierrors.OperationErrors("startPanelUpdate"); !slices.Contains(codes, "update_preflight_failed") || !slices.Contains(codes, "feature_unavailable") {
		t.Error("startPanelUpdate lacks the preflight and disabled self-update codes (D9, D11, D14)")
	}
	// D45(10): the mail delivery status route.
	if rules := permissions.OperationRules("getMailDeliveryStatus"); len(rules) != 1 || rules[0].Method != "GET" || rules[0].Path != "/api/application/settings/mail/status" || rules[0].Permission != permissions.AdminSettingsRead {
		t.Errorf("getMailDeliveryStatus = %+v", rules)
	}
}

// D28, D41: the v1.9 amendment's numbers and messages; S-04: UpdateDaemon is
// node-bound and carries no URL, only the run and the version.
func TestSPEC0012NodeLinkNumbers(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	message := func(name string) protoreflect.MessageDescriptor {
		t.Helper()
		m := file.Messages().ByName(protoreflect.Name(name))
		if m == nil {
			t.Fatalf("missing %s", name)
		}
		return m
	}
	for _, c := range []struct {
		message, oneof string
		number         protoreflect.FieldNumber
		name, target   protoreflect.Name
	}{
		{"Command", "action", 44, "update_daemon", "UpdateDaemon"},
		{"CommandResult", "", 18, "update_daemon", "UpdateDaemonOutcome"},
		{"ConnectRequest", "msg", 23, "update_status", "UpdateStatus"},
	} {
		f := message(c.message).Fields().ByNumber(c.number)
		if f == nil || f.Name() != c.name || f.Kind() != protoreflect.MessageKind || f.Message().Name() != c.target || f.IsList() {
			t.Errorf("%s.%d = %v", c.message, c.number, f)
			continue
		}
		if o := f.ContainingOneof(); (c.oneof == "") != (o == nil) || (o != nil && string(o.Name()) != c.oneof) {
			t.Errorf("%s.%s oneof %v, want %q", c.message, c.name, o, c.oneof)
		}
	}
	// SPEC-0014 D55 continues ConnectRequest at 25–26 (TestSPEC0014NodeLinkNumbers).
	for name, want := range map[string]protoreflect.FieldNumber{"Command": task0415CommandHighest, "CommandResult": 18, "ConnectRequest": 26, "HelloRequest": 14 + spec0012D58HelloFieldCount} {
		m := message(name)
		top := protoreflect.FieldNumber(0)
		for i := range m.Fields().Len() {
			top = max(top, m.Fields().Get(i).Number())
		}
		// SPEC-0015 D35 (TASK-0350): a lower bound. Later fields are their
		// specs' to check; a removed or renumbered field fails buf breaking.
		if top < want {
			t.Errorf("%s highest field %d, want at least %d", name, top, want)
		}
	}
	// S-04 (T-K05): the only values that cross are the run and the version.
	for name, want := range map[string][]string{
		"UpdateDaemon":        {"run_id", "version", "channel"},
		"UpdateStatus":        {"run_id", "version", "phase", "bytes_done", "bytes_total"},
		"UpdateDaemonOutcome": {"run_id", "from_version", "to_version", "phase_reached", "failed_phase", "detail"},
	} {
		if got := fieldNames(message(name)); !slices.Equal(got, want) {
			t.Errorf("%s fields %v, want %v", name, got, want)
		}
	}
	channel := message("UpdateDaemon").Fields().ByName("channel")
	if channel.Number() != 3 || channel.Kind() != protoreflect.EnumKind || channel.Enum().Name() != "ReleaseChannel" {
		t.Errorf("UpdateDaemon.channel = %v", channel)
	}
	channels := file.Enums().ByName("ReleaseChannel").Values()
	if channels.Len() != 3 || channels.ByNumber(1).Name() != "RELEASE_CHANNEL_STABLE" || channels.ByNumber(2).Name() != "RELEASE_CHANNEL_BETA" {
		t.Error("ReleaseChannel is UNSPECIFIED, STABLE, BETA (D49(2))")
	}
	phases := file.Enums().ByName("UpdatePhase").Values()
	for number, name := range map[protoreflect.EnumNumber]protoreflect.Name{
		0: "UPDATE_PHASE_UNSPECIFIED", 1: "UPDATE_PHASE_FETCHING", 2: "UPDATE_PHASE_VERIFYING", 3: "UPDATE_PHASE_STAGED",
		4: "UPDATE_PHASE_INSTALLING", 5: "UPDATE_PHASE_RESTARTING", 6: "UPDATE_PHASE_CHECKING", 7: "UPDATE_PHASE_SUCCEEDED",
		8: "UPDATE_PHASE_ROLLING_BACK", 9: "UPDATE_PHASE_ROLLED_BACK", 10: "UPDATE_PHASE_ROLLBACK_FAILED",
	} {
		if v := phases.ByNumber(number); v == nil || v.Name() != name {
			t.Errorf("UpdatePhase %d", number)
		}
	}
	if phases.Len() != 11 {
		t.Errorf("UpdatePhase has %d values", phases.Len())
	}
	text := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	flat := regexp.MustCompile(`\n[ \t]*// ?`).ReplaceAllString(text, " ")
	for _, requirement := range []string{
		// S-04: node binding of the command, its result and the samples.
		"sent only on the stream of the node the run belongs to (S-04); its result and update_status are accepted only from that node.",
		"accepted only for a run the panel sent to this node (S-04)",
		// D15: the daemon picks its own release URL.
		"Carries no URL: the daemon fetches index, manifest and artifact from its own --release-url.",
		"The message carries no URL, host, path or artifact (S-04, T-K05)",
		// S-07: the version bound; F5 of the contract review.
		"A SemVer 2.0 version (≤ 64 bytes) without build metadata and without a leading v, re-validated by the daemon",
		// D49(2): the channel crosses, the URL never.
		"with version the only values that cross from the panel (the release URL never does)",
		"The daemon refuses UNSPECIFIED (validation_failed) and verifies against the signed index of this channel",
		// D48, D49(4): recheck before install, Record errors untrusted, the fixed codes.
		"it calls CheckIndexFresh again immediately before installing the package (update_index_expired)",
		"treats every Record error of its index state as \"index not trusted\" (update_state_failed)",
		"ErrIndexFromFuture update_index_from_future; ErrIndexRollback update_index_rollback; ErrMismatch release_mismatch; ErrNotInIndex release_not_in_index;",
		"ErrState and every Record error update_state_failed;",
		// D34, D16, D17, D41.
		"A copy of the currently installed halvod", "update_panel_first, D17", "whose contract does not know it (D41)",
		"SPEC-0012 D41 amends the unreleased v1.9 additively",
		"at most 4096 bytes",
	} {
		if !strings.Contains(flat, requirement) {
			t.Errorf("proto lacks %q", requirement)
		}
	}
}

// S-07 and S-04: request bounds (version ≤ 64 bytes, node list ≤ 100), no
// URL from a client for an update, secrets write-only, every list bounded.
func TestSPEC0012SchemaBounds(t *testing.T) {
	schemas := lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas")
	prop := func(schema, name string) string {
		t.Helper()
		p := lookup(lookup(lookup(schemas, schema), "properties"), name)
		if p == nil {
			t.Fatalf("%s.%s missing", schema, name)
		}
		if ref := lookup(p, "$ref"); ref != nil {
			return strings.TrimPrefix(ref.Value, componentPrefix)
		}
		return ""
	}
	version := lookup(schemas, "ReleaseVersion")
	if lookup(version, "maxLength").Value != "64" {
		t.Error("ReleaseVersion is at most 64 bytes")
	}
	re := regexp.MustCompile(lookup(version, "pattern").Value)
	for _, v := range []string{"1.2.3", "0.1.0", "10.20.30", "1.0.0-beta.1", "1.0.0-rc.1", "1.0.0-0", "1.0.0-x-y.0a", "1.0.0-alpha.0.1"} {
		if !re.MatchString(v) {
			t.Errorf("ReleaseVersion refuses %q", v)
		}
	}
	// F5: exactly release.ParseVersion after trimming the v: no build
	// metadata, no leading zero in a numeric pre-release identifier.
	for _, v := range []string{"v1.2.3", "1.2", "01.2.3", "1.2.3-", "1.2.3 ", "1.2.3/../x", "https://example.com/1.2.3", "", "1.0.0-rc.1+build.5", "2.0.0+20261126", "1.0.0-01", "1.0.0-rc..1"} {
		if re.MatchString(v) {
			t.Errorf("ReleaseVersion accepts %q", v)
		}
	}
	for _, request := range []struct {
		schema string
		fields []string
	}{{"PanelUpdateRequest", []string{"version"}}, {"NodeUpdateRequest", []string{"node_ids", "version"}}} {
		s := lookup(schemas, request.schema)
		var got []string
		for i := 0; i < len(lookup(s, "properties").Content); i += 2 {
			got = append(got, lookup(s, "properties").Content[i].Value)
		}
		if !slices.Equal(got, request.fields) || lookup(s, "additionalProperties").Value != "false" || prop(request.schema, "version") != "ReleaseVersion" {
			t.Errorf("%s carries %v (S-04: only the version crosses)", request.schema, got)
		}
	}
	// F8: the contract version as release.validContractVersion accepts it.
	contract := regexp.MustCompile(lookup(lookup(schemas, "ContractVersion"), "pattern").Value)
	for v, want := range map[string]bool{"v1.9": true, "v0.0": true, "v12345.0": true, "v01.9": false, "v1.09": false, "1.9": false, "v1": false, "v1.9.0": false} {
		if contract.MatchString(v) != want {
			t.Errorf("ContractVersion %q = %t", v, !want)
		}
	}
	if lookup(lookup(schemas, "ContractVersion"), "maxLength").Value != "16" {
		t.Error("ContractVersion is at most 16 bytes")
	}
	if names(lookup(lookup(schemas, "UpdateRun"), "required"))[5] != "channel" {
		t.Error("UpdateRun carries the channel that crossed (D49(2))")
	}
	if !slices.Contains(names(lookup(lookup(lookup(lookup(schemas, "UpdatePreflightCheck"), "properties"), "check"), "enum")), "release_source") {
		t.Error("the preflight reports a release source mismatch (D49(2))")
	}
	nodes := lookup(lookup(lookup(schemas, "NodeUpdateRequest"), "properties"), "node_ids")
	if lookup(nodes, "maxItems").Value != "100" || lookup(nodes, "minItems").Value != "1" || lookup(nodes, "uniqueItems").Value != "true" {
		t.Error("NodeUpdateRequest.node_ids is 1–100 unique nodes (D15)")
	}
	for _, c := range []struct{ schema, property, key, want string }{
		{"UpdateOverview", "runs", "maxItems", "20"},
		{"UpdateOverview", "nodes", "maxItems", "1000"},
		{"UpdateRunList", "data", "maxItems", "100"},
		{"UpdateRun", "detail", "maxLength", "65536"},
		{"UpdateRelease", "changelog", "maxLength", "65536"},
		{"ReleaseKeys", "key_ids", "maxItems", "2"},
		{"UpdatePreflight", "checks", "maxItems", "16"},
		{"MailDeliveryStatus", "detail", "maxLength", "512"},
		{"EggIndexSourceList", "data", "maxItems", "32"},
		{"IndexEggList", "data", "maxItems", "100"},
		{"IndexEgg", "tags", "maxItems", "16"},
		{"IndexEgg", "description", "maxLength", "4096"},
		{"SetupState", "steps", "maxItems", "9"},
		{"SetupState", "handover_url", "maxLength", "2048"},
		{"SetupStepUpdate", "password", "maxLength", "1024"},
		{"SetupSessionCreate", "code", "maxLength", "32"},
		{"SetupHandover", "token", "maxLength", "128"},
	} {
		p := lookup(lookup(lookup(schemas, c.schema), "properties"), c.property)
		if got := lookup(p, c.key); got == nil || got.Value != c.want {
			t.Errorf("%s.%s %s, want %s", c.schema, c.property, c.key, c.want)
		}
	}
	// Secrets that cross the setup API are write-only (S-13).
	for _, c := range []struct{ schema, property string }{{"SetupSessionCreate", "code"}, {"SetupHandover", "token"}, {"SetupStepUpdate", "password"}} {
		if p := lookup(lookup(lookup(schemas, c.schema), "properties"), c.property); lookup(p, "writeOnly") == nil || lookup(p, "writeOnly").Value != "true" {
			t.Errorf("%s.%s is not write-only", c.schema, c.property)
		}
	}
	// D24, D38(13): absolute https without user info.
	url := regexp.MustCompile(lookup(lookup(schemas, "EggIndexURL"), "pattern").Value)
	for _, u := range []string{"https://eggs.example.com/index.json", "https://example.com:8443/a/b?c=d"} {
		if !url.MatchString(u) {
			t.Errorf("EggIndexURL refuses %q", u)
		}
	}
	for _, u := range []string{"http://eggs.example.com/index.json", "https://user:pw@example.com/index.json", "https://", "ftp://x", "https://a b/"} {
		if url.MatchString(u) {
			t.Errorf("EggIndexURL accepts %q", u)
		}
	}
	code := regexp.MustCompile(lookup(lookup(lookup(lookup(schemas, "SetupSessionCreate"), "properties"), "code"), "pattern").Value)
	if !code.MatchString("ABCD-EFGH-2345") || code.MatchString("ABCD0EFGH189") {
		t.Error("the setup code is base32 with optional separators")
	}
	if steps := names(lookup(lookup(schemas, "SetupStep"), "enum")); !slices.Equal(steps, []string{"language", "instance", "admin", "mail", "recovery", "master_key", "backup_target", "node", "eggs"}) {
		t.Errorf("setup steps %v", steps)
	}
}

// D19, D35, D45(7), D45(9): the setup routes are exactly /api/setup/*, in the
// setup_session class, without a session security requirement or a grant,
// never reachable with an API key; the handover token only from the fragment.
func TestSPEC0012SetupRoutes(t *testing.T) {
	want := map[permissions.Credential]permissions.Access{
		permissions.CredentialNoSession: permissions.AccessAllow, permissions.CredentialMfaPending: permissions.AccessAllow,
		permissions.CredentialMfaSetupRequired: permissions.AccessAllow, permissions.CredentialAuthenticated: permissions.AccessAllow,
		permissions.CredentialAccountKey: permissions.AccessDeny, permissions.CredentialApplicationKey: permissions.AccessDeny,
	}
	for credential, access := range want {
		if got, ok := permissions.ClassAccess(permissions.ClassSetupSession, credential); !ok || got != access {
			t.Errorf("setup_session × %s = %s, want %s", credential, got, access)
		}
	}
	setup := 0
	for _, rule := range permissions.Rules() {
		class, _ := permissions.OperationClass(rule.OperationID)
		if strings.HasPrefix(rule.Path, "/api/setup/") != (class == permissions.ClassSetupSession) {
			t.Errorf("%s: setup_session is exactly /api/setup/*", rule.OperationID)
		}
		if class != permissions.ClassSetupSession {
			continue
		}
		setup++
		codes, _ := apierrors.OperationErrors(rule.OperationID)
		if rule.Authenticated || !rule.None || !slices.Contains(codes, "setup_completed") || !slices.Contains(codes, "api_key_not_allowed") || !slices.Contains(codes, "forbidden") || slices.Contains(codes, "unauthorized") {
			t.Errorf("%s = %+v %v", rule.OperationID, rule, codes)
		}
	}
	if setup != 5 {
		t.Errorf("%d setup routes, want 5", setup)
	}
	for id, code := range map[string]apierrors.Code{"createSetupSession": "setup_code_invalid", "handoverSetupSession": "token_invalid", "updateSetupStep": "token_invalid", "completeSetup": "token_invalid"} {
		if codes, _ := apierrors.OperationErrors(id); !slices.Contains(codes, code) {
			t.Errorf("%s lacks %s", id, code)
		}
	}
	if codes, _ := apierrors.OperationErrors("createSetupSession"); !slices.Contains(codes, "setup_not_initialized") || !slices.Contains(codes, "rate_limited") {
		t.Error("createSetupSession lacks setup_not_initialized (D35) or the attempt limit")
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	handover := lookup(operationNode(t, paths, "handoverSetupSession"), "description").Value
	for _, requirement := range []string{"URL fragment (#token=…, never a query", "a token query parameter is refused with 400 bad_request", "60 s, single use"} {
		if !strings.Contains(handover, requirement) {
			t.Errorf("handoverSetupSession description lacks %q", requirement)
		}
	}
	if parameters := lookup(operationNode(t, paths, "handoverSetupSession"), "parameters"); parameters != nil {
		t.Error("the handover token is never a parameter (D45(7))")
	}
	session := lookup(operationNode(t, paths, "createSetupSession"), "description").Value
	for _, requirement := range []string{"5 failures per IP (IPv6 per /64) per 15 min", "every further attempt waits 2 s, serialized (at most one attempt in flight", "Limits without lockout (S-09)", "never in a URL, log or journal",
		"setup session cookie __Host-halvo_setup", "which the panel session middleware ignores"} {
		if !strings.Contains(session, requirement) {
			t.Errorf("createSetupSession description lacks %q", requirement)
		}
	}
	schemas := lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas")
	if d := lookup(lookup(lookup(lookup(schemas, "SetupState"), "properties"), "handover_url"), "description").Value; !strings.Contains(d, "#token=") || !strings.Contains(d, "only in the fragment") {
		t.Error("handover_url carries the token only in the fragment")
	}
}

// D13: maintenance is an implicit shared code of every operation outside the
// public access class; a listed maintenance is refused; frozen baselines
// before SPEC-0012 have none.
func TestSPEC0012ImplicitMaintenance(t *testing.T) {
	for _, rule := range permissions.Rules() {
		class, _ := permissions.OperationClass(rule.OperationID)
		codes, _ := apierrors.OperationErrors(rule.OperationID)
		if slices.Contains(codes, "maintenance") != (class != permissions.ClassPublic) {
			t.Errorf("%s (%s): maintenance listed = %t", rule.OperationID, class, slices.Contains(codes, "maintenance"))
		}
	}
	if regexp.MustCompile(`x-halvo-errors:[^\n]*\bmaintenance\b`).MatchString(contractText(t, "contracts/openapi/panel.yaml")) {
		t.Error("panel.yaml lists maintenance explicitly")
	}
	frozen, err := loadBaseline(baselineInputs{
		openAPI:     strings.NewReader(contractText(t, spec0011OpenAPIFile)),
		errors:      strings.NewReader(contractText(t, spec0011ErrorsFile)),
		permissions: strings.NewReader(contractText(t, spec0011PermissionsFile)),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range frozen.operations {
		if slices.Contains(op.Errors, "maintenance") {
			t.Fatalf("the SPEC-0011 baseline gained maintenance on %s", op.ID)
		}
	}
}

func TestAttackSPEC0012MaintenanceAndSetupValidators(t *testing.T) {
	base := contractText(t, "contracts/openapi/panel.yaml")
	access, err := parseAccess(strings.NewReader(contractText(t, accessSource)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, text, want string }{
		{"maintenance listed", inOperation(t, base, "getNode", "internal, ", "internal, maintenance, "), "maintenance is implicit"},
		{"maintenance listed on a public route", inOperation(t, base, "getHealthLive", "[internal, rate_limited]", "[internal, maintenance, rate_limited]"), "maintenance is implicit"},
		{"setup route in another class", inOperation(t, base, "getSetupState", "x-halvo-access: setup_session", "x-halvo-access: public_auth"), "setup_session is exactly"},
		{"setup class outside /api/setup/", inOperation(t, base, "getAccount", "x-halvo-access: account_read", "x-halvo-access: setup_session"), "setup_session is exactly"},
		{"setup route open to keys", inOperation(t, base, "getSetupState", "x-halvo-access: setup_session", "x-halvo-access: public"), "routes never accept an API key"},
		{"setup route with a grant", inOperation(t, base, "completeSetup", "x-halvo-permission: none", "x-halvo-permission: admin.settings.manage"), "carry no grant permission"},
		{"setup route with a session", inOperation(t, inOperation(t, base, "updateSetupStep", "      security: []\n", "      security:\n        - session: []\n"), "updateSetupStep", "token_invalid, ", "token_invalid, unauthorized, "), "requires authenticated=false"},
		{"setup route without its implied code", inOperation(t, base, "getSetupState", "[api_key_not_allowed, ", "["), "implies api_key_not_allowed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			operations, err := validateOpenAPIText(t, tc.text)
			if err == nil {
				err = checkOperationAccess(operations, access)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// halvoLanguages are the languages of Halvo (ADR-0046 §8), which TASK-0672
// added to the contract. internal/panel/i18n compares every list with its own.
var halvoLanguages = []string{
	"en", "de",
	"ar", "be", "bg", "cs", "da", "el", "es", "fi", "fr", "hu", "id", "it", "ja", "ko", "lt",
	"nl", "no", "pl", "pt", "pt-BR", "ro", "ru", "sk", "sr", "sv", "tr", "uk", "vi", "zh-CN", "zh-TW",
}

// D45(6): the three settings keys; the frozen SPEC-0011 keys unchanged.
func TestSPEC0012Settings(t *testing.T) {
	for key, want := range map[settings.Key]struct {
		typ, def string
		values   []string
		rootOnly bool
	}{
		settings.UpdateBaseUrl:    {"string", "https://get.halvo.dev", nil, true},
		settings.UpdateChannel:    {"enum", "stable", []string{"stable", "beta"}, false},
		settings.AppDefaultLocale: {"enum", "en", halvoLanguages, false},
	} {
		d, ok := settings.Describe(key)
		if !ok || d.Type != want.typ || fmt.Sprint(d.Default) != want.def || !slices.Equal(d.Values, want.values) || d.RootOnly != want.rootOnly || d.Secret {
			t.Errorf("%s = %+v", key, d)
		}
	}
	if d, _ := settings.Describe(settings.UpdateBaseUrl); d.MaxLen != 512 {
		t.Errorf("update.base_url max_len %d", d.MaxLen)
	}
	frozen, err := parseSettings(strings.NewReader(contractText(t, spec0011Baseline+"/settings.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	current, err := parseSettings(strings.NewReader(contractText(t, "contracts/settings.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	now := map[string]settingEntry{}
	for _, e := range current {
		now[e.Key] = e
	}
	for _, e := range frozen {
		if slices.Contains(removedSettings, e.Key) {
			continue // TASK-0734
		}
		a, _ := json.Marshal(e)
		b, _ := json.Marshal(withoutTask0514Value(now[e.Key]))
		if string(a) != string(b) {
			t.Errorf("frozen SPEC-0011 key %s changed", e.Key)
		}
	}
	if len(current) != len(frozen)+spec0012SettingCount+spec0014SettingCount+spec0012D56SettingCount+task0509SettingCount+task0512SettingCount+task0514SettingCount+task0614SettingCount-len(removedSettings) {
		t.Errorf("%d settings, want %d + %d + %d + %d", len(current), len(frozen), spec0012SettingCount, spec0014SettingCount, spec0012D56SettingCount)
	}
	// The settings update body carries the three keys (SPEC-0008 D14).
	values := lookup(lookup(lookup(lookup(lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas"), "SettingsUpdate"), "properties"), "values"), "properties")
	for _, key := range []string{"update.base_url", "update.channel", "app.default_locale"} {
		if lookup(values, key) == nil {
			t.Errorf("SettingsUpdate lacks %s", key)
		}
	}
}

// D47(5): the five events with their subjects; the new subject types and
// prefixes; the frozen SPEC-0011 events unchanged; not_recorded gains exactly
// the update check and the setup operations before completion.
func TestSPEC0012ActivityDelta(t *testing.T) {
	baseline, err := parseActivityCatalog(strings.NewReader(contractText(t, spec0011Baseline+"/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	// The frozen SPEC-0012 tree (TASK-0111); TestSPEC0013ActivityDelta pins
	// the current catalog against it.
	current, err := parseActivityCatalog(strings.NewReader(contractText(t, spec0012Baseline+"/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	if len(spec0012Events) != spec0012EventCount || len(current.Events) != len(baseline.Events)+spec0012EventCount {
		t.Fatalf("%d events, want %d + %d", len(current.Events), len(baseline.Events), spec0012EventCount)
	}
	now := map[string]activityEntry{}
	for _, e := range current.Events {
		now[e.Name] = e
	}
	for _, e := range baseline.Events {
		if e.Name == "admin:server.transfer-start" {
			// The SPEC-0011 amendment of TestSPEC0011TransferStartBatchOptional.
			p := e.Properties["batch_id"]
			p.Optional = true
			e.Properties["batch_id"] = p
		}
		a, _ := json.Marshal(e)
		b, _ := json.Marshal(now[e.Name])
		if string(a) != string(b) {
			t.Errorf("frozen event %s changed", e.Name)
		}
	}
	for name, subjects := range spec0012Events {
		e, ok := now[name]
		if !ok || !slices.Equal(e.Subjects, subjects) || e.EmittedBy != "panel/platform" || e.Scope != "admin" || e.Mail != nil || e.NodeAllowed || !e.Webhook {
			t.Errorf("%s = %+v", name, e)
		}
		if d, ok := activity.Describe(activity.Name(name)); !ok || d.EmittedBy != "panel/platform" {
			t.Errorf("generated %s = %+v", name, d)
		}
	}
	for subject, prefix := range map[string]ids.Prefix{"update_run": ids.UpdateRun, "egg_index_source": ids.EggIndexSource} {
		if got, ok := activity.SubjectPrefix(subject); !ok || got != string(prefix) {
			t.Errorf("subject %s prefix %q", subject, got)
		}
	}
	wantNotRecorded := append(slices.Clone(baseline.NotRecorded), spec0012NotRecorded...)
	slices.Sort(wantNotRecorded)
	if !slices.Equal(current.NotRecorded, wantNotRecorded) {
		t.Errorf("not_recorded %v, want the frozen list plus %v", current.NotRecorded, spec0012NotRecorded)
	}
	// completeSetup records admin:setup.complete; every other write records
	// (internal/panel/activity TestWriteOperationCoverage pins the events).
	for _, op := range spec0012Manifest {
		if op.Method == "GET" {
			continue
		}
		if slices.Contains(current.NotRecorded, op.ID) != slices.Contains(spec0012NotRecorded, op.ID) {
			t.Errorf("%s not_recorded drift", op.ID)
		}
	}
}

// D41, SPEC-0011 D39: the contract is additive to the frozen SPEC-0011 tree
// (TASK-0103), and dropping or changing a frozen operation is refused.
func TestAttackSPEC0012FrozenBaseline(t *testing.T) {
	base, err := loadBaseline(baselineInputs{
		openAPI:     strings.NewReader(contractText(t, spec0011OpenAPIFile)),
		errors:      strings.NewReader(contractText(t, spec0011ErrorsFile)),
		permissions: strings.NewReader(contractText(t, spec0011PermissionsFile)),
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
		{"frozen SPEC-0011 code dropped", inOperation(t, text, "createMount", "mount_invalid, ", ""), "no longer lists the error code mount_invalid"},
		{"frozen SPEC-0011 permission changed", inOperation(t, text, "createMount", "x-halvo-permission: admin.mounts.manage", "x-halvo-permission: admin.updates.manage"), "createMount changed its security or permission"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkAdditive(base, load(tc.text)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	daemon, err := loadDaemonContract(strings.NewReader(contractText(t, spec0011Baseline+"/openapi/daemon.yaml")), base.errors, keySet(base.errors, func(e errorEntry) string { return e.Code }))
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

// The SPEC-0011 baseline is the approved TASK-0103 contract tree (32f07e0).
func TestSPEC0011BaselineHashes(t *testing.T) {
	var hashes map[string]string
	if err := json.Unmarshal([]byte(contractText(t, "tools/gen/testdata/spec0011-baseline-hashes.json")), &hashes); err != nil {
		t.Fatal(err)
	}
	if len(hashes) != 8 {
		t.Fatalf("%d pinned baseline files, want 8", len(hashes))
	}
	for file, want := range hashes {
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(contractText(t, spec0011Baseline+"/"+file)))); got != want {
			t.Errorf("%s hash %s, want %s", file, got, want)
		}
	}
}

// D45(9): SPEC-0012 appends exactly the setup_session class; every other
// byte of the access matrix is the frozen SPEC-0011 one.
func TestSPEC0012AccessMatrixDelta(t *testing.T) {
	if withoutSpec0012AccessClass(t, contractText(t, accessSource)) != contractText(t, spec0011Baseline+"/access.yaml") {
		t.Error("contracts/access.yaml changed beyond the setup_session class")
	}
	if got := permissions.RouteClasses(); got[len(got)-1] != permissions.ClassSetupSession {
		t.Errorf("route classes %v", got)
	}
}

// SPEC-0011 amendment (coordinator, TASK-0105 question, msg_9aa18eba5108):
// a single transfer has no batch, so admin:server.transfer-start's batch_id is
// optional; present, it is a tfb ID. It is the catalog's only optional
// property, and only id properties (since SPEC-0014 D63 also enumerated
// strings) can be optional.
func TestSPEC0011TransferStartBatchOptional(t *testing.T) {
	d, ok := activity.Describe(activity.AdminServerTransferStart)
	if !ok || !d.Properties["batch_id"].Optional || d.Properties["batch_id"].Type != "id" || d.Properties["batch_id"].Prefix != string(ids.TransferBatch) {
		t.Fatalf("batch_id = %+v", d.Properties["batch_id"])
	}
	for _, name := range activity.All() {
		d, _ := activity.Describe(name)
		for k, p := range d.Properties {
			// SPEC-0014 D63: server:crashed's restart_decision (TestSPEC0014ActivityDelta).
			// G2-GAP-2: command_id where the action queues a command only
			// sometimes (TestG2CommandIDLink).
			// SPEC-0011 D51: server:backup.delete's reason (TestTASK0511BackupDeleteReason).
			if p.Optional && (name != activity.AdminServerTransferStart || k != "batch_id") && (name != activity.ServerCrashed || k != "restart_decision") &&
				(name != activity.ServerBackupDelete || k != "reason") &&
				(k != "command_id" || (name != activity.AdminServerSuspend && name != activity.ServerConsoleCommand)) {
				t.Errorf("%s.%s is optional", name, k)
			}
		}
	}
	base := map[string]any{"source_node_id": ids.New(ids.Node), "target_node_id": ids.New(ids.Node), "take_node_local_repository": false, "start_on_completion": true}
	with := func(k string, v any) map[string]any {
		m := maps.Clone(base)
		m[k] = v
		return m
	}
	without := func(k string) map[string]any {
		m := maps.Clone(base)
		delete(m, k)
		return m
	}
	for _, c := range []struct {
		name   string
		values map[string]any
		ok     bool
	}{
		{"single transfer without batch_id", base, true},
		{"batch transfer", with("batch_id", ids.New(ids.TransferBatch)), true},
		{"empty batch_id", with("batch_id", ""), false},
		{"null batch_id", with("batch_id", nil), false},
		{"foreign prefix", with("batch_id", ids.New(ids.Transfer)), false},
		{"unknown key", with("batch", ids.New(ids.TransferBatch)), false},
		{"required key missing", without("source_node_id"), false},
	} {
		if err := activity.ValidateProperties(activity.AdminServerTransferStart, c.values); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// The generated struct leaves an empty batch_id out instead of sending "".
	single, err := activity.AdminServerTransferStartProperties{SourceNodeId: ids.New(ids.Node), TargetNodeId: ids.New(ids.Node)}.Build()
	if err != nil || len(single) != 4 {
		t.Fatalf("single transfer properties %v: %v", single, err)
	}
	if _, present := single["batch_id"]; present {
		t.Error("empty batch_id is encoded")
	}
	batch, err := activity.AdminServerTransferStartProperties{SourceNodeId: ids.New(ids.Node), TargetNodeId: ids.New(ids.Node), BatchId: ids.New(ids.TransferBatch)}.Build()
	if err != nil || len(batch) != 5 {
		t.Fatalf("batch transfer properties %v: %v", batch, err)
	}
	// Every other event keeps its exact property set.
	if err := activity.ValidateProperties(activity.AdminMountDelete, map[string]any{}); err == nil {
		t.Error("a required property set accepted an empty map")
	}
}

func TestAttackSPEC0011OptionalPropertyGrammar(t *testing.T) {
	base := contractText(t, "contracts/activity.yaml")
	for _, tc := range []struct{ name, old, new, want string }{
		{"optional string", `"type": "string",
          "max_len": 64
        },
        "read_only"`, `"type": "string",
          "max_len": 64,
          "optional": true
        },
        "read_only"`, "only id and enumerated string properties can be optional"},
		{"optional as string", `"prefix": "tfb",
          "optional": true`, `"prefix": "tfb",
          "optional": "maybe"`, "into bool"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseActivityCatalog(strings.NewReader(replaceOnce(t, base, tc.old, tc.new)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// SPEC-0012 D49 (TASK-0111 contract review): the maintenance bypass (1), the
// channel crossing with the version (2), the one-shot setup steps and the
// revocation at completion (3), D48 and the fixed verifier codes (4) are
// written into the contract, where the owner tasks read them.
func TestSPEC0012ReviewDecisions(t *testing.T) {
	flat := func(s string) string { return strings.Join(strings.Fields(strings.ReplaceAll(s, "#", " ")), " ") }
	header := flat(contractText(t, "contracts/openapi/panel.yaml")[:2000])
	readme := flat(contractText(t, "contracts/openapi/README.md"))
	for _, text := range []string{header, readme} {
		for _, requirement := range []string{"primary_login", "mfa_challenge", "first_factor_setup", "auth_state", "logout", "sudo", "admin.updates.manage (root included)", "Retry-After"} {
			if !strings.Contains(strings.ReplaceAll(text, "`", ""), requirement) {
				t.Errorf("maintenance bypass text lacks %q (D49(1))", requirement)
			}
		}
	}
	if !strings.Contains(header, "every request on a session (never an API key) whose user holds admin.updates.manage") || !strings.Contains(readme, "an API key is never exempt") {
		t.Error("the bypass is session-only, never an API key (D49(1))")
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	describe := func(id string) string { return lookup(operationNode(t, paths, id), "description").Value }
	for id, requirements := range map[string][]string{
		"startPanelUpdate": {"request.json {run_id, version, channel, requested_by}", "re-validates version and channel", "CheckIndexFresh again immediately before installing the package", "treats every Record error of its index state as \"index not trusted\" (update_state_failed)"},
		"startNodeUpdates": {"UpdateDaemon {run_id, version, channel}", "rechecks the index immediately before installing"},
		"getUpdates":       {"update.base_url is shown read-only", "release_source"},
		"updateSetupStep":  {"Steps are one-shot (D49(3))", "409 setup_step_done with nothing changed", "admin creates exactly one root admin and never changes an existing user"},
		"completeSetup":    {"revokes the setup code, every setup session", "every /api/setup/* route answers 404 setup_completed, with or without a setup cookie"},
	} {
		for _, requirement := range requirements {
			if !strings.Contains(describe(id), requirement) {
				t.Errorf("%s description lacks %q", id, requirement)
			}
		}
	}
	if codes, _ := apierrors.OperationErrors("updateSetupStep"); !slices.Contains(codes, "setup_step_done") {
		t.Error("updateSetupStep lacks setup_step_done (D49(3))")
	}
	schemas := lookup(lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "components"), "schemas")
	mapping := lookup(lookup(schemas, "UpdateIndexState"), "description").Value
	for _, pair := range []string{"ErrKeysMissing → release_keys_missing", "ErrIndexExpired → update_index_expired", "ErrIndexFromFuture → update_index_from_future", "ErrIndexRollback → update_index_rollback",
		"ErrMismatch → release_mismatch", "ErrNotInIndex → release_not_in_index", "→ release_signature_invalid", "ErrState and every Record error → update_state_failed", "a fetch failure → unreachable"} {
		if !strings.Contains(mapping, pair) {
			t.Errorf("UpdateIndexState mapping lacks %q (D49(4))", pair)
		}
	}
}
