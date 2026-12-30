package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"

	catalogerrors "github.com/halvo/halvo/gen/errors"
	panel "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/gen/ws"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// TASK-0007 AC-5: the eight TASK-0003 codes are unchanged and every new code
// has the SPEC-0001 status.
func TestGeneratedErrorCatalogM1(t *testing.T) {
	task0003 := map[catalogerrors.Code]catalogerrors.Definition{
		"bad_request":       {Type: "urn:halvo:problem:bad_request", Title: "Bad request", Status: 400},
		"unauthorized":      {Type: "urn:halvo:problem:unauthorized", Title: "Authentication required", Status: 401},
		"forbidden":         {Type: "urn:halvo:problem:forbidden", Title: "Permission denied", Status: 403},
		"not_found":         {Type: "urn:halvo:problem:not_found", Title: "Resource not found", Status: 404},
		"conflict":          {Type: "urn:halvo:problem:conflict", Title: "Resource conflict", Status: 409},
		"validation_failed": {Type: "urn:halvo:problem:validation_failed", Title: "Validation failed", Status: 422},
		"rate_limited":      {Type: "urn:halvo:problem:rate_limited", Title: "Too many requests", Status: 429},
		"internal":          {Type: "urn:halvo:problem:internal", Title: "Internal server error", Status: 500},
	}
	m1 := map[catalogerrors.Code]int{
		"invalid_credentials": 401, "cross_origin_rejected": 403, "idempotency_key_reused": 422, "node_offline": 409,
		"server_not_ready": 409, "server_busy": 409, "enrollment_token_invalid": 401, "node_auth_failed": 401,
		"command_expired": 409, "start_timeout": 504, "start_canceled": 409, "process_exited": 409, "node_full": 409,
		"command_lost": 504, "event_buffer_full": 503, "disk_reserve_exceeded": 507, "image_not_allowed": 422,
		"image_unavailable": 409, "runtime_failed": 500, "token_invalid": 401, "token_expired": 401,
		"server_not_running": 409, "message_too_large": 413,
	}
	all := catalogerrors.All()
	if len(all) != len(task0003)+len(m1)+len(spec0002ErrorStatuses)+len(spec0003ErrorStatuses)+len(spec0004ErrorStatuses)+len(spec0005ErrorStatuses)+len(spec0006ErrorStatuses)+len(spec0007ErrorStatuses)+len(spec0008ErrorStatuses)+len(spec0009ErrorStatuses)+len(spec0010ErrorStatuses)+len(spec0011ErrorStatuses)+len(spec0012ErrorStatuses)+len(spec0013ErrorStatuses)+len(spec0014ErrorStatuses)+len(spec0012D58ErrorStatuses)+len(task0510ErrorStatuses)+len(task0511ErrorStatuses)+len(task0512ErrorStatuses)+len(task0513ErrorStatuses)+len(task0514ErrorStatuses)+len(task0526ErrorStatuses) || !slices.IsSorted(all) {
		t.Fatalf("catalog = %v", all)
	}
	for code, want := range task0003 {
		if got, ok := catalogerrors.Describe(code); !ok || got != want {
			t.Errorf("TASK-0003 code %s changed: %+v", code, got)
		}
	}
	for code, status := range m1 {
		got, ok := catalogerrors.Describe(code)
		if !ok || got.Status != status || got.Type != "urn:halvo:problem:"+string(code) || strings.TrimSpace(got.Title) == "" {
			t.Errorf("M1 code %s = %+v, %v", code, got, ok)
		}
	}
}

// TASK-0007 AC-5: the three new permissions exactly as SPEC-0001 lists them;
// the four TASK-0003 permissions unchanged.
func TestGeneratedPermissionsM1(t *testing.T) {
	want := map[permissions.Permission]permissions.Description{
		"server.details.read":    {Key: "server.details.read", Group: "details", Action: "read", Scope: "server", DescriptionEN: "See the server and its state.", DescriptionDE: "Server und Status ansehen.", GrantableTo: []permissions.GrantTarget{"admin_role", "api_key", "subuser"}},
		"server.console.command": {Key: "server.console.command", Group: "console", Action: "command", Scope: "server", DescriptionEN: "Send console commands.", DescriptionDE: "Konsolenbefehle senden.", GrantableTo: []permissions.GrantTarget{"admin_role", "api_key", "subuser"}},
		"admin.servers.create":   {Key: "admin.servers.create", Group: "servers", Action: "create", Scope: "admin", DescriptionEN: "Create servers on any node.", DescriptionDE: "Server auf beliebigen Knoten anlegen.", GrantableTo: []permissions.GrantTarget{"admin_role", "api_key"}},
		"server.console.read":    {Key: "server.console.read", Group: "console", Action: "read", Scope: "server", DescriptionEN: "Read the server console.", DescriptionDE: "Serverkonsole lesen.", GrantableTo: []permissions.GrantTarget{"admin_role", "api_key", "subuser"}},
		"server.power.start":     {Key: "server.power.start", Group: "power", Action: "start", Scope: "server", DescriptionEN: "Start the server.", DescriptionDE: "Server starten.", GrantableTo: []permissions.GrantTarget{"admin_role", "api_key", "subuser"}},
		"server.power.stop":      {Key: "server.power.stop", Group: "power", Action: "stop", Scope: "server", DescriptionEN: "Stop the server.", DescriptionDE: "Server stoppen.", GrantableTo: []permissions.GrantTarget{"admin_role", "api_key", "subuser"}},
		"admin.nodes.manage":     {Key: "admin.nodes.manage", Group: "nodes", Action: "manage", Scope: "admin", DescriptionEN: "Manage daemon nodes.", DescriptionDE: "Daemon-Knoten verwalten.", GrantableTo: []permissions.GrantTarget{"admin_role", "api_key"}},
	}
	if len(permissions.All()) != len(want)+len(spec0002Permissions)+len(spec0003Permissions)+2+len(spec0005Permissions)+len(spec0006PermissionKeys)+len(spec0007PermissionKeys)+len(spec0008PermissionKeys)+len(spec0009PermissionKeys)+len(spec0010PermissionKeys)+len(spec0011PermissionKeys)+len(spec0012PermissionKeys)+len(spec0014PermissionKeys)+len(task0491PermissionKeys)+len(task0508PermissionKeys)+len(task0509PermissionKeys)+len(task0510PermissionKeys) {
		t.Fatalf("permissions = %v", permissions.All())
	}
	for key, description := range want {
		if got, ok := permissions.Describe(key); !ok || !reflect.DeepEqual(got, withSpec0010Description(description)) {
			t.Errorf("%s = %+v, want %+v", key, got, description)
		}
	}
}

// TASK-0007 AC-1: the operation → permission table with by-field rows expanded,
// for every generated server operation and nothing else (S-01).
// AC: SPEC-0001 AC-05
func TestGeneratedOperationTable(t *testing.T) {
	type row struct {
		id, method, path string
		authenticated    bool
		field, value     string
		permission       permissions.Permission
		none             bool
	}
	want := []row{
		{"changePassword", "POST", "/api/client/account/password", true, "", "", "", true},
		{"confirmEggImport", "POST", "/api/application/egg-imports/{import_id}/confirm", true, "", "", permissions.AdminEggsManage, false},
		{"createConsoleToken", "POST", "/api/client/servers/{server_id}/console-token", true, "", "", permissions.ServerConsoleRead, false},
		{"createEgg", "POST", "/api/application/eggs", true, "", "", permissions.AdminEggsManage, false},
		{"createEggImport", "POST", "/api/application/egg-imports", true, "", "", permissions.AdminEggsManage, false},
		{"createEnrollmentToken", "POST", "/api/application/nodes/{node_id}/enrollment-token", true, "", "", permissions.AdminNodesManage, false},
		{"createFilesToken", "POST", "/api/client/servers/{server_id}/files-token", true, "", "", permissions.ServerFilesRead, false},
		{"createNode", "POST", "/api/application/nodes", true, "", "", permissions.AdminNodesManage, false},
		{"createServer", "POST", "/api/application/servers", true, "", "", permissions.AdminServersCreate, false},
		{"createServer", "POST", "/api/application/servers", true, "from_backup_id", "", permissions.AdminBackupsManage, false},
		{"deleteEgg", "DELETE", "/api/application/eggs/{egg_id}", true, "", "", permissions.AdminEggsManage, false},
		{"getAdminServer", "GET", "/api/application/servers/{server_id}", true, "", "", permissions.AdminServersRead, false},
		{"getEgg", "GET", "/api/application/eggs/{egg_id}", true, "", "", permissions.AdminEggsRead, false},
		{"getEggImport", "GET", "/api/application/egg-imports/{import_id}", true, "", "", permissions.AdminEggsManage, false},
		{"getHealth", "GET", "/api/client/health", false, "", "", "", true},
		{"getNode", "GET", "/api/application/nodes/{node_id}", true, "", "", permissions.AdminNodesManage, false},
		{"getServer", "GET", "/api/client/servers/{server_id}", true, "", "", permissions.ServerDetailsRead, false},
		{"getSession", "GET", "/api/client/auth/session", true, "", "", "", true},
		{"getSftpDetails", "GET", "/api/client/servers/{server_id}/sftp", true, "", "", permissions.ServerFilesSftp, false},
		{"listEggs", "GET", "/api/application/eggs", true, "", "", permissions.AdminEggsRead, false},
		{"listNodes", "GET", "/api/application/nodes", true, "", "", permissions.AdminNodesManage, false},
		{"listServers", "GET", "/api/client/servers", true, "", "", permissions.ServerDetailsRead, false},
		{"login", "POST", "/api/client/auth/login", false, "", "", "", true},
		{"logout", "POST", "/api/client/auth/logout", true, "", "", "", true},
		{"powerServer", "POST", "/api/client/servers/{server_id}/power", true, "action", "start", permissions.ServerPowerStart, false},
		{"powerServer", "POST", "/api/client/servers/{server_id}/power", true, "action", "stop", permissions.ServerPowerStop, false},
		{"refreshEgg", "POST", "/api/application/eggs/{egg_id}/refresh", true, "", "", permissions.AdminEggsManage, false},
		{"reinstallServer", "POST", "/api/application/servers/{server_id}/reinstall", true, "", "", permissions.AdminServersReinstall, false},
		{"updateEgg", "PUT", "/api/application/eggs/{egg_id}", true, "", "", permissions.AdminEggsManage, false},
		{"updateNodeSettings", "PATCH", "/api/application/nodes/{node_id}", true, "", "", permissions.AdminNodesManage, false},
		{"updateServerResources", "PATCH", "/api/application/servers/{server_id}/resources", true, "", "", permissions.AdminServersResources, false},
		// SPEC-0005 D31: the two new power values, after start and stop (enum order).
		{"powerServer", "POST", "/api/client/servers/{server_id}/power", true, "action", "restart", permissions.ServerPowerRestart, false},
		{"powerServer", "POST", "/api/client/servers/{server_id}/power", true, "action", "kill", permissions.ServerPowerStop, false},
	}
	// SPEC-0005 § Contract delta: the 26 new operations (spec0005_test.go).
	for id, op := range spec0005Operations {
		want = append(want, row{id, op.method, op.path, true, "", "", op.permission, false})
	}
	for id, op := range spec0006Operations {
		want = append(want, row{id, op.method, op.path, true, "", "", op.permission, false})
	}
	for id, op := range spec0007Operations {
		want = append(want, row{id, op.method, op.path, true, "", "", op.permission, op.permission == ""})
	}
	for _, op := range spec0008Manifest {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, op.Permission == ""})
	}
	for _, op := range spec0009Manifest {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, op.Permission == ""})
	}
	for _, op := range spec0010Manifest {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, op.Permission == ""})
	}
	for _, op := range spec0011Manifest {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, op.Permission == ""})
	}
	for _, op := range spec0012Manifest {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, op.Permission == ""})
	}
	for _, op := range spec0013Manifest {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, op.Permission == ""})
	}
	for _, op := range spec0014Manifest {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, op.Permission == ""})
	}
	for _, op := range task0148Manifest {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, op.Permission == ""})
	}
	for _, op := range spec0015D67Manifest {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, false})
	}
	for _, op := range task0450Manifest {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, op.Permission == ""})
	}
	for _, op := range task0218Manifest {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, false})
	}
	for _, op := range task0222Manifest {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, false})
	}
	for _, op := range task0343Manifest {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, false})
	}
	op := task0491Operation
	want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, false})
	for _, op := range slices.Concat(task0508Operations, task0509Operations, task0510Operations, task0511Operations, task0512Operations, task0514Operations, task0666Operations, task0704Operations) {
		want = append(want, row{op.ID, op.Method, op.Path, op.Authenticated, "", "", op.Permission, op.Permission == ""})
	}
	// SPEC-0010 D2, D3: the sanctioned manage → read re-annotations.
	for i := range want {
		want[i].permission = withSpec0010Permission(want[i].id, want[i].permission)
	}
	slices.SortStableFunc(want, func(a, b row) int { return strings.Compare(a.id, b.id) })
	rules := permissions.Rules()
	if len(rules) != len(want) {
		t.Fatalf("rules = %+v", rules)
	}
	for i, rule := range rules {
		got := row{rule.OperationID, rule.Method, rule.Path, rule.Authenticated, rule.Field, rule.Value, rule.Permission, rule.None}
		if got != want[i] {
			t.Errorf("rule %d = %+v, want %+v", i, got, want[i])
		}
		if rule.None == (rule.Permission != "") {
			t.Errorf("rule %d mixes None and a permission", i)
		}
		if !rule.None {
			if _, ok := permissions.Describe(rule.Permission); !ok {
				t.Errorf("rule %d names an unknown permission", i)
			}
		}
	}
	rules[0].Permission = "mutated"
	if permissions.Rules()[0].Permission == "mutated" {
		t.Fatal("Rules exposes mutable state")
	}
	if power := permissions.OperationRules("powerServer"); len(power) != 4 {
		t.Fatalf("power rules = %+v", power)
	}
	if unknown := permissions.OperationRules("unknown"); len(unknown) != 0 {
		t.Fatalf("unknown operation has rules: %+v", unknown)
	}

	// Every generated strict-server method has rules and error codes, and the
	// table names no operation the server does not have.
	server := reflect.TypeFor[panel.StrictServerInterface]()
	operations := map[string]bool{}
	for i := range server.NumMethod() {
		name := server.Method(i).Name
		id := strings.ToLower(name[:1]) + name[1:]
		operations[id] = true
		if len(permissions.OperationRules(id)) == 0 {
			t.Errorf("operation %s has no permission rule", id)
		}
		if codes, ok := catalogerrors.OperationErrors(id); !ok || len(codes) == 0 {
			t.Errorf("operation %s has no error codes", id)
		}
	}
	for _, rule := range rules {
		if !operations[rule.OperationID] {
			t.Errorf("rule for unknown operation %s", rule.OperationID)
		}
	}
}

func TestGeneratedOperationErrors(t *testing.T) {
	health, ok := catalogerrors.OperationErrors("getHealth")
	if !ok || !slices.Equal(health, []catalogerrors.Code{catalogerrors.Internal, catalogerrors.RateLimited}) {
		t.Fatalf("health errors = %v", health)
	}
	power, _ := catalogerrors.OperationErrors("powerServer")
	for _, code := range []catalogerrors.Code{catalogerrors.NodeOffline, catalogerrors.ServerNotReady, catalogerrors.ServerBusy, catalogerrors.Forbidden, catalogerrors.CrossOriginRejected} {
		if !slices.Contains(power, code) {
			t.Errorf("power lacks %s", code)
		}
	}
	create, _ := catalogerrors.OperationErrors("createServer")
	if !slices.Contains(create, catalogerrors.NodeFull) || !slices.Contains(create, catalogerrors.IdempotencyKeyReused) {
		t.Errorf("createServer errors = %v", create)
	}
	health[0] = "mutated"
	if fresh, _ := catalogerrors.OperationErrors("getHealth"); fresh[0] != catalogerrors.Internal {
		t.Fatal("OperationErrors exposes mutable state")
	}
	if _, ok := catalogerrors.OperationErrors("unknown"); ok {
		t.Fatal("unknown operation has error codes")
	}
}

func goldenSections(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile("testdata/health.golden")
	if err != nil {
		t.Fatal(err)
	}
	sections, name := map[string]string{}, ""
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if header, ok := strings.CutPrefix(line, "== "); ok {
			name = strings.TrimSpace(header)
			continue
		}
		if name != "" {
			sections[name] += line
		}
	}
	return sections
}

func yamlBlock(t *testing.T, text, start, end string) string {
	t.Helper()
	i := strings.Index(text, start)
	j := strings.Index(text[i+len(start):], end)
	if i < 0 || j < 0 {
		t.Fatalf("block %q not found", start)
	}
	return text[i : i+len(start)+j]
}

// TASK-0007 AC-4: /api/client/health keeps its wire format byte for byte; the
// contract only gains the two metadata extensions.
func TestHealthWireFormatGolden(t *testing.T) {
	golden := goldenSections(t)
	contract := contractText(t, "contracts/openapi/panel.yaml")
	path := yamlBlock(t, contract, "  /api/client/health:\n", "  /api/client/auth/login:\n")
	path = replaceOnce(t, path, "      x-halvo-permission: none\n", "")
	path = replaceOnce(t, path, "      x-halvo-errors: [internal, rate_limited]\n", "")
	// SPEC-0009 D63: the public route class, metadata only.
	path = replaceOnce(t, path, "      x-halvo-access: public\n", "")
	// SPEC-0011 D29: the transfer annotation, metadata only.
	path = replaceOnce(t, path, "      x-halvo-transfer: allowed\n", "")
	if path != golden["path"] {
		t.Fatalf("health path item changed beyond the extensions:\n%s", path)
	}
	if schema := yamlBlock(t, contract, "    Health:\n", "    Problem:\n"); schema != golden["schema"] {
		t.Fatalf("Health schema changed:\n%s", schema)
	}

	var fields []string
	health := reflect.TypeFor[panel.Health]()
	for i := range health.NumField() {
		field := health.Field(i)
		fields = append(fields, fmt.Sprintf("%s %s `%s`\n", field.Name, field.Type, field.Tag))
	}
	if got := strings.Join(fields, ""); got != golden["go type"] {
		t.Fatalf("generated Health type changed:\n%s", got)
	}

	mux := http.NewServeMux()
	handler := panel.HandlerFromMux(panel.NewStrictHandler(versionFixture{}, nil), mux)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/client/health", nil))
	response := fmt.Sprintf("status: %d\ncontent-type: %s\nbody (one JSON line, newline-terminated): %s", recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body.String())
	if response != golden["response"] {
		t.Fatalf("health response changed:\n%q\nwant\n%q", response, golden["response"])
	}
	if len(recorder.Header().Values("Set-Cookie")) != 0 {
		t.Fatal("health sets a cookie")
	}
}

type versionFixture struct{ panel.StrictServerInterface }

func (versionFixture) GetHealth(context.Context, panel.GetHealthRequestObject) (panel.GetHealthResponseObject, error) {
	return panel.GetHealth200JSONResponse{Status: panel.Ok, Version: "1.2.3"}, nil
}

// The SHA-256 of the M1 node_link.proto, TASK-0007's final file (commit
// abb55c1), the baseline that `buf breaking` checks against in every
// `go run ./tools/gen` since SPEC-0002 (TASK-0016 AC-2). It extends
// TASK-0003's file (36a74c4f…), which was the baseline before.
const m1NodeLinkSHA256 = "52c56b5d450b33aa3399f7143bbf3a11f5695754d86d347e472d64d9fce4be0d"

// TASK-0007 AC-2: the TASK-0003 surface is unchanged; everything else is added.
// AC: SPEC-0001 AC-05
func TestNodeLinkCompatibility(t *testing.T) {
	baseline, err := os.ReadFile("breaking/halvo/daemon/v1/node_link.proto")
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(baseline); hex.EncodeToString(sum[:]) != m1NodeLinkSHA256 {
		t.Fatal("the buf breaking baseline is not the M1 node_link.proto")
	}
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	if file.Path() != "halvo/daemon/v1/node_link.proto" || file.Package() != "halvo.daemon.v1" {
		t.Fatalf("file = %s, package = %s", file.Path(), file.Package())
	}
	nodeLink := file.Services().ByName("NodeLink")
	for _, rpc := range []struct {
		name, input, output string
		streaming           bool
	}{
		{"Hello", "HelloRequest", "HelloResponse", false},
		{"Connect", "ConnectRequest", "ConnectResponse", true},
		{"GetServer", "GetServerRequest", "GetServerResponse", false},
	} {
		method := nodeLink.Methods().ByName(protoreflect.Name(rpc.name))
		if method == nil || string(method.Input().Name()) != rpc.input || string(method.Output().Name()) != rpc.output ||
			method.IsStreamingClient() != rpc.streaming || method.IsStreamingServer() != rpc.streaming {
			t.Errorf("NodeLink.%s has an unexpected signature", rpc.name)
		}
	}
	// SPEC-0003 adds AuthenticateSftp, RenewSftpSessions and
	// GetRevocationSnapshot (TestNodeLinkSPEC0003Delta), SPEC-0009
	// AuthenticateSftpKey (TestSPEC0009NodeLinkNumbers).
	if nodeLink.Methods().Len() != 7 {
		t.Errorf("NodeLink has %d methods", nodeLink.Methods().Len())
	}
	enroll := file.Services().ByName("EnrollLink").Methods().ByName("Enroll")
	if enroll == nil || enroll.Input().Name() != "EnrollRequest" || enroll.Output().Name() != "EnrollResponse" || enroll.IsStreamingClient() || enroll.IsStreamingServer() {
		t.Error("EnrollLink.Enroll has an unexpected signature")
	}
	version := file.Messages().ByName("HelloRequest").Fields().ByNumber(1)
	if version == nil || version.Name() != "version" || version.Kind() != protoreflect.StringKind || version.Cardinality() != protoreflect.Optional || version.HasPresence() {
		t.Error("HelloRequest.version = 1 changed")
	}
	for _, procedure := range []string{daemonv1connect.NodeLinkHelloProcedure, daemonv1connect.NodeLinkConnectProcedure, daemonv1connect.NodeLinkGetServerProcedure, daemonv1connect.EnrollLinkEnrollProcedure} {
		if !strings.HasPrefix(procedure, "/halvo.daemon.v1.") {
			t.Errorf("procedure %s", procedure)
		}
	}
}

func fieldNames(message protoreflect.MessageDescriptor) []string {
	var names []string
	for i := range message.Fields().Len() {
		names = append(names, string(message.Fields().Get(i).Name()))
	}
	return names
}

// TASK-0007 negative case 2 and TASK-0016 negative case 3 (T-P04): ServerSpec
// holds only the SPEC-0001 and SPEC-0002 fields, and no NodeLink message
// carries mounts, network settings, privileges or host paths. SPEC-0011 D23
// supersedes "no mounts" for exactly ServerSpec.mounts: panel-validated mount
// references the daemon re-validates (reviewed below); SPEC-0013 D21
// supersedes "no network settings" for exactly ServerSpec.network.
func TestNodeLinkCarriesNoHostAccess(t *testing.T) {
	file := daemonv1.File_halvo_daemon_v1_node_link_proto
	for message, want := range map[string][]string{
		"ServerSpec": {"server_id", "generation", "image", "startup_argv", "environment", "limits", "stop", "stop_timeout_seconds", "started_pattern", "startup_timeout_seconds",
			"started", "config_files", "install", "container_port", "redacted_variables", "runtime", "cpu", "jvm",
			"ports", "suspended", "egress_ip", "mounts", "network", "features", "crash_policy", "io_weight", "file_denylist", "docker_labels", "tmpfs_size_mib", "tmpfs_exec", "startup_mode", "pool_project_id", "timezone", "autostart"},
		"PortBinding":      {"host_ip", "host_port", "container_port", "primary"},
		"ServerPorts":      {"server_id", "container_id", "ports"},
		"ServerLimits":     {"memory_bytes", "cpu_percent", "disk_bytes", "pids", "unlimited_disk", "unlimited_cpu", "swap_mib"},
		"StartedDetection": {"substrings", "regexes", "strip_ansi"},
		"ConfigFile":       {"path", "parser", "create", "edits", "path_template"},
		"ConfigEdit":       {"key", "value", "type", "when_current_equals", "when_current_matches"},
		"InstallSpec":      {"image", "shell", "script", "timeout_seconds", "rootfs"},
		"InstallServer":    {"server_id", "generation", "reinstall"},
		"InstallOutcome":   {"exit_code", "log_tail", "log_truncated"},
	} {
		if got := fieldNames(file.Messages().ByName(protoreflect.Name(message))); !slices.Equal(got, want) {
			t.Errorf("%s fields = %v", message, got)
		}
	}
	// Reviewed names that contain a forbidden word but carry no host access.
	reviewed := map[string]string{
		"ServerSpec.container_port":      "the port the game binds inside the container (SPEC-0002 D45); never a host port",
		"ConfigFile.path":                "a literal path relative to the server volume, opened only through internal/daemon/fs (S-12)",
		"SystemInfo.userland_proxy":      "read-only Docker configuration observation (SPEC-0004)",
		"SystemInfo.cpu_burst_supported": "read-only cgroup capability (SPEC-0004)",
		"SystemInfo.legacy_volume_count": "read-only migration inventory (SPEC-0004)",
		"ConnectRequest.resource_report": "bounded resource sample from daemon, not an instruction (SPEC-0004)",
		"SystemInfo.userns_remap":        "a report from the daemon to the panel (SPEC-0002 D29), not an instruction",
		// SPEC-0003: reports from the daemon and authorization data, never
		// an instruction to open a port or reach a host resource.
		"SftpInfo.port":                       "the port of the daemon's own SFTP listener, reported to the panel (SPEC-0003 D37)",
		"SftpInfo.host_key_fingerprint":       "the fingerprint of the daemon's SSH host key, reported to the panel",
		"UserVersion.user_id":                 "a panel user ID in a revocation entry (SPEC-0003 D42)",
		"RevocationEntry.user":                "the user target of a revocation entry",
		"GetRevocationSnapshotResponse.users": "panel user versions of the revocation snapshot",
		"AuthenticateSftpRequest.username":    "the panel username of an SFTP login (SPEC-0003 D12)",
		"AuthenticateSftpKeyRequest.username": "the panel username of a public-key SFTP login (SPEC-0009 D22)",
		"AuthenticateSftpResponse.user_id":    "the panel user of an SFTP grant",
		"ActivityEvent.user_id":               "a panel user ID reporting a node activity, never an operating-system user (SPEC-0008 D9)",
		"SftpLease.user_id":                   "the panel user of an SFTP lease",
		// SPEC-0005 D12, T-P04: host port publishing carries only literal
		// addresses and ports, validated by the daemon and published through
		// Docker only; never a host name, interface, network mode or path.
		"ServerSpec.ports":                     "literal host bindings (PortBinding), validated by the daemon before any Docker call (SPEC-0005 D12)",
		"PortBinding.host_ip":                  "a literal, canonical address of an allowed form (SPEC-0005 D2, D12); never a host name",
		"PortBinding.host_port":                "a host port 1024–65535, never the daemon's API or SFTP port (SPEC-0005 D3, D12)",
		"PortBinding.container_port":           "the port inside the container the binding maps to (SPEC-0005 D6)",
		"ServerPorts.ports":                    "a report of the bindings a running container holds (SPEC-0005 D44)",
		"HelloRequest.applied_ports":           "a report from the daemon to the panel (SPEC-0005 D60), not an instruction",
		"StartOutcome.applied_port_set":        "a hash of the published binding set, a report (SPEC-0005 D60, D70)",
		"ContainerAccess.port":                 "narrow admin-declared database TCP INPUT exception, validated against protected tuples (SPEC-0007 D41/D56)",
		"ProtectedTuple.port":                  "deny-only real panel/PostgreSQL port, never an access grant (SPEC-0007 D56)",
		"RepositoryAccess.user":                "a gateway username equal to repository_id, never an OS user (SPEC-0006 D6)",
		"ManagementOutcome.sample_failed_path": "read-only snapshot-relative failure report, never a host path instruction (SPEC-0006 D85)",
		"SystemInfo.api_port":                  "the daemon's own data-path port, reported so allocations avoid it (SPEC-0005 D3)",
		// SPEC-0011 D16–D19, D23, D31–D34 (T-X02): admin-defined mount
		// references, re-validated by the daemon against its own rules,
		// which the panel cannot override; a failing mount is skipped.
		"ServerSpec.mounts":           "≤ 32 mount references the daemon re-validates beneath its --mount-root allowlist (SPEC-0011 D16, D19, D23)",
		"Mount.mount_id":              "the panel ID of a mount (mnt_…), no host access",
		"Mount.source_path":           "resolved only beneath an operator-configured --mount-root with openat2(RESOLVE_BENEATH|RESOLVE_NO_SYMLINKS), never a Halvo or system directory (SPEC-0011 D16, D33)",
		"Mount.target_path":           "a container path below /mnt/ (SPEC-0011 D32), never inside /home/container",
		"SkippedMount.mount_id":       "a report of a refused mount (SPEC-0011 D19)",
		"StartOutcome.skipped_mounts": "a report of the mounts the daemon refused for a start (SPEC-0011 D19)",
		// SPEC-0013 D1, D3, D21 (T-P04, T-N01): only a mode and the server's
		// pool address, which the daemon re-checks against its own
		// --macvlan-parent and the node pool; never an interface, a Docker
		// network name, a capability or a host network.
		"ServerSpec.network": "mode bridge|macvlan and the pool address (ServerNetwork); the daemon refuses macvlan without --macvlan-parent or outside the node pool (SPEC-0013 D1, D21)",
		// SPEC-0014 D22, D23, D57 (TASK-0128): reports from the daemon.
		// SPEC-0012 D58: a boolean capability report, no host port.
		"HelloRequest.supports_panel_origins":   "a daemon capability report for authenticated browser origins (SPEC-0012 D58), never a host port or access grant",
		"NodeRuntimeReport.io_weight_supported": "a report of the daemon's IO weight probe (SPEC-0014 D49), not an instruction",
		"ServerResources.network_rx_bytes":      "a counter read from the container's netns (SPEC-0014 D57), not a network setting",
		"ServerResources.network_tx_bytes":      "a counter read from the container's netns (SPEC-0014 D57), not a network setting",
		// TASK-0240 (audit J-10): a report of the daemon's read-only
		// firewall check, shown to the admin; the panel never sends it.
		"NodeCheck.firewall_blocked_ports":               "a report of halvod's own inbound ports an active ufw or firewalld does not allow (TASK-0240), read only, never an instruction",
		"NodeRuntimeReport.unsupported_node_settings":    "read-only daemon report of allowlisted field names, at most 18 on v1.13 (TASK-0508, TASK-0512)",
		"NodeSettings.sftp_max_sessions_per_user_server": "numeric SFTP session cap per panel user/server pair, not an OS user selector (TASK-0509)",
		"NodeSettings.dns_servers":                       "up to three literal container resolvers, no loopback or link-local targets and no firewall changes (TASK-0508 F2-ER-10)",
		// TASK-0510 (F1-06, v1.13): a flag, not a path; the rendered path is
		// one segment per value and opened only through internal/daemon/fs.
		"ConfigFile.path_template": "a flag that renders ConfigFile.path in the config_path template location (one path segment per value), opened only through internal/daemon/fs (S-05, S-12)",
		// TASK-0511 (v1.13): pull targets are matched as data and stay behind
		// the always-denied addresses; exports are backup files, not ports;
		// device and inode are compared for equality only.
		"PullAllowEntry.host":                    "a private pull target matched as data, after the always-denied addresses (SPEC-0014 D78, S-15)",
		"PullAllowEntry.ports":                   "1–16 explicit target ports of a private pull target (SPEC-0014 D78), never a published port",
		"HelloRequest.supports_backup_exports":   "a daemon capability report for backup export files (SPEC-0006 D124), no port",
		"NodeSettings.backup_export_max_bytes":   "the byte budget of backup export files (SPEC-0006 D124), no port",
		"PrepareBackupDownload.resumable_export": "asks for an export file in the daemon's own export area (SPEC-0006 D124), no port",
		"OperationEvent.export_progress":         "a report on a backup export (SPEC-0006 D124), no port",
		"OperationEvent.export_ready":            "a report on a backup export (SPEC-0006 D124), no port",
		"Command.drop_backup_export":             "deletes the backup export of a deleted backup in the daemon's own export area (SPEC-0006 D124), no port",
		"BackupExportReady.export_id":            "a generated ID of a backup export (SPEC-0006 D124), no port",
		"SharedDirectoryIdentity.device":         "st_dev of a pool directory, compared for equality and never opened (SPEC-0011 D52)",
		// TASK-0512 (v1.13): reports only; the panel shows them and has no
		// message that sends one back.
		"DataDirectory.path":          "a report of a data directory the operator configured on the node (SPEC-0017 D13), never an instruction",
		"DataDirectory.resolved_path": "a report of the directory in use after symlinks (SPEC-0017 D13), never an instruction",
		"NodeDisk.mount_point":        "a report of the mount of a disk the daemon measured (TASK-0512), never a mount to make",
		// TASK-0513 (v1.13, S-15): what the operator of the node allowed with a
		// local flag, as reports; the panel has no message that sets one of
		// them. The network name is the one new value the panel sends: it
		// selects from the daemon's own list and never adds to it.
		"NodeRuntimeReport.host_network_allowed":       "a report of the local flag --allow-host-network (SPEC-0017 D3), never an instruction",
		"NodeRuntimeReport.custom_networks":            "a report of the local flag --custom-network (SPEC-0017 D4), never an instruction",
		"NodeRuntimeReport.data_mount_targets_allowed": "a report of the local flag --allow-data-mount-targets (SPEC-0017 D6), never an instruction",
		// TASK-0677 (v1.13): the report above for a start the node made itself.
		"ServerRuntimeReport.skipped_mounts": "a report of the mounts the daemon refused for the last start (SPEC-0011 D19), never an instruction",
		"ServerNetwork.network_name":         "a name the daemon accepts only from its own --custom-network list, whatever the panel sends (SPEC-0017 D4, T-P04)",
		// TASK-0511 (v1.13): file paths inside the server root.
		"DeleteServerFiles.paths": "1–20 literal paths relative to the server root, opened only through internal/daemon/fs (S-06, S-12)",
	}
	// TASK-0615 (v1.13): what a link token opens. The path stays below the
	// server's root and is opened only through internal/daemon/fs.
	for field, reason := range map[string]string{
		"user_id": "a panel user (usr_…) a link counts as, not an OS user (SPEC-0016 D27)",
		"path":    "a file or directory of the server's own data, opened only through internal/daemon/fs (SPEC-0016 D27, S-06, S-12)",
	} {
		reviewed["GrantLinkToken."+field] = reason
	}
	forbidden := []string{"mount", "volume", "bind", "network", "port", "privileged", "capabilit", "cap_add", "device", "host", "path", "security_opt", "seccomp", "apparmor", "user", "sysctl", "ulimit", "dns"}
	used := map[string]bool{}
	for i := range file.Messages().Len() {
		message := file.Messages().Get(i)
		for _, name := range fieldNames(message) {
			qualified := string(message.Name()) + "." + name
			for _, word := range forbidden {
				if !strings.Contains(name, word) {
					continue
				}
				if _, ok := reviewed[qualified]; ok {
					used[qualified] = true
					continue
				}
				t.Errorf("%s looks like host access (%s)", qualified, word)
			}
		}
	}
	for name := range reviewed {
		if !used[name] {
			t.Errorf("reviewed exception %s no longer exists; remove it", name)
		}
	}
}

func TestGeneratedConsoleRoundTrip(t *testing.T) {
	messages := []struct {
		message ws.ServerMessage
		wire    string
	}{
		{ws.ServerAuthOK{ExpiresAt: "2026-11-23T10:00:00Z"}, `{"type":"auth_ok","expires_at":"2026-11-23T10:00:00Z","perms":[]}`},
		{ws.ServerAuthOK{ExpiresAt: "2026-11-23T10:00:00.123Z", Perms: []ws.ServerAuthOKPermsItem{ws.ServerAuthOKPermsItemConsoleCommand}}, `{"type":"auth_ok","expires_at":"2026-11-23T10:00:00.123Z","perms":["console.command"]}`},
		{ws.ServerStatus{State: ws.ServerStatusStateRunning}, `{"type":"status","state":"running"}`},
		{ws.ServerOutput{Lines: []string{"Halvo test server ready", "", "\x1b[31mred\x1b[0m"}}, `{"type":"output","lines":["Halvo test server ready","","\u001b[31mred\u001b[0m"]}`},
		{ws.ServerNotice{Code: ws.ServerNoticeCodeOutputDropped, Count: 12}, `{"type":"notice","code":"output_dropped","count":12}`},
		{ws.ServerError{Code: ws.ServerErrorCodeTokenExpired, Message: "Token expired"}, `{"type":"error","code":"token_expired","message":"Token expired"}`},
	}
	for _, tt := range messages {
		wire, err := ws.EncodeServerMessage(tt.message)
		if err != nil || string(wire) != tt.wire {
			t.Fatalf("encode %T = %s, %v", tt.message, wire, err)
		}
		decoded, err := ws.DecodeServerMessage(wire)
		if err != nil {
			t.Fatalf("decode %s: %v", wire, err)
		}
		again, _ := ws.EncodeServerMessage(decoded)
		if string(again) != tt.wire {
			t.Fatalf("round trip %s = %s", tt.wire, again)
		}
	}
	for _, tt := range []struct {
		wire string
		want ws.ClientMessage
	}{
		{`{"type":"auth","token":"a.b.c"}`, ws.ClientAuth{Token: "a.b.c"}},
		{` { "line" : "say hello" , "type" : "command" } `, ws.ClientCommand{Line: "say hello"}},
		{`{"type":"command","line":"` + strings.Repeat("é", ws.ClientCommandLineMaxBytes/2) + `"}`, ws.ClientCommand{Line: strings.Repeat("é", ws.ClientCommandLineMaxBytes/2)}},
		{`{"type":"command","line":"tab ok ✓"}`, ws.ClientCommand{Line: "tab ok ✓"}},
	} {
		got, err := ws.DecodeClientMessage([]byte(tt.wire))
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Fatalf("decode %s = %#v, %v", tt.wire, got, err)
		}
	}
	var strict ws.ClientCommand
	if err := json.Unmarshal([]byte(`{"type":"command","line":"x","extra":1}`), &strict); !errors.Is(err, ws.ErrMalformed) {
		t.Fatalf("json.Unmarshal bypassed the strict decoder: %v", err)
	}
	if err := json.Unmarshal([]byte(`{"type":"auth","token":"x"}`), &strict); !errors.Is(err, ws.ErrMalformed) {
		t.Fatalf("json.Unmarshal accepted another type: %v", err)
	}
}

// The generated console decoder (input of the daemon, AC-38 to AC-41)
// separates malformed frames (close 4400) from constraint violations.
// AC: SPEC-0001 AC-38
// AC: SPEC-0001 AC-41
func TestGeneratedConsoleDecodeRejects(t *testing.T) {
	long := strings.Repeat("a", ws.ClientCommandLineMaxBytes+1)
	multibyte := strings.Repeat("é", ws.ClientCommandLineMaxBytes/2) + "a" // 2049 bytes, 1025 code points
	tests := []struct {
		name, wire string
		malformed  bool
		field      string
	}{
		{"not JSON", `type=auth`, true, ""},
		{"array", `[{"type":"auth","token":"x"}]`, true, ""},
		{"unknown type", `{"type":"shell","line":"x"}`, true, ""},
		{"server type from client", `{"type":"status","state":"running"}`, true, ""},
		{"missing type", `{"token":"x"}`, true, ""},
		{"numeric type", `{"type":1,"token":"x"}`, true, ""},
		{"null type", `{"type":null,"token":"x"}`, true, ""},
		{"unknown field", `{"type":"auth","token":"x","scope":"console"}`, true, ""},
		{"missing field", `{"type":"command"}`, true, ""},
		{"duplicate field", `{"type":"command","line":"ls","line":"rm"}`, true, ""},
		{"duplicate type", `{"type":"command","type":"auth","line":"x"}`, true, ""},
		{"escaped duplicate type", `{"type":"command","type":"auth","line":"x"}`, true, ""},
		{"null field", `{"type":"auth","token":null}`, true, ""},
		{"numeric field", `{"type":"auth","token":42}`, true, ""},
		{"object field", `{"type":"auth","token":{"a":1}}`, true, ""},
		{"trailing data", `{"type":"auth","token":"x"}{}`, true, ""},
		{"trailing garbage", `{"type":"auth","token":"x"} x`, true, ""},
		{"invalid UTF-8", "{\"type\":\"command\",\"line\":\"\xff\"}", true, ""},
		{"truncated", `{"type":"auth","token":"x"`, true, ""},
		{"empty", ``, true, ""},
		{"empty token", `{"type":"auth","token":""}`, false, "token"},
		{"token over 4 KiB", `{"type":"auth","token":"` + strings.Repeat("a", 4097) + `"}`, false, "token"},
		{"empty line", `{"type":"command","line":""}`, false, "line"},
		{"line over 2048 bytes", `{"type":"command","line":"` + long + `"}`, false, "line"},
		{"line over 2048 bytes in code points", `{"type":"command","line":"` + multibyte + `"}`, false, "line"},
		{"newline", `{"type":"command","line":"a\nb"}`, false, "line"},
		{"NUL", `{"type":"command","line":"a\u0000b"}`, false, "line"},
		{"escape", `{"type":"command","line":"\u001b[2J"}`, false, "line"},
		{"unit separator", `{"type":"command","line":"a\u001fb"}`, false, "line"},
		{"DEL", `{"type":"command","line":"a\u007fb"}`, false, "line"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			message, err := ws.DecodeClientMessage([]byte(tt.wire))
			if message != nil || err == nil {
				t.Fatalf("decoded %#v, %v", message, err)
			}
			var validation *ws.ValidationError
			switch {
			case tt.malformed && !errors.Is(err, ws.ErrMalformed):
				t.Fatalf("error = %v, want ErrMalformed", err)
			case !tt.malformed && (!errors.As(err, &validation) || validation.Field != tt.field || errors.Is(err, ws.ErrMalformed)):
				t.Fatalf("error = %v, want a validation error on %s", err, tt.field)
			}
		})
	}
}

func TestGeneratedConsoleEncodeValidates(t *testing.T) {
	tooMany := make([]string, ws.ServerOutputLinesMaxItems+1)
	tests := []ws.ServerMessage{
		nil,
		ws.ServerOutput{},
		ws.ServerOutput{Lines: tooMany},
		ws.ServerOutput{Lines: []string{strings.Repeat("a", ws.ServerOutputLinesMaxBytes+1)}},
		ws.ServerOutput{Lines: []string{"\xff"}},
		ws.ServerStatus{State: "crashed"},
		ws.ServerStatus{},
		ws.ServerAuthOK{ExpiresAt: "tomorrow"},
		ws.ServerAuthOK{ExpiresAt: "2026-11-23T10:00:00Z", Perms: []ws.ServerAuthOKPermsItem{"console.read"}},
		ws.ServerAuthOK{ExpiresAt: "2026-11-23T10:00:00Z", Perms: []ws.ServerAuthOKPermsItem{"console.command", "console.command"}},
		ws.ServerNotice{Code: ws.ServerNoticeCodeOutputThrottled},
		ws.ServerNotice{Code: "output_lost", Count: 1},
		ws.ServerError{Code: "invalid_credentials", Message: "x"},
		ws.ServerError{Code: ws.ServerErrorCodeInternal},
	}
	for i, message := range tests {
		if wire, err := ws.EncodeServerMessage(message); err == nil {
			t.Errorf("message %d encoded: %s", i, wire)
		}
	}
	if _, err := ws.EncodeClientMessage(ws.ClientCommand{Line: "ok"}); err != nil {
		t.Fatal(err)
	}
}

// Every catalog code the console error carries exists in the error catalog.
func TestGeneratedConsoleErrorCodesInCatalog(t *testing.T) {
	codes := []ws.ServerErrorCode{
		ws.ServerErrorCodeBadRequest, ws.ServerErrorCodeForbidden, ws.ServerErrorCodeInternal, ws.ServerErrorCodeMessageTooLarge,
		ws.ServerErrorCodeNotFound, ws.ServerErrorCodeRateLimited, ws.ServerErrorCodeServerNotRunning, ws.ServerErrorCodeTokenExpired,
		ws.ServerErrorCodeTokenInvalid, ws.ServerErrorCodeValidationFailed,
	}
	for _, code := range codes {
		if _, ok := catalogerrors.Describe(catalogerrors.Code(code)); !ok || !code.Valid() {
			t.Errorf("console error code %s is not a catalog code", code)
		}
	}
}

// Generated TS files carry the generated header and no control or bidi
// characters.
func TestGeneratedTSFiles(t *testing.T) {
	for _, name := range []string{"web/ws-types/src/index.ts", "web/permissions/src/index.ts", "web/api-client/src/errors.ts"} {
		text := contractText(t, name)
		if !strings.HasPrefix(text, "// Code generated by go run ./tools/gen from ") || !strings.Contains(strings.SplitN(text, "\n", 2)[0], "DO NOT EDIT.") {
			t.Errorf("%s has no generated header", name)
		}
		for _, r := range text {
			if (unicode.IsControl(r) && r != '\n') || unicode.Is(unicode.Cf, r) {
				t.Errorf("%s contains %U", name, r)
			}
		}
	}
	permissionsTS := contractText(t, "web/permissions/src/index.ts")
	for _, key := range permissions.All() {
		if !strings.Contains(permissionsTS, `"`+string(key)+`": {`) {
			t.Errorf("TS permissions lack %s", key)
		}
	}
	errorsTS := contractText(t, "web/api-client/src/errors.ts")
	for _, code := range catalogerrors.All() {
		if !strings.Contains(errorsTS, `"`+string(code)+`": { type: "urn:halvo:problem:`+string(code)+`"`) {
			t.Errorf("TS problems lack %s", code)
		}
	}
	if !strings.Contains(contractText(t, "web/ws-types/src/index.ts"), "export type ClientMessage = ClientAuth | ClientCommand;") {
		t.Error("TS console types lack the client union")
	}
}

// The session cookie is not a generated header (S-13): the panel implements
// the generated response interface itself and sets the cookie there.
type loginWithCookie struct {
	result panel.LoginResult
	cookie func() string // stands in for secret.Secret.Reveal
}

func (r loginWithCookie) VisitLoginResponse(w http.ResponseWriter) error {
	http.SetCookie(w, &http.Cookie{Name: "__Host-halvo_session", Value: r.cookie(), Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	return panel.Login200JSONResponse(r.result).VisitLoginResponse(w)
}

func TestLoginCookieFromOwnResponseType(t *testing.T) {
	var response panel.LoginResponseObject = loginWithCookie{result: panel.LoginResult{State: panel.Authenticated}, cookie: func() string { return "opaque" }}
	recorder := httptest.NewRecorder()
	if err := response.VisitLoginResponse(recorder); err != nil {
		t.Fatal(err)
	}
	cookie := recorder.Header().Get("Set-Cookie")
	if recorder.Code != http.StatusOK || !strings.HasPrefix(cookie, "__Host-halvo_session=opaque; Path=/; HttpOnly; Secure; SameSite=Lax") || strings.Contains(cookie, "Domain") {
		t.Fatalf("status %d, cookie %q", recorder.Code, cookie)
	}
	if strings.TrimSpace(recorder.Body.String()) != `{"state":"authenticated"}` {
		t.Fatalf("body = %s", recorder.Body.String())
	}
}
