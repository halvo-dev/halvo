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

	"github.com/halvo/halvo/gen/egg"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// SPEC-0013 AC-01 (TASK-0120): the seven notification and banner operations
// with their generated rule, access class, owner task, error codes and
// bodies; the new error codes; the codes added to earlier operations.
// AC: SPEC-0013 AC-01
func TestSPEC0013OperationsAndCatalogs(t *testing.T) {
	if len(spec0013Manifest) != 7 || len(spec0013ErrorStatuses) != 3 {
		t.Fatal("SPEC-0013 delta counts")
	}
	paths := lookup(loadPanel(t, "contracts/openapi/panel.yaml"), "paths")
	for _, op := range spec0013Manifest {
		rules := permissions.OperationRules(op.ID)
		codes, ok := apierrors.OperationErrors(op.ID)
		if len(rules) != 1 || rules[0].Authenticated != op.Authenticated || rules[0].Method != op.Method || rules[0].Path != op.Path ||
			rules[0].Permission != op.Permission || rules[0].None != (op.Permission == "") || !ok || !slices.Equal(codes, op.Errors) {
			t.Errorf("%s generated rule/error drift: %+v %v", op.ID, rules, codes)
		}
		if class, ok := permissions.OperationClass(op.ID); !ok || string(class) != op.Class {
			t.Errorf("%s access class %q, want %q", op.ID, class, op.Class)
		}
		// SPEC-0011 D29: nothing of SPEC-0013's new operations changes a server.
		if op.Transfer != transferAllowed || permissions.TransferConflict(op.ID) {
			t.Errorf("%s is in the transfer conflict state", op.ID)
		}
		// SPEC-0012 D13: maintenance is implicit, never listed.
		if !slices.Contains(codes, "maintenance") {
			t.Errorf("%s lacks the implicit maintenance", op.ID)
		}
		node := operationNode(t, paths, op.ID)
		if op.Owner != "TASK-0123" || !strings.HasPrefix(lookup(node, "description").Value, "TASK-0123 implements this SPEC-0013 operation") {
			t.Errorf("%s owner", op.ID)
		}
		if slices.Contains(names(lookup(node, "x-halvo-errors")), "maintenance") {
			t.Errorf("%s lists maintenance", op.ID)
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
	// The user's own notifications and banners are session-only (no API
	// key, D13); the admin banners follow the settings permissions (D25(16)).
	for id, want := range map[string]struct {
		class      permissions.RouteClass
		permission permissions.Permission
	}{
		"listNotifications":        {permissions.ClassAccountRead, ""},
		"markNotificationsRead":    {permissions.ClassAccountSettings, ""},
		"markAllNotificationsRead": {permissions.ClassAccountSettings, ""},
		"listBanners":              {permissions.ClassAccountRead, ""},
		"dismissBanner":            {permissions.ClassAccountSettings, ""},
		"getAdminBanners":          {permissions.ClassApplication, permissions.AdminSettingsRead},
		"updateAdminBanners":       {permissions.ClassApplication, permissions.AdminSettingsManage},
	} {
		class, _ := permissions.OperationClass(id)
		if rules := permissions.OperationRules(id); class != want.class || len(rules) != 1 || rules[0].Permission != want.permission {
			t.Errorf("%s = %s %+v", id, class, rules)
		}
	}
	// D31 (coordinator): the macvlan allocation and banner decisions are
	// cited where the owner task reads them.
	for _, id := range []string{"listNotifications", "listBanners", "dismissBanner", "getAdminBanners", "updateAdminBanners", "updateAdminServerStartup", "updateNodeAllocation", "deleteNodeAllocation", "bulkDeleteNodeAllocations"} {
		if !strings.Contains(lookup(operationNode(t, paths, id), "description").Value, "D31(") {
			t.Errorf("%s does not cite SPEC-0013 D31", id)
		}
	}
	for code, status := range spec0013ErrorStatuses {
		d, ok := apierrors.Describe(code)
		if !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) || strings.TrimSpace(d.Title) == "" {
			t.Errorf("%s = %+v", code, d)
		}
	}
	// D1, D3, D25(19), D28: the codes added to earlier operations.
	for id, added := range spec0013AddedErrors {
		codes, _ := apierrors.OperationErrors(id)
		for _, code := range added {
			if !slices.Contains(codes, code) {
				t.Errorf("%s lacks %s", id, code)
			}
		}
	}
	// No new permission: banners use the SPEC-0010 settings permissions.
	frozen, err := parsePermissions(strings.NewReader(contractText(t, spec0012PermissionsFile)))
	if err != nil {
		t.Fatal(err)
	}
	// SPEC-0014 D66 and TASK-0491 add their permissions after this baseline.
	if want := len(frozen) + len(spec0014PermissionKeys) + len(task0491PermissionKeys) + len(task0508PermissionKeys) + len(task0509PermissionKeys) + len(task0510PermissionKeys); len(permissions.All()) != want {
		t.Errorf("%d permissions, want %d", len(permissions.All()), want)
	}
}

// D28, SPEC-0011 D39: the v1.9 amendment's numbers and messages; S-12, T-P04:
// the network spec carries only a mode and pool addresses, features only the
// fixed ids; no contract version change.
func TestSPEC0013NodeLinkNumbers(t *testing.T) {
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
		message string
		number  protoreflect.FieldNumber
		name    protoreflect.Name
		kind    protoreflect.Kind
		target  protoreflect.FullName
		list    bool
	}{
		{"ServerSpec", 25, "network", protoreflect.MessageKind, "halvo.daemon.v1.ServerNetwork", false},
		{"ServerSpec", 26, "features", protoreflect.EnumKind, "halvo.daemon.v1.EggFeature", true},
		{"NodeSettings", 14, "macvlan", protoreflect.MessageKind, "halvo.daemon.v1.MacvlanPool", false},
		{"ServerNetwork", 1, "mode", protoreflect.EnumKind, "halvo.daemon.v1.NetworkMode", false},
	} {
		f := message(c.message).Fields().ByNumber(c.number)
		if f == nil || f.Name() != c.name || f.Kind() != c.kind || f.IsList() != c.list || f.ContainingOneof() != nil {
			t.Errorf("%s.%d = %v", c.message, c.number, f)
			continue
		}
		target := protoreflect.FullName("")
		if f.Kind() == protoreflect.MessageKind {
			target = f.Message().FullName()
		} else {
			target = f.Enum().FullName()
		}
		if target != c.target {
			t.Errorf("%s.%s targets %s, want %s", c.message, c.name, target, c.target)
		}
	}
	// SPEC-0014 D13, D55 continue ServerSpec at 27–29, NodeSettings at 15 and
	// ConnectRequest at 25–26 (TestSPEC0014NodeLinkNumbers).
	for name, want := range map[string]protoreflect.FieldNumber{"ServerSpec": 29, "NodeSettings": 15 + spec0012D58SettingsFieldCount, "Command": task0415CommandHighest, "CommandResult": 18, "ConnectRequest": 26, "HelloRequest": 14 + spec0012D58HelloFieldCount, "StartOutcome": 7} {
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
	// T-P04: only the mode, literal IPv4 addresses and the name of a network
	// that the daemon looks up in its own list cross; D32(2):
	// macvlan is IPv4 only in v1.
	for name, want := range map[string][]string{
		"ServerNetwork": {"mode", "address_v4", "gateway", "network_name"}, // TASK-0513 adds network_name
		"MacvlanPool":   {"subnet", "gateway", "ip_range"},
	} {
		if got := fieldNames(message(name)); !slices.Equal(got, want) {
			t.Errorf("%s fields %v, want %v", name, got, want)
		}
	}
	for enum, want := range map[string][]protoreflect.Name{
		"NetworkMode": {"NETWORK_MODE_UNSPECIFIED", "NETWORK_MODE_BRIDGE", "NETWORK_MODE_MACVLAN", "NETWORK_MODE_HOST", "NETWORK_MODE_CUSTOM"},                                                                   // TASK-0513 adds host and custom
		"EggFeature":  {"EGG_FEATURE_UNSPECIFIED", "EGG_FEATURE_EULA", "EGG_FEATURE_JAVA_VERSION", "EGG_FEATURE_GSL_TOKEN", "EGG_FEATURE_PID_LIMIT", "EGG_FEATURE_STEAM_DISK_SPACE", "EGG_FEATURE_HYTALE_OAUTH"}, // TASK-0510 adds hytale_oauth
	} {
		values := file.Enums().ByName(protoreflect.Name(enum)).Values()
		var got []protoreflect.Name
		for i := range values.Len() {
			if values.Get(i).Number() != protoreflect.EnumNumber(i) {
				t.Errorf("%s value %d is not dense", enum, i)
			}
			got = append(got, values.Get(i).Name())
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s = %v", enum, got)
		}
	}
	// The proto EggFeature mirrors the OpenAPI EggFeature enum, in order.
	ids, err := eggFeatureIDs(loadPanel(t, "contracts/openapi/panel.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	features := file.Enums().ByName("EggFeature").Values()
	for i, id := range ids {
		if want := protoreflect.Name("EGG_FEATURE_" + strings.ToUpper(id)); features.ByNumber(protoreflect.EnumNumber(i+1)).Name() != want {
			t.Errorf("EggFeature %d is not %s", i+1, want)
		}
	}
	if v := file.Enums().ByName("ExitReason").Values().ByNumber(7); v == nil || v.Name() != "EXIT_REASON_NETWORK_GUARD_FAILED" {
		t.Errorf("ExitReason 7 = %v", v)
	}
	if file.Messages().ByName("MacvlanPoolV6") != nil {
		t.Error("D32(2): no IPv6 pool in v1")
	}
	// Review n6: NodeSettings 8 and 9 are reserved, not just unused.
	reserved := message("NodeSettings").ReservedRanges()
	if !reserved.Has(8) || !reserved.Has(9) {
		t.Error("NodeSettings 8 and 9 are not reserved")
	}
	text := contractText(t, "contracts/proto/halvo/daemon/v1/node_link.proto")
	for _, requirement := range []string{
		"SPEC-0013 D28 amends it again",
		"an additive amendment of the unreleased\n  // v1.9, no version change",
		"fails with network_guard_failed (StartOutcome has no reason field)",
		"StartServer fails with macvlan_unavailable (T-P04)",
		"the daemon applies\n  // the pool from Hello before any server start and ignores lower revisions",
		"--macvlan-parent",
		"never acts",
		"net.ipv6.conf.all.disable_ipv6=1",
		"only UNSPECIFIED reads as BRIDGE",
		"publishes the empty\n  // port set",
		"A value the daemon does not know is ignored",
	} {
		if !strings.Contains(text, requirement) {
			t.Errorf("proto comment lacks %q", requirement)
		}
	}
	// SPEC-0011 D39: no task of M6 after TASK-0103 names another version;
	// SPEC-0014 D55 ships v1.10 and TASK-0508 ships v1.11.
	// TASK-0509 reserves v1.12 for the next settings fields and TASK-0510
	// v1.13 for the egg runtime fields.
	if strings.Contains(text, "v1.14") {
		t.Error("proto names an unassigned NodeLink v1.14")
	}
}

// D10, D11, D25(17), S-12: the fixed patterns cover every EggFeature id, the
// generator ran every vector, and the generated matcher agrees with them.
func TestSPEC0013FeaturePatterns(t *testing.T) {
	ids, err := eggFeatureIDs(loadPanel(t, "contracts/openapi/panel.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := parseFeatureContract(strings.NewReader(contractText(t, eggFeaturesSource)), ids)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids, []string{"eula", "java_version", "gsl_token", "pid_limit", "steam_disk_space", "hytale_oauth"}) || egg.FeatureMaxLineBytes != 4096 || egg.FeaturePatternsVersion != 1 {
		t.Fatalf("ids %v", ids)
	}
	sets := egg.FeaturePatterns()
	if len(sets) != len(c.Features) {
		t.Fatal("generated pattern count")
	}
	for i, f := range c.Features {
		if sets[i].ID != f.ID || len(sets[i].Patterns) != len(f.Patterns) {
			t.Fatalf("generated set %d = %+v", i, sets[i])
		}
		for j, p := range f.Patterns {
			if sets[i].Patterns[j] != (egg.FeaturePattern{Prefix: p.Prefix, Contains: p.Contains, Capture: p.Capture}) {
				t.Errorf("%s pattern %d", f.ID, j)
			}
		}
	}
	// FeaturePatterns hands out copies.
	sets[0].Patterns[0].Contains = "x"
	if egg.FeaturePatterns()[0].Patterns[0].Contains == "x" {
		t.Fatal("FeaturePatterns shares its table")
	}
	for i, v := range c.Vectors {
		for _, id := range ids {
			if got, want := egg.MatchFeature(id, v.text()), slices.Contains(v.Matches, id); got != want {
				t.Errorf("vector %d %s: generated MatchFeature %v, want %v", i, id, got, want)
			}
		}
	}
	// Review n5: the normalization keeps the last carriage-return segment and
	// drops ANSI CSI sequences, the generator and the generated code alike.
	for raw, want := range map[string]string{
		"\x1b[0mError! App '1' state is 0x202":         "Error! App '1' state is 0x202",
		"\x1b[38;5;196mred\x1b[0m plain":               "red plain",
		"progress 10%\rprogress 99%\rError! App '1' x": "Error! App '1' x",
		"cut \x1b[31":          "cut ",
		"\x1b]0;title\x07kept": "\x1b]0;title\x07kept",
		"no escape":            "no escape",
		strings.Repeat("y", 4095) + "\r" + "Error! App '": "",
	} {
		if got := egg.FeatureLine(raw); got != want {
			t.Errorf("FeatureLine(%.40q) = %q, want %q", raw, got, want)
		}
		if got := featureLine(raw, featureMaxLineBytes); got != egg.FeatureLine(raw) {
			t.Errorf("generator and generated normalization differ on %.40q: %q", raw, got)
		}
	}
	if !egg.MatchFeature("steam_disk_space", "\x1b[33mError! App '740' state is 0x202 after update job.\x1b[0m") ||
		!egg.MatchFeature("steam_disk_space", "downloading 99%\rError! App '740' Not enough disk space.") {
		t.Error("normalized SteamCMD lines do not match")
	}
	if egg.MatchFeature("unknown", "You need to agree to the EULA in order to run the server") {
		t.Error("an unknown id matched")
	}
	// D10: the spec's patterns, exactly; D25(17): steam_disk_space is anchored.
	want := map[string][]egg.FeaturePattern{
		"eula":         {{Contains: "You need to agree to the EULA in order to run the server"}},
		"java_version": {{Contains: "UnsupportedClassVersionError"}, {Contains: "has been compiled by a more recent version of the Java Runtime"}},
		"gsl_token":    {{Contains: "Invalid server login token"}, {Contains: "No server login token"}},
		"pid_limit":    {{Contains: "unable to create native thread"}, {Contains: "pthread_create failed"}},
		"steam_disk_space": {
			{Prefix: "Error! App '", Contains: "state is 0x202"},
			{Prefix: "Error! App '", Contains: "Not enough disk space"},
		},
		// SPEC-0013 D35 (TASK-0510): the device sign-in prompt with its code.
		"hytale_oauth": {{Contains: "https://oauth.accounts.hytale.com/oauth2/device/verify?user_code=", Capture: "user_code"}},
	}
	for _, set := range egg.FeaturePatterns() {
		if !slices.Equal(set.Patterns, want[set.ID]) {
			t.Errorf("%s patterns %+v", set.ID, set.Patterns)
		}
	}
	// D25(17): no false positive without the SteamCMD prefix, and D11: the
	// line bound truncates before matching.
	for line, match := range map[string]bool{
		"Error! App '740' state is 0x202 after update job.":        true,
		"[chat] Error! App '740' state is 0x202 after update job.": false,
		"state is 0x202":        false,
		"Not enough disk space": false,
		strings.Repeat("y", 4096) + "Error! App '1' state is 0x202":      false,
		"Error! App '1' " + strings.Repeat("y", 4070) + "state is 0x202": false,
		"Error! App '1' " + strings.Repeat("y", 4060) + "state is 0x202": true,
	} {
		if got := egg.MatchFeature("steam_disk_space", line); got != match {
			t.Errorf("steam_disk_space(%.60q…) = %v", line, got)
		}
	}
}

// S-12, S-07: the pattern file has no regex field, patterns are bounded
// fixed text, and every vector and every pattern is checked.
func TestAttackSPEC0013FeaturePatternGrammar(t *testing.T) {
	ids, err := eggFeatureIDs(loadPanel(t, "contracts/openapi/panel.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	base := contractText(t, eggFeaturesSource)
	for _, tc := range []struct{ name, old, new, want string }{
		{"regex field", "      - contains: UnsupportedClassVersionError\n", "      - regex: 'Unsupported.*Error'\n        contains: UnsupportedClassVersionError\n", "field regex not found"},
		{"pattern field", "      - contains: UnsupportedClassVersionError\n", "      - pattern: '.*'\n        contains: UnsupportedClassVersionError\n", "field pattern not found"},
		{"egg-supplied id", "  - id: eula\n", "  - id: eula_custom\n", "unknown or duplicate feature id"},
		{"duplicate id", "  - id: gsl_token\n", "  - id: eula\n", "unknown or duplicate feature id"},
		{"empty contains", "      - contains: pthread_create failed\n", "      - contains: \"\"\n", "fixed text without control characters"},
		{"control character", "      - contains: pthread_create failed\n", "      - contains: \"pthread\\tcreate failed\"\n", "control"},
		{"oversized pattern", "      - contains: pthread_create failed\n", "      - contains: " + strings.Repeat("p", 257) + "\n", "fixed text without control characters"},
		{"line bound", "max_line_bytes: 4096\n", "max_line_bytes: 65536\n", "max_line_bytes 4096"},
		{"wrong vector", "  - line: \"Not enough disk space\"\n    matches: []\n", "  - line: \"Not enough disk space\"\n    matches: [steam_disk_space]\n", "want [steam_disk_space]"},
		{"missing matches", "  - line: \"Not enough disk space\"\n    matches: []\n", "  - line: \"Not enough disk space\"\n", "lacks matches"},
		{"unsorted matches", "    matches: [pid_limit, steam_disk_space]\n", "    matches: [steam_disk_space, pid_limit]\n", "sorted and unique"},
		{"pad bound", "  - pad_bytes: 70000\n", "  - pad_bytes: 200000\n", "out of bounds"},
		{"anchor", "  - id: steam_disk_space\n    patterns:\n      - prefix: \"Error! App '\"\n", "  - id: steam_disk_space\n    patterns:\n      - prefix: \"\"\n", "matches [steam_disk_space], want []"},
		{"anchors", "version: 1\n", "version: 1\nx: &a 1\n", "anchors and aliases are not allowed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseFeatureContract(strings.NewReader(replaceOnce(t, base, tc.old, tc.new)), ids)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	// A pattern without a positive vector is refused.
	untested := replaceOnce(t, base, "      - contains: No server login token\n", "      - contains: No server login token\n      - contains: Never printed by any server\n")
	if _, err := parseFeatureContract(strings.NewReader(untested), ids); err == nil || !strings.Contains(err.Error(), "has no positive vector") {
		t.Fatalf("err = %v", err)
	}
	// Every EggFeature id needs patterns.
	if _, err := parseFeatureContract(strings.NewReader(base), append(slices.Clone(ids), "new_feature")); err == nil {
		t.Fatal("an EggFeature id without patterns was accepted")
	}
}

// D1, D3, D13, D14, D30(3): the new schemas, their bounds, and the optional
// properties added to earlier schemas.
func TestSPEC0013Schemas(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	frozen := componentSchemas(t, spec0012OpenAPIFile)
	for name, added := range spec0013AddedProperties {
		for _, p := range added {
			if lookup(lookup(lookup(schemas, name), "properties"), p) == nil || lookup(lookup(lookup(frozen, name), "properties"), p) != nil {
				t.Errorf("%s.%s is not a SPEC-0013 addition", name, p)
			}
			if slices.Contains(names(lookup(lookup(schemas, name), "required")), p) {
				t.Errorf("%s.%s must stay optional", name, p)
			}
		}
	}
	for name, want := range map[string][]string{
		"NetworkMode":      {"bridge", "macvlan", "host", "custom"}, // TASK-0513 adds host and custom
		"AllocationKind":   {"port", "macvlan"},
		"BannerSeverity":   {"info", "warning", "critical"},
		"BannerAudience":   {"all", "admins"},
		"SystemBannerKind": {"maintenance", "update_in_progress", "release_keys_missing", "update_index_expired", "node_guard_failed", "mail_delivery_paused", "node_runtime_vulnerable"},                                                    // + SPEC-0012 D54
		"NotificationKind": {"backup_failed", "restore_finished", "transfer_finished", "transfer_failed", "server_install_failed", "update_available", "node_outdated", "node_offline", "recovery_words_missing", "node_runtime_vulnerable"}, // + SPEC-0012 D54
	} {
		if got := names(lookup(lookup(schemas, name), "enum")); !slices.Equal(got, want) {
			t.Errorf("%s = %v", name, got)
		}
	}
	// D30(3): bounded parameters; truncation instead of refusal.
	params := lookup(schemas, "NotificationParams")
	if lookup(params, "maxProperties").Value != "16" || lookup(lookup(params, "additionalProperties"), "maxLength").Value != "256" ||
		lookup(lookup(params, "propertyNames"), "pattern") == nil || !strings.Contains(lookup(params, "description").Value, "2 KiB") ||
		!strings.Contains(lookup(params, "description").Value, "SPEC-0008 D65") {
		t.Error("NotificationParams bounds (D30(3))")
	}
	// D30(3), SPEC-0009 D80: a link is a relative SPA path without a token.
	link := regexp.MustCompile(lookup(lookup(schemas, "SpaLink"), "pattern").Value)
	for value, ok := range map[string]bool{
		"/servers/srv_01jd0000000000000000000000/backups": true, "/admin/nodes": true, "/": true,
		"https://evil.example/x": false, "//evil.example/x": false, "/reset?token=abc": false, "/setup#token": false,
		"servers/x": false, "/a//b": false, "/a b": false, "/a\\b": false, "/..": false, "/a/./b": false, "/.hidden": false, "/v1.2/x": true,
	} {
		if link.MatchString(value) != ok {
			t.Errorf("SpaLink %q = %v", value, !ok)
		}
	}
	for name, field := range map[string]string{"Notification": "link", "Banner": "link"} {
		ref := lookup(lookup(lookup(lookup(lookup(schemas, name), "properties"), field), "oneOf").Content[0], "$ref")
		if ref == nil || ref.Value != componentPrefix+"SpaLink" {
			t.Errorf("%s.%s is not a SpaLink", name, field)
		}
	}
	// D14: banner bounds.
	text := lookup(schemas, "BannerText")
	if lookup(text, "maxLength").Value != "500" || lookup(text, "minLength").Value != "1" {
		t.Error("BannerText bounds")
	}
	if lookup(lookup(lookup(lookup(schemas, "AdminBannersUpdate"), "properties"), "banners"), "maxItems").Value != "10" ||
		lookup(lookup(lookup(lookup(schemas, "AdminBannerList"), "properties"), "data"), "maxItems").Value != "10" {
		t.Error("at most 10 admin banners (D14)")
	}
	banner := regexp.MustCompile(lookup(lookup(schemas, "BannerID"), "pattern").Value)
	for value, ok := range map[string]bool{
		"bnr_01jd0000000000000000000000": true, "system-maintenance": true, "system-node_guard_failed-node_01jd0000000000000000000000": true,
		"system-maintenance-upd_01jd0000000000000000000000": true, "ntf_01jd0000000000000000000000": false, "system-": false, "system-x-../a": false,
	} {
		if banner.MatchString(value) != ok {
			t.Errorf("BannerID %q = %v", value, !ok)
		}
	}
	read := lookup(lookup(lookup(schemas, "NotificationReadRequest"), "properties"), "ids")
	if lookup(read, "maxItems").Value != "100" || lookup(read, "minItems").Value != "1" || lookup(read, "uniqueItems").Value != "true" {
		t.Error("NotificationReadRequest bounds")
	}
	// D31(1): macvlan allocations keep the frozen required port.
	if !strings.Contains(lookup(lookup(schemas, "AllocationKind"), "description").Value, "D31(1)") ||
		!slices.Contains(names(lookup(lookup(schemas, "Allocation"), "required")), "port") {
		t.Error("AllocationKind / Allocation.port (D31(1))")
	}
	// The pool travels as NodeLink NodeSettings.macvlan (D28).
	pool := lookup(schemas, "MacvlanPool")
	if got := names(lookup(pool, "required")); !slices.Equal(got, []string{"subnet", "gateway", "ip_range"}) || !slices.Equal(mappingKeys(lookup(pool, "properties")), got) ||
		!strings.Contains(lookup(pool, "description").Value, "NodeSettings.macvlan = 14") || !strings.Contains(lookup(pool, "description").Value, "IPv4 only in v1") {
		t.Errorf("MacvlanPool = %v (D28, D32(2))", got)
	}
	if lookup(schemas, "MacvlanPoolV6") != nil {
		t.Error("D32(2): no IPv6 pool in v1")
	}
	// D32(1): the panel shows ExitReason 7.
	if reasons := names(lookup(lookup(lookup(lookup(schemas, "ServerExit"), "properties"), "reason"), "enum")); !slices.Contains(reasons, "network_guard_failed") {
		t.Errorf("ServerExit.reason = %v", reasons)
	}
	// D32(3): the lifecycle and the cross-kind collision are part of the
	// contract text the owner task reads.
	for name, phrases := range map[string][]string{
		"AllocationKind":    {"D32(3)", "transfer", "deleting the server releases it", "No selection path", "inside a pool's ip_range"},
		"MacvlanPoolChange": {"allocation_conflict", "subnet or gateway change while a macvlan server", "pending target address"},
		"SystemBannerKind":  {"node_guard_failed and release_keys_missing are critical"},
		"NotificationKind":  {"server.backups.read", "the owner, as the SPEC-0011 D13 mail"},
	} {
		for _, phrase := range phrases {
			if !strings.Contains(lookup(lookup(schemas, name), "description").Value, phrase) {
				t.Errorf("%s description lacks %q", name, phrase)
			}
		}
	}
	if !strings.Contains(lookup(lookup(lookup(schemas, "TransferCreate"), "properties"), "allocations").Value+lookup(lookup(lookup(lookup(schemas, "TransferCreate"), "properties"), "allocations"), "description").Value, "only auto is allowed") {
		t.Error("TransferCreate.allocations lacks the macvlan rule (D32(3))")
	}
	// AC-2 (D25(16), TASK-0111): no settings catalog key here, not even
	// app.default_locale; banners are a structured settings value.
	// The frozen SPEC-0013 tree (TASK-0128 baseline); SPEC-0014 adds
	// files.pull_enabled (TestSPEC0014Schemas).
	if contractText(t, spec0013Baseline+"/settings.yaml") != contractText(t, spec0012Baseline+"/settings.yaml") {
		t.Error("contracts/settings.yaml changed; SPEC-0013 adds no catalog key")
	}
}

// D11, D12, T-E01: the console event carries only the feature id.
func TestSPEC0013FeatureDetectedEvent(t *testing.T) {
	ids, err := eggFeatureIDs(loadPanel(t, "contracts/openapi/panel.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		wire := `{"type":"feature_detected","feature":"` + id + `"}`
		decoded, err := ws.DecodeServerMessage([]byte(wire))
		if err != nil {
			t.Fatalf("decode %s: %v", wire, err)
		}
		event, ok := decoded.(ws.ServerFeatureDetected)
		if !ok || string(event.Feature) != id {
			t.Fatalf("decoded %#v", decoded)
		}
		again, err := ws.EncodeServerMessage(event)
		if err != nil || string(again) != wire {
			t.Fatalf("encode = %s, %v", again, err)
		}
	}
	for _, wire := range []string{
		`{"type":"feature_detected","feature":"custom"}`,
		`{"type":"feature_detected","feature":"eula","line":"You need to agree"}`,
		`{"type":"feature_detected"}`,
	} {
		if _, err := ws.DecodeServerMessage([]byte(wire)); err == nil {
			t.Errorf("accepted %s", wire)
		}
	}
	if _, err := ws.DecodeClientMessage([]byte(`{"type":"feature_detected","feature":"eula"}`)); err == nil {
		t.Error("a client may not send feature_detected")
	}
}

// D30(1), D30(2): no new event; not_recorded gains exactly the notification
// reads and the banner dismissal; there is no server:feature.eula_accepted.
func TestSPEC0013ActivityDelta(t *testing.T) {
	baseline, err := parseActivityCatalog(strings.NewReader(contractText(t, spec0012Baseline+"/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	// The frozen SPEC-0013 tree (TASK-0128 baseline); SPEC-0014's delta is
	// TestSPEC0014ActivityDelta.
	current, err := parseActivityCatalog(strings.NewReader(contractText(t, spec0013Baseline+"/activity.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(baseline.Events)
	b, _ := json.Marshal(current.Events)
	if string(a) != string(b) {
		t.Error("SPEC-0013 adds or changes no event (D30(1))")
	}
	for _, e := range current.Events {
		if strings.Contains(e.Name, "feature") && strings.Contains(e.Name, "eula") {
			t.Errorf("%s exists (D30(2) removed it)", e.Name)
		}
	}
	wantNotRecorded := append(slices.Clone(baseline.NotRecorded), spec0013NotRecorded...)
	slices.Sort(wantNotRecorded)
	if !slices.Equal(current.NotRecorded, wantNotRecorded) {
		t.Errorf("not_recorded %v, want the frozen list plus %v", current.NotRecorded, spec0013NotRecorded)
	}
	for _, op := range spec0013Manifest {
		if op.Method == "GET" {
			continue
		}
		if slices.Contains(current.NotRecorded, op.ID) != slices.Contains(spec0013NotRecorded, op.ID) {
			t.Errorf("%s not_recorded drift", op.ID)
		}
	}
	// updateAdminBanners records admin:settings.update (internal/panel/activity
	// TestWriteOperationCoverage pins the event).
	if slices.Contains(current.NotRecorded, "updateAdminBanners") {
		t.Error("updateAdminBanners must be recorded")
	}
}

// The SPEC-0012 baseline is the frozen TASK-0111 contract tree (3abae31); the
// access matrix is unchanged by SPEC-0013.
func TestSPEC0012BaselineHashes(t *testing.T) {
	var hashes map[string]string
	if err := json.Unmarshal([]byte(contractText(t, "tools/gen/testdata/spec0012-baseline-hashes.json")), &hashes); err != nil {
		t.Fatal(err)
	}
	if len(hashes) != 8 || !slices.Equal(slices.Sorted(maps.Keys(hashes)), []string{"access.yaml", "activity.yaml", "errors.yaml", "halvo/daemon/v1/node_link.proto", "openapi/daemon.yaml", "openapi/panel.yaml", "permissions.yaml", "settings.yaml"}) {
		t.Fatalf("%d pinned baseline files, want 8", len(hashes))
	}
	for file, want := range hashes {
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(contractText(t, spec0012Baseline+"/"+file)))); got != want {
			t.Errorf("%s hash %s, want %s", file, got, want)
		}
	}
	// The frozen SPEC-0013 tree (TASK-0128 baseline); SPEC-0014 adds
	// permissions but no access class (TestSPEC0013BaselineHashes).
	if contractText(t, spec0013Baseline+"/access.yaml") != contractText(t, spec0012Baseline+"/access.yaml") {
		t.Error("the SPEC-0013 access matrix changed; SPEC-0013 uses the existing classes")
	}
	if contractText(t, spec0013PermissionsFile) != contractText(t, spec0012PermissionsFile) {
		t.Error("the SPEC-0013 permissions changed; SPEC-0013 adds no permission")
	}
}

// D28, SPEC-0011 D39: the contract is additive to the frozen SPEC-0012 tree
// (TASK-0111), and dropping or changing a frozen operation is refused.
func TestAttackSPEC0013FrozenBaseline(t *testing.T) {
	base, err := loadBaseline(baselineInputs{
		openAPI:     strings.NewReader(contractText(t, spec0012OpenAPIFile)),
		errors:      strings.NewReader(contractText(t, spec0012ErrorsFile)),
		permissions: strings.NewReader(contractText(t, spec0012PermissionsFile)),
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
		{"frozen SPEC-0012 code dropped", inOperation(t, text, "startPanelUpdate", "update_in_progress, ", ""), "no longer lists the error code update_in_progress"},
		{"frozen SPEC-0012 permission changed", inOperation(t, text, "getUpdates", "x-halvo-permission: admin.updates.read", "x-halvo-permission: admin.settings.read"), "getUpdates changed its security or permission"},
		{"TASK-0179 operation dropped", strings.Replace(text, "operationId: getAccountAdminGrants", "operationId: getAccountAdminGrantsRenamed", 1), "getAccountAdminGrants"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkAdditive(base, load(tc.text)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
