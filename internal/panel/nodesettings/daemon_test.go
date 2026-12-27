package nodesettings_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/infra"
	infrahttp "github.com/halvo/halvo/internal/panel/infra/http"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
	"github.com/halvo/halvo/internal/shared/daemonsettings/daemonsettingstest"
)

const (
	statusApplied    = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED
	statusRejected   = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_REJECTED
	statusRolledBack = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_ROLLED_BACK

	hostKey = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

// negotiateV113 negotiates v1.13, which no release does yet.
func negotiateV113(t *testing.T) {
	t.Helper()
	node, link := infra.SupportedContractVersions, nodelink.SupportedContractVersions
	infra.SupportedContractVersions = append([]string{infra.DaemonSettingsContractVersion}, node...)
	nodelink.SupportedContractVersions = infra.SupportedContractVersions
	t.Cleanup(func() { infra.SupportedContractVersions, nodelink.SupportedContractVersions = node, link })
}

// daemonNode is a connected v1.13 node with the public URL
// https://node.example.test:8443, the data path on 8443 and SFTP on 2022.
type daemonNode struct {
	t           *testing.T
	p           *paneltest.Panel
	d           *paneltest.Daemon
	conn        *nodelink.Conn
	admin, sudo string
}

func newDaemonNode(t *testing.T) *daemonNode {
	t.Helper()
	negotiateV113(t)
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("daemon-settings-admin", true)
	n := &daemonNode{t: t, p: p, admin: p.Login(root), sudo: p.SudoLogin(root)}
	n.enroll("daemon-settings")
	return n
}

// enroll adds another node and makes it the one of n.
func (n *daemonNode) enroll(name string) {
	n.t.Helper()
	n.d = n.p.EnrollNode(name)
	n.d.Contract = infra.DaemonSettingsContractVersion
	if _, err := n.p.Pool.Exec(n.t.Context(), `UPDATE infra.nodes SET public_url = 'https://node.example.test:8443' WHERE id = $1`, n.d.NodeID); err != nil {
		n.t.Fatal(err)
	}
	n.hello(8443, 2022)
	n.attach()
}

func (n *daemonNode) attach() {
	n.t.Helper()
	registry, ok := n.p.App.Registry.(*nodelink.MemRegistry)
	if !ok {
		n.t.Fatal("unexpected registry")
	}
	n.conn = registry.Attach(n.d.NodeID, int64(n.d.Epoch)) //nolint:gosec // a test epoch
	n.t.Cleanup(func() { registry.Detach(n.conn) })
}

func (n *daemonNode) hello(api, sftp uint32) *daemonv1.HelloResponse {
	n.t.Helper()
	n.d.SystemInfo = paneltest.System()
	n.d.SystemInfo.ApiPort = api
	var info *daemonv1.SftpInfo
	if sftp != 0 {
		info = &daemonv1.SftpInfo{Port: sftp, HostKeyFingerprint: hostKey}
	}
	res, err := n.d.HelloWith(info, 0)
	if err != nil {
		n.t.Fatal(err)
	}
	return res
}

func (n *daemonNode) path() string {
	return "/api/application/nodes/" + n.d.NodeID + "/daemon-settings"
}

func (n *daemonNode) patch(cookie string, body any) paneltest.Response {
	n.t.Helper()
	return n.p.Do(paneltest.Request{Method: http.MethodPatch, Path: n.path(), Cookie: cookie, Body: body})
}

func (n *daemonNode) view(res paneltest.Response) openapi.NodeDaemonSettings {
	n.t.Helper()
	if res.Status != http.StatusOK {
		n.t.Fatalf("daemon settings: %d %s\n%s", res.Status, res.Body, n.p.Logs.String())
	}
	var v openapi.NodeDaemonSettings
	res.JSON(n.t, &v)
	return v
}

func (n *daemonNode) get() openapi.NodeDaemonSettings {
	n.t.Helper()
	return n.view(n.p.Do(paneltest.Request{Method: http.MethodGet, Path: n.path(), Cookie: n.admin}))
}

// set changes settings and returns the command that reached the node.
func (n *daemonNode) set(body map[string]any) *daemonv1.Command {
	n.t.Helper()
	if v := n.view(n.patch(n.sudo, body)); v.Status != openapi.NodeDaemonSettingsPending {
		n.t.Fatalf("status %s before the answer of the node", v.Status)
	}
	return n.command()
}

func (n *daemonNode) command() *daemonv1.Command {
	n.t.Helper()
	select {
	case cmd := <-n.conn.Out():
		if cmd.GetApplyNodeSettings() == nil {
			n.t.Fatalf("unexpected command %v", cmd)
		}
		return cmd
	default:
		n.t.Fatal("no ApplyNodeSettings push")
		return nil
	}
}

func outcome(revision uint64, status daemonv1.NodeSettingsStatus, rejected ...string) *daemonv1.NodeSettingsOutcome {
	o := &daemonv1.NodeSettingsOutcome{SettingsRevision: revision, Status: status}
	for _, r := range rejected {
		field, code, _ := strings.Cut(r, "=")
		o.RejectedFields = append(o.RejectedFields, &daemonv1.RejectedNodeSetting{Field: field, Code: code})
	}
	return o
}

func (n *daemonNode) process(m *daemonv1.ConnectRequest) error {
	_, err := n.p.App.NodeLink.Process(n.t.Context(), n.d.NodeID, int64(n.d.Epoch), m) //nolint:gosec // a test epoch
	return err
}

// answer sends the result of cmd.
func (n *daemonNode) answer(cmd *daemonv1.Command, status daemonv1.NodeSettingsStatus, rejected ...string) {
	n.t.Helper()
	result := paneltest.ResultMsg(cmd.GetCommandId(), "")
	result.NodeSettings = outcome(cmd.GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision(), status, rejected...)
	if err := n.process(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}); err != nil {
		n.t.Fatal(err)
	}
}

// report sends a runtime report.
func (n *daemonNode) report(r *daemonv1.NodeRuntimeReport) {
	n.t.Helper()
	if err := n.process(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: r}}); err != nil {
		n.t.Fatal(err)
	}
}

func (n *daemonNode) wantStatus(when string, status openapi.NodeDaemonSettingsStatus, rejected ...string) openapi.NodeDaemonSettings {
	n.t.Helper()
	v := n.get()
	var got []string
	for _, f := range v.RejectedFields {
		got = append(got, f.Field+"="+string(f.Code))
	}
	if v.Status != status || !slices.Equal(got, rejected) {
		n.t.Fatalf("%s: status %s, rejected %v; want %s, %v", when, v.Status, got, status, rejected)
	}
	return v
}

// wantAddress checks "public URL|data port|SFTP port".
func (n *daemonNode) wantAddress(when, want string) {
	n.t.Helper()
	var got string
	if err := n.p.Pool.QueryRow(n.t.Context(), `SELECT public_url || '|' || coalesce(api_port, 0) || '|' || coalesce(sftp_port, 0) FROM infra.nodes WHERE id = $1`,
		n.d.NodeID).Scan(&got); err != nil {
		n.t.Fatal(err)
	}
	if want = "https://node.example.test" + want; got != want {
		n.t.Fatalf("%s: address %s, want %s", when, got, want)
	}
}

func openListeners(v openapi.NodeDaemonSettings) []string {
	var out []string
	for _, l := range v.OpenListeners {
		out = append(out, string(l.Field)+"="+l.Address)
	}
	return out
}

// wantProblem checks a refusal and its errors[], "" for none.
func wantProblem(t *testing.T, when string, res paneltest.Response, status int, code apierrors.Code, fields ...string) {
	t.Helper()
	var body struct {
		Errors []problem.FieldError `json:"errors"`
	}
	res.JSON(t, &body)
	var got, want []string
	for _, e := range body.Errors {
		got = append(got, e.Pointer+"="+string(e.Code))
	}
	for _, f := range fields {
		want = append(want, "/"+f+"="+string(code))
	}
	slices.Sort(got)
	slices.Sort(want)
	if res.Status != status || res.Code() != string(code) || !slices.Equal(got, want) {
		t.Errorf("%s: %d %s, want %d %s for %v", when, res.Status, res.Body, status, code, fields)
	}
}

func everySetting() map[string]any {
	return map[string]any{
		"listen": ":9443", "sftp_listen": "203.0.113.5:2222", "log_level": "debug", "log_max_size_mib": 20, "log_max_file": 4,
		"installer_memory_mib": 2048, "timezone": "Europe/Berlin", "cpu_burst": false, "disk_check_interval_seconds": 120,
		"search_skip": []string{}, "pull_timeout_seconds": 600, "pull_max_bytes": 1 << 30,
		"trusted_proxies": []string{"192.0.2.0/24"}, "edge": "cloudflare", "extra_origins": []string{"https://games.example.com"},
	}
}

func everySettingOnTheWire() *daemonv1.DaemonSettings {
	return &daemonv1.DaemonSettings{
		Listen: new(":9443"), SftpListen: new("203.0.113.5:2222"), LogLevel: daemonv1.DaemonLogLevel_DAEMON_LOG_LEVEL_DEBUG,
		LogMaxSizeMib: new(uint32(20)), LogMaxFile: new(uint32(4)), InstallerMemoryMib: new(uint32(2048)), Timezone: new("Europe/Berlin"),
		CpuBurst: new(false), DiskCheckIntervalSeconds: new(uint32(120)), SearchSkip: &daemonv1.DaemonSearchSkip{},
		PullTimeoutSeconds: new(uint32(600)), PullMaxBytes: new(uint64(1 << 30)), TrustedProxies: []string{"192.0.2.0/24"},
		Edge: daemonv1.DaemonEdge_DAEMON_EDGE_CLOUDFLARE, ExtraOrigins: []string{"https://games.example.com"},
	}
}

// Every daemon setting is stored, versioned and delivered in each snapshot, and
// the answer of the node is stored with it. The activity log has the names of
// the changed fields only.
//
// Task: TASK-0539 AC-01
func TestDaemonSettingsAreDeliveredAndAnswered(t *testing.T) {
	n := newDaemonNode(t)
	v := n.wantStatus("before any change", openapi.NodeDaemonSettingsApplied)
	if v.Configured != (openapi.NodeDaemonSettingsValues{}) || v.Effective != nil || len(v.OpenListeners) != 0 {
		t.Fatalf("before any change: %+v", v)
	}
	serverID, _ := n.p.CreateServer(n.admin, n.d.NodeID, "")
	before := revision(t, n.p, n.d.NodeID)
	cmd := n.set(everySetting())
	rev := revision(t, n.p, n.d.NodeID)
	if rev <= before {
		t.Fatalf("settings revision %d → %d", before, rev)
	}
	checkWire := func(where string, s *daemonv1.NodeSettings) {
		t.Helper()
		if s.GetSettingsRevision() != uint64(rev) || !proto.Equal(s.GetDaemon(), everySettingOnTheWire()) { //nolint:gosec // a test revision
			t.Fatalf("%s: revision %d, %v", where, s.GetSettingsRevision(), s.GetDaemon())
		}
	}
	checkWire("command", cmd.GetApplyNodeSettings().GetNodeSettings())
	server, err := n.d.Client().GetServer(t.Context(), &daemonv1.GetServerRequest{ServerId: serverID})
	if err != nil {
		t.Fatal(err)
	}
	checkWire("GetServer", server.GetNodeSettings())

	event := activitytest.AssertOne(t, n.p.Pool, genactivity.AdminNodeDaemonSettingsUpdate, activitytest.Prop("changed", daemonsettings.Fields()))
	if strings.Contains(event.Raw, "9443") || strings.Contains(event.Raw, "Berlin") {
		t.Errorf("the activity log has a value: %s", event.Raw)
	}

	var configured map[string]any
	raw, err := json.Marshal(n.get().Configured)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &configured); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(everySetting())
	if err != nil {
		t.Fatal(err)
	}
	var wanted map[string]any
	if err := json.Unmarshal(want, &wanted); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(configured, wanted) {
		t.Errorf("configured %v, want %v", configured, wanted)
	}

	if acknowledged(t, n.p, n.d.NodeID) {
		t.Fatal("acknowledged before the answer")
	}
	n.answer(cmd, statusApplied)
	n.wantStatus("after the answer", openapi.NodeDaemonSettingsApplied)
	if !acknowledged(t, n.p, n.d.NodeID) {
		t.Fatal("the answer did not acknowledge the revision")
	}
	checkWire("Hello", n.hello(9443, 2222).GetNodeSettings())

	// An unchanged value costs no revision, no command and no event.
	n.view(n.patch(n.sudo, everySetting()))
	if got := revision(t, n.p, n.d.NodeID); got != rev {
		t.Errorf("unchanged values changed the revision to %d", got)
	}
	n.wantStatus("after an unchanged update", openapi.NodeDaemonSettingsApplied)
	activitytest.AssertOne(t, n.p.Pool, genactivity.AdminNodeDaemonSettingsUpdate)

	// Null goes back to the node's own value; the other fields stay.
	block := n.set(map[string]any{"timezone": nil, "trusted_proxies": nil}).GetApplyNodeSettings().GetNodeSettings().GetDaemon()
	wire := everySettingOnTheWire()
	wire.Timezone, wire.TrustedProxies = nil, nil
	if !proto.Equal(block, wire) {
		t.Errorf("after null: %v", block)
	}
	if v := n.get(); v.Configured.Timezone != nil || v.Configured.TrustedProxies != nil || v.Configured.Listen == nil {
		t.Errorf("after null: %+v", v.Configured)
	}
}

// A delivery or a Hello waits for the node while a change is being saved. It
// then carries the values of that change, not those of before under the new
// revision: the node would answer them, and nothing would be sent again.
//
// Task: TASK-0539 AC-01
func TestSettingsReadDuringAChangeAreTheNewOnes(t *testing.T) {
	const listen = ":9444"
	for name, read := range map[string]func(*daemonNode) error{
		"delivery": func(n *daemonNode) error { return n.p.App.NodeSettings.Deliver(context.Background(), n.d.NodeID) },
		"snapshot": func(n *daemonNode) error {
			s, err := n.p.App.NodeSettings.WireSnapshot(context.Background(), n.d.NodeID)
			if got := s.GetDaemon().GetListen(); err == nil && got != listen {
				err = fmt.Errorf("listen %q in revision %d", got, s.GetSettingsRevision())
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			n := newDaemonNode(t)
			n.answer(n.set(map[string]any{"listen": ":9443"}), statusApplied)
			tx, err := n.p.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if err := n.p.App.Infra.LockNode(t.Context(), tx, n.d.NodeID); err != nil {
				t.Fatal(err)
			}
			value := listen
			if _, _, err := nodesettings.SetDaemonTx(t.Context(), tx, n.d.NodeID,
				nodesettings.DaemonUpdate{Values: daemonsettings.Settings{Listen: &value}, Fields: []string{daemonsettings.Listen}},
				nodesettings.DaemonNode{Supported: true}, n.p.Clock.Now()); err != nil {
				t.Fatal(err)
			}
			result, done := make(chan error, 1), make(chan struct{})
			go func() { result <- read(n); close(done) }()
			n.p.WaitReadyOrBlocked(t, done)
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := paneltest.Outcome(t, result); err != nil {
				t.Fatal(err)
			}
			// The push that follows the change.
			if err := n.p.App.NodeSettings.Deliver(t.Context(), n.d.NodeID); err != nil {
				t.Fatal(err)
			}
			cmd := n.command()
			if got := cmd.GetApplyNodeSettings().GetNodeSettings(); got.GetDaemon().GetListen() != listen || got.GetSettingsRevision() != uint64(revision(t, n.p, n.d.NodeID)) { //nolint:gosec // a test revision
				t.Errorf("sent listen %q in revision %d", got.GetDaemon().GetListen(), got.GetSettingsRevision())
			}
			n.answer(cmd, statusApplied)
			n.wantAddress("the answer", ":9444|9444|2022")
		})
	}
}

// The bounds of the panel are those of the shared vectors, which the daemon
// runs too.
//
// Task: TASK-0539 AC-01
func TestDaemonSettingsVectors(t *testing.T) {
	for _, v := range daemonsettingstest.Vectors(t) {
		obj, err := jsonbody.Parse(v.Settings)
		if err != nil {
			t.Fatalf("%s: %v", v.Name, err)
		}
		update, err := infrahttp.ParseDaemonSettings(obj)
		var got, want []string
		if len(obj) == 0 {
			want = append(want, "") // an update without a field
		}
		for _, name := range v.Invalid {
			want = append(want, "/"+name)
		}
		if p, ok := err.(*problem.Error); ok && p.Code == apierrors.ValidationFailed { //nolint:errorlint // returned as it is
			for _, f := range p.Fields {
				got = append(got, f.Pointer)
			}
		} else if err != nil {
			t.Fatalf("%s: %v", v.Name, err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: refused %v, want %v", v.Name, got, want)
		}
		var direct daemonsettings.Settings
		if err := json.Unmarshal(v.Settings, &direct); err != nil {
			t.Fatalf("%s: %v", v.Name, err)
		}
		if changed := update.Values.Changed(direct); len(changed) != 0 || len(update.Fields) != len(obj) {
			t.Errorf("%s: read %v differently, fields %v", v.Name, changed, update.Fields)
		}
	}
}

// A value of a wrong type, an empty update and a value outside its bounds are
// refused with the field, and nothing of the update is stored.
//
// Task: TASK-0539 AC-01
func TestDaemonSettingsRefuseInvalidValues(t *testing.T) {
	n := newDaemonNode(t)
	before := revision(t, n.p, n.d.NodeID)
	for name, bad := range map[string][]any{
		"listen": {8443, "0.0.0.0:8443", ""}, "sftp_listen": {false, "2022"}, "log_level": {"trace", 1}, "log_max_size_mib": {"10", 10.5, 101},
		"log_max_file": {0}, "installer_memory_mib": {255}, "timezone": {"../etc/passwd", true}, "cpu_burst": {"true", 1},
		"disk_check_interval_seconds": {9}, "search_skip": {"cache", []any{1}, []any{nil}, []string{"a/b"}}, "pull_timeout_seconds": {59}, "pull_max_bytes": {1 << 10},
		"trusted_proxies": {"10.0.0.0/8", []string{"0.0.0.0/0"}}, "edge": {"nginx"}, "extra_origins": {[]string{"http://games.example.com"}, []string{"*"}},
	} {
		for _, value := range bad {
			wantProblem(t, fmt.Sprintf("%s = %v", name, value), n.patch(n.sudo, map[string]any{name: value, "log_max_file": map[bool]any{true: value, false: 5}[name == "log_max_file"]}),
				http.StatusUnprocessableEntity, apierrors.ValidationFailed, name)
		}
	}
	if res := n.patch(n.sudo, map[string]any{}); res.Status != http.StatusUnprocessableEntity {
		t.Errorf("empty update: %d %s", res.Status, res.Body)
	}
	// The node has 256 GiB, which is more than the largest value; a small one
	// refuses an installer that never fits.
	if _, err := n.p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET memory_bytes = 4294967296 WHERE id = $1`, n.d.NodeID); err != nil {
		t.Fatal(err)
	}
	wantProblem(t, "more than the node's RAM", n.patch(n.admin, map[string]any{"installer_memory_mib": 4097}), http.StatusUnprocessableEntity, apierrors.ValidationFailed, "installer_memory_mib")
	if got := revision(t, n.p, n.d.NodeID); got != before {
		t.Errorf("refused updates changed the revision %d → %d", before, got)
	}
	if v := n.get(); v.Configured != (openapi.NodeDaemonSettingsValues{}) {
		t.Errorf("a refused update stored %+v", v.Configured)
	}
	n.set(map[string]any{"installer_memory_mib": 4096})
}

// localOnly are the settings SPEC-0017 leaves to the operator on the node, and
// the parts of NodeSettings that are no daemon setting.
var localOnly = []string{
	"env_file", "dev", "state_dir", "servers_dir", "backups_dir", "volume_dir", "install_log_dir", "update_dir", "mount_staging_dir", "log_file",
	"tls_cert", "tls_key", "tls_acme_domain", "tls_acme_challenge", "tls_acme_http_listen", "container_uid", "container_gid", "userns_remap_user",
	"allowed_image", "allowed_image_prefix", "image_max_compressed", "registry_auth_file", "restic_path", "release_url", "self_update",
	"project_id_range", "repair_max_entries", "repair_max_duration", "disk_reserve", "bridge_ipv4_subnet", "bridge_ipv6_subnet",
	"macvlan_parent", "allow_host_network", "custom_network", "allow_data_mount_targets", "mount_root", "mount_owner_uid",
	"docker_host", "docker_mode", "no_remote_settings", "no_remote_download", "docker_root_dir", "panel", "token", "token_file", "fingerprint", "force",
	"daemon", "settings_revision", "container_access", "protected_tuples",
}

// No local-only setting can be set in the panel, neither alone nor next to a
// valid one.
//
// Task: TASK-0539 AC-01
func TestLocalOnlySettingsAreRefused(t *testing.T) {
	n := newDaemonNode(t)
	before := revision(t, n.p, n.d.NodeID)
	for _, name := range localOnly {
		for _, value := range []any{nil, "/var/lib/other", true} {
			wantProblem(t, fmt.Sprintf("%s = %v", name, value), n.patch(n.sudo, map[string]any{name: value, "log_max_file": 5}),
				http.StatusUnprocessableEntity, apierrors.ValidationFailed, name)
		}
	}
	if got := revision(t, n.p, n.d.NodeID); got != before {
		t.Errorf("a local-only setting changed the revision %d → %d", before, got)
	}
}

// trusted_proxies, edge and extra_origins need a root admin's session in sudo
// mode, also to clear them; an application key changes the other fields only.
//
// Task: TASK-0539 AC-01
func TestRootOnlyDaemonSettings(t *testing.T) {
	n := newDaemonNode(t)
	res := n.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: n.sudo,
		Body: map[string]any{"description": "automation", "scopes": []string{"admin.nodes.manage", "admin.nodes.read"}}})
	var created struct {
		Key string `json:"key"`
	}
	if res.JSON(t, &created); res.Status != http.StatusCreated {
		t.Fatalf("application key: %d %s", res.Status, res.Body)
	}
	withKey := func(body map[string]any) paneltest.Response {
		return n.p.Do(paneltest.Request{Method: http.MethodPatch, Path: n.path(), Headers: map[string]string{"Authorization": "Bearer " + created.Key}, Body: body})
	}
	before := revision(t, n.p, n.d.NodeID)
	for name, value := range map[string]any{"trusted_proxies": []string{"192.0.2.0/24"}, "edge": "cloudflare", "extra_origins": []string{"https://games.example.com"}} {
		for _, v := range []any{value, nil, 7} {
			body := map[string]any{name: v, "log_max_file": 5}
			wantProblem(t, fmt.Sprintf("%s = %v without sudo", name, v), n.patch(n.admin, body), http.StatusForbidden, apierrors.SudoRequired)
			wantProblem(t, fmt.Sprintf("%s = %v with a key", name, v), withKey(body), http.StatusForbidden, apierrors.RootSessionRequired)
		}
	}
	if got := revision(t, n.p, n.d.NodeID); got != before {
		t.Errorf("a refused root-only change raised the revision %d → %d", before, got)
	}
	if v := n.view(withKey(map[string]any{"log_max_file": 5})); v.Configured.LogMaxFile == nil || *v.Configured.LogMaxFile != 5 {
		t.Errorf("another field with a key: %+v", v.Configured)
	}
	if v := n.view(n.patch(n.admin, map[string]any{"log_max_file": 6})); v.Configured.LogMaxFile == nil || *v.Configured.LogMaxFile != 6 {
		t.Errorf("another field without sudo: %+v", v.Configured)
	}
}

// A refused block shows its reason, and the node keeps the address of the
// listener that is still in force.
//
// Task: TASK-0539 AC-02
func TestRejectedDaemonSettingsKeepThePreviousAddress(t *testing.T) {
	n := newDaemonNode(t)
	cmd := n.set(map[string]any{"listen": "203.0.113.5:9443", "sftp_listen": "", "timezone": "Mars/Base"})
	n.wantAddress("after the change", ":9443|9443|2022")
	n.answer(cmd, statusRejected, "listen=daemon_address_unavailable", "timezone=daemon_timezone_unknown", "sftp_listen=rm -rf /", "nonsense=internal", "listen=internal")
	v := n.wantStatus("after the refusal", openapi.NodeDaemonSettingsRejected, "listen=daemon_address_unavailable", "timezone=daemon_timezone_unknown", "sftp_listen=internal")
	n.wantAddress("after the refusal", ":8443|8443|2022")
	if len(v.OpenListeners) != 0 || v.Configured.Listen == nil || *v.Configured.Listen != "203.0.113.5:9443" {
		t.Errorf("after the refusal: %+v", v)
	}
	if !acknowledged(t, n.p, n.d.NodeID) {
		// The restored address is a new revision, which the node answers alike.
		if err := n.p.App.NodeSettings.Deliver(t.Context(), n.d.NodeID); err != nil {
			t.Fatal(err)
		}
		n.answer(n.command(), statusRejected, "listen=daemon_address_unavailable")
	}
	n.wantStatus("after the second refusal", openapi.NodeDaemonSettingsRejected, "listen=daemon_address_unavailable")
	n.wantAddress("after the second refusal", ":8443|8443|2022")

	// The next change starts from the address in force.
	cmd = n.set(map[string]any{"listen": ":9444", "timezone": nil, "sftp_listen": nil})
	rev := revision(t, n.p, n.d.NodeID)
	n.answer(cmd, statusApplied)
	v = n.wantStatus("after a good change", openapi.NodeDaemonSettingsApplied)
	n.wantAddress("after a good change", ":9444|9444|2022")
	if got := openListeners(v); !slices.Equal(got, []string{"listen=:8443"}) {
		t.Errorf("open listeners %v", got)
	}
	if got := revision(t, n.p, n.d.NodeID); got != rev || !acknowledged(t, n.p, n.d.NodeID) {
		t.Errorf("an applied change is sent again: revision %d → %d", rev, got)
	}
}

// A refused setting outside the block never holds back the block.
//
// Task: TASK-0539 AC-02
func TestRejectedNodeSettingLeavesTheDaemonSettingsApplied(t *testing.T) {
	n := newDaemonNode(t)
	n.answer(n.set(map[string]any{"listen": ":9443"}), statusRejected, "dns_servers=daemon_setting_out_of_range")
	n.wantStatus("after the answer", openapi.NodeDaemonSettingsApplied, "dns_servers=daemon_setting_out_of_range")
	n.wantAddress("after the answer", ":9443|9443|2022")
}

// A node that went back to its previous settings gets its previous address
// back, once: a repeated report changes nothing, and neither does an older
// answer from its journal.
//
// Task: TASK-0539 AC-02
func TestRolledBackDaemonSettingsRestoreTheAddress(t *testing.T) {
	n := newDaemonNode(t)
	cmd := n.set(map[string]any{"listen": ":9443", "sftp_listen": ":2222"})
	rev := cmd.GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision()
	n.answer(cmd, statusApplied)
	v := n.wantStatus("applied", openapi.NodeDaemonSettingsApplied)
	n.wantAddress("applied", ":9443|9443|2222")
	if got := openListeners(v); !slices.Equal(got, []string{"listen=:8443", "sftp_listen=:2022"}) {
		t.Errorf("open listeners %v", got)
	}
	if at := v.OpenListeners[0].ClosesAt; !at.Equal(n.p.Clock.Now().Add(10*time.Minute).UTC().Truncate(time.Microsecond)) && at.Sub(n.p.Clock.Now()) != 10*time.Minute {
		t.Errorf("closes at %s", at)
	}
	rolledBack := &daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(rev, statusRolledBack)}
	n.report(rolledBack)
	v = n.wantStatus("rolled back", openapi.NodeDaemonSettingsRolledBack)
	n.wantAddress("rolled back", ":8443|8443|2022")
	if got := openListeners(v); len(got) != 0 {
		t.Errorf("open listeners after the rollback %v", got)
	}

	after := revision(t, n.p, n.d.NodeID)
	n.report(rolledBack)
	n.answer(cmd, statusApplied)
	n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(rev, statusApplied)})
	n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(rev-1, statusApplied)})
	n.wantStatus("repeated", openapi.NodeDaemonSettingsRolledBack)
	n.wantAddress("repeated", ":8443|8443|2022")
	if got := revision(t, n.p, n.d.NodeID); got != after {
		t.Errorf("repeated answers changed the revision %d → %d", after, got)
	}

	// The restored address is a new revision with the same values; the node
	// does not try them again.
	n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(uint64(after), statusRolledBack)}) //nolint:gosec // a test revision
	n.wantStatus("the same values again", openapi.NodeDaemonSettingsRolledBack)
	n.wantAddress("the same values again", ":8443|8443|2022")

	// A changed set counts from the values in force.
	n.answer(n.set(map[string]any{"sftp_listen": nil}), statusApplied)
	n.wantStatus("changed set", openapi.NodeDaemonSettingsApplied)
	n.wantAddress("changed set", ":9443|9443|2022")
}

// The node may refuse the newest of several changes: it stays with the one it
// applied last.
//
// Task: TASK-0539 AC-02
func TestSeveralPendingDaemonSettings(t *testing.T) {
	for name, c := range map[string]struct {
		first   daemonv1.NodeSettingsStatus
		address string
	}{
		"both refused":     {statusRejected, ":8443|8443|2022"},
		"the first in use": {statusApplied, ":9443|9443|2022"},
	} {
		t.Run(name, func(t *testing.T) {
			n := newDaemonNode(t)
			first := n.set(map[string]any{"listen": ":9443"}).GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision()
			second := n.set(map[string]any{"listen": ":9444"})
			n.wantAddress("two changes on their way", ":9444|9444|2022")
			rejected := []string{"listen=daemon_port_in_use"}
			if c.first == statusApplied {
				rejected = nil
			}
			n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(first, c.first, rejected...)})
			n.wantStatus("first answer", openapi.NodeDaemonSettingsPending)
			n.wantAddress("first answer", ":9444|9444|2022")
			n.answer(second, statusRejected, "listen=daemon_port_in_use")
			n.wantStatus("second answer", openapi.NodeDaemonSettingsRejected, "listen=daemon_port_in_use")
			n.wantAddress("second answer", c.address)
		})
	}
}

// An answer without a status says that the node did not process the block.
//
// Task: TASK-0539 AC-02
func TestAnOutcomeWithoutAStatusStaysPending(t *testing.T) {
	n := newDaemonNode(t)
	n.answer(n.set(map[string]any{"listen": ":9443"}), daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_UNSPECIFIED)
	n.wantStatus("no status", openapi.NodeDaemonSettingsPending)
	n.wantAddress("no status", ":9443|9443|2022")
}

// The port of SFTP that goes off or on follows the Hello, which has the
// fingerprint of the host key; no allocation takes it before.
//
// Task: TASK-0539 AC-02
func TestSFTPOffAndOn(t *testing.T) {
	n := newDaemonNode(t)
	n.answer(n.set(map[string]any{"sftp_listen": ""}), statusApplied)
	n.wantAddress("off, before the Hello", ":8443|8443|2022")
	if got := openListeners(n.get()); !slices.Equal(got, []string{"sftp_listen=:2022"}) {
		t.Errorf("open listeners %v", got)
	}
	n.hello(8443, 0)
	n.wantAddress("off", ":8443|8443|0")
	cmd := n.set(map[string]any{"sftp_listen": ":2222"})
	n.wantAddress("on, before the answer", ":8443|8443|0")
	if ports, err := n.p.App.Infra.NodeResources(t.Context(), n.p.Pool, n.d.NodeID); err != nil || !slices.Contains(ports.DaemonPorts(), 2222) {
		t.Errorf("ports of the daemon %v, %v", ports.DaemonPorts(), err)
	}
	n.answer(cmd, statusApplied)
	n.hello(8443, 2222)
	n.wantAddress("on", ":8443|8443|2222")
	if got := openListeners(n.get()); !slices.Equal(got, []string{"sftp_listen=:2022"}) {
		t.Errorf("open listeners %v", got)
	}
}

// The port of a proxy or a port forwarding in the public URL is not the
// listener's and stays; an address without a port has the one of its scheme.
//
// Task: TASK-0539 AC-02
func TestPublicURLBehindAProxyStays(t *testing.T) {
	n := newDaemonNode(t)
	public := func(url string) {
		t.Helper()
		if _, err := n.p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET public_url = $2 WHERE id = $1`, n.d.NodeID, url); err != nil {
			t.Fatal(err)
		}
	}
	public("https://node.example.test")
	n.answer(n.set(map[string]any{"listen": ":9443"}), statusApplied)
	n.wantAddress("behind a proxy", "|9443|2022")
	n.answer(n.set(map[string]any{"listen": ":443"}), statusApplied)
	n.wantAddress("still behind a proxy", "|443|2022")
	// Now the port of the URL is the listener's.
	n.answer(n.set(map[string]any{"listen": ":9443"}), statusRejected, "listen=daemon_port_in_use")
	n.wantAddress("refused", "|443|2022")
	n.answer(n.set(map[string]any{"listen": ":9444"}), statusApplied)
	n.wantAddress("direct", ":9444|9444|2022")
}

// A node keeps the settings its operator set locally, with and without
// --no-remote-settings: a change is refused for exactly those fields, in both
// operations, and nothing of the update is stored.
//
// Task: TASK-0539 AC-01
func TestLockedSettingsAreRefused(t *testing.T) {
	for name, disabled := range map[string]bool{"set locally": false, "no remote settings": true} {
		t.Run(name, func(t *testing.T) {
			n := newDaemonNode(t)
			n.report(&daemonv1.NodeRuntimeReport{RemoteSettingsDisabled: disabled, LockedFields: []string{"listen", "log_level", "pids", "upload_limit_mib", "memory_reserve_mib"},
				DaemonSettings: []*daemonv1.EffectiveDaemonSetting{
					{Key: "listen", Value: new(":8443"), Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_ENV},
					{Key: "log_max_file", Value: new("3"), Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_DEFAULT},
				}})
			before := revision(t, n.p, n.d.NodeID)
			wantProblem(t, "daemon settings", n.patch(n.admin, map[string]any{"listen": ":9443", "log_level": "debug", "log_max_file": 5}),
				http.StatusConflict, apierrors.RemoteSettingsDisabled, "listen", "log_level")
			wantProblem(t, "node settings", uploadSFTPPatch(n.p, n.d.NodeID, n.admin, map[string]any{"pids": 100, "upload_limit_mib": 5, "tmpfs_size_mib": 64, "memory_reserve_mib": 4096}),
				http.StatusConflict, apierrors.RemoteSettingsDisabled, "pids", "upload_limit_mib", "memory_reserve_mib")
			if got := revision(t, n.p, n.d.NodeID); got != before {
				t.Errorf("a refused change raised the revision %d → %d", before, got)
			}
			// An unchanged locked value is no change.
			n.view(n.patch(n.admin, map[string]any{"listen": nil, "log_max_file": 5}))
			if res := uploadSFTPPatch(n.p, n.d.NodeID, n.admin, map[string]any{"tmpfs_size_mib": 64}); res.Status != http.StatusOK {
				t.Errorf("an unlocked field: %d %s", res.Status, res.Body)
			}
			v := n.get()
			if v.Effective == nil || len(*v.Effective) != 2 || !(*v.Effective)[0].Locked || (*v.Effective)[1].Locked {
				t.Errorf("effective rows %+v", v.Effective)
			}
			var node openapi.Node
			n.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + n.d.NodeID, Cookie: n.admin}).JSON(t, &node)
			if want := []openapi.RemoteSettingsLockedField{"memory_reserve_mib", "pids", "upload_limit_mib"}; node.RemoteSettingsLockedFields == nil || !slices.Equal(*node.RemoteSettingsLockedFields, want) ||
				node.RemoteSettingsDisabled == nil || *node.RemoteSettingsDisabled != disabled {
				t.Errorf("node locks %v", node.RemoteSettingsLockedFields)
			}
			// The operator removes the local values.
			n.report(&daemonv1.NodeRuntimeReport{})
			n.view(n.patch(n.admin, map[string]any{"listen": ":9443", "log_level": "debug"}))
		})
	}
}

// A listener never takes a port that the node already uses, and no allocation
// takes the port of a listener that the node may still use.
//
// Task: TASK-0539 AC-01
func TestDaemonListenerPorts(t *testing.T) {
	n := newDaemonNode(t)
	allocate := func(port string) paneltest.Response {
		t.Helper()
		return n.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + n.d.NodeID + "/allocations", Cookie: n.admin,
			Body: map[string]any{"ip": "0.0.0.0", "ports": []string{port}, "alias": nil}})
	}
	if res := allocate("30000"); res.Status != http.StatusCreated {
		t.Fatalf("allocation: %d %s", res.Status, res.Body)
	}
	if _, err := n.p.Pool.Exec(t.Context(), `WITH credential AS (INSERT INTO databases.host_credentials (host_id, version, admin_user, password, created_at) VALUES ('dbh_1', 1, 'root', '\x00', now()))
INSERT INTO databases.hosts (id, name, host, port, display_address, admin_user, credential_version, tls_mode, engine, version, grant_escape, created_at, container_access)
VALUES ('dbh_1', 'db', '10.0.0.20', 3306, 'db.example.test', 'root', 1, 'required', 'mysql', '8.0', 'escaped', now(),
jsonb_build_array(jsonb_build_object('node_id', $1::text, 'address', '10.0.0.20', 'port', 3306)))`, n.d.NodeID); err != nil {
		t.Fatal(err)
	}
	refuse := func(when string, body map[string]any, fields ...string) {
		t.Helper()
		wantProblem(t, when, n.patch(n.admin, body), http.StatusConflict, apierrors.DaemonPortInUse, fields...)
	}
	refuse("an allocation", map[string]any{"listen": ":30000"}, "listen")
	refuse("a database host", map[string]any{"sftp_listen": "203.0.113.5:3306"}, "sftp_listen")
	refuse("the SFTP port", map[string]any{"listen": ":2022"}, "listen")
	refuse("the data port", map[string]any{"sftp_listen": ":8443"}, "sftp_listen")
	refuse("the same port", map[string]any{"listen": ":9443", "sftp_listen": "203.0.113.5:9443"}, "listen", "sftp_listen")
	refuse("a swap", map[string]any{"listen": ":2022", "sftp_listen": ":8443"}, "listen", "sftp_listen")

	cmd := n.set(map[string]any{"listen": ":9443"})
	for _, port := range []string{"8443", "9443", "2022"} {
		if res := allocate(port); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("allocation of %s while the change is pending: %d %s", port, res.Status, res.Body)
		}
	}
	refuse("the previous data port, pending", map[string]any{"sftp_listen": ":8443"}, "sftp_listen")
	n.answer(cmd, statusApplied)
	n.hello(9443, 2022)
	refuse("the previous data port, still open", map[string]any{"sftp_listen": ":8443"}, "sftp_listen")
	if res := allocate("8443"); res.Status != http.StatusUnprocessableEntity {
		t.Errorf("allocation of the previous port: %d %s", res.Status, res.Body)
	}
	n.p.Clock.Advance(10*time.Minute + time.Second)
	if v := n.get(); len(v.OpenListeners) != 0 {
		t.Errorf("open listeners after 10 minutes: %v", openListeners(v))
	}
}

// A node below v1.13, or one that cannot apply the settings, gets none of them
// and never counts as one that applied them.
//
// Task: TASK-0539 AC-01 AC-02
func TestDaemonSettingsNeedACapableNode(t *testing.T) {
	n := newDaemonNode(t)
	refuse := func(when, reason string) {
		t.Helper()
		before := revision(t, n.p, n.d.NodeID)
		res := n.patch(n.admin, map[string]any{"log_max_file": 7})
		var body struct{ Code, Reason string }
		res.JSON(t, &body)
		if res.Status != http.StatusServiceUnavailable || body.Code != string(apierrors.FeatureUnavailable) || body.Reason != reason {
			t.Errorf("%s: %d %s, want feature_unavailable with %s", when, res.Status, res.Body, reason)
		}
		if got := revision(t, n.p, n.d.NodeID); got != before {
			t.Errorf("%s: a refused change raised the revision", when)
		}
	}
	report := &daemonv1.NodeRuntimeReport{DaemonSettings: []*daemonv1.EffectiveDaemonSetting{
		{Key: "log_max_file", Value: new("5"), Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_REMOTE}}}
	n.answer(n.set(map[string]any{"log_max_file": 5}), statusApplied)
	n.report(report)
	if v := n.wantStatus("v1.13", openapi.NodeDaemonSettingsApplied); v.Effective == nil {
		t.Error("no effective values")
	}

	node, err := n.p.App.Infra.GetNode(t.Context(), nil, n.d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	registry := n.p.App.Registry.(*nodelink.MemRegistry) //nolint:forcetypeassert // checked in attach
	registry.SetUnsupportedNodeSettings(n.conn, node.HelloSession, []string{"daemon"})
	refuse("a build without the settings", "feature_unavailable")
	n.wantStatus("a build without the settings", openapi.NodeDaemonSettingsPending)
	registry.SetUnsupportedNodeSettings(n.conn, node.HelloSession, nil)
	n.wantStatus("a complete build", openapi.NodeDaemonSettingsApplied)

	for _, version := range []string{infra.UploadSFTPContractVersion, infra.ContractVersion, infra.PreviousContractVersion} {
		n.d.Contract = version
		if s := n.hello(8443, 2022).GetNodeSettings(); s == nil || s.Daemon != nil {
			t.Errorf("a %s node receives %v", version, s)
		}
		refuse(version, "node_outdated")
		if v := n.wantStatus(version, openapi.NodeDaemonSettingsPending); v.Effective != nil || v.Configured.LogMaxFile == nil {
			t.Errorf("%s: %+v", version, v)
		}
	}
	// Without configured settings there is nothing to wait for.
	n.enroll("older")
	n.d.Contract = infra.UploadSFTPContractVersion
	n.hello(8443, 2022)
	n.wantStatus("an older node without settings", openapi.NodeDaemonSettingsApplied)
}

// Settings and answers belong to one node and one enrollment: another node
// never receives them and cannot answer for them, and neither can an earlier
// enrollment.
//
// Task: TASK-0539 AC-01 AC-02
func TestDaemonSettingsStayWithTheirNode(t *testing.T) {
	n := newDaemonNode(t)
	cmd := n.set(map[string]any{"listen": ":9443"})
	a, connA := n.d, n.conn
	n.enroll("other-node")
	b := n.d
	if s := n.hello(8443, 2022).GetNodeSettings(); s == nil || s.Daemon != nil {
		t.Fatalf("the other node receives %v", s)
	}
	if err := n.p.App.NodeSettings.Deliver(t.Context(), b.NodeID); err != nil {
		t.Fatal(err)
	}
	for drained := false; !drained; {
		select {
		case c := <-n.conn.Out():
			if c.GetApplyNodeSettings().GetNodeSettings().GetDaemon() != nil || c.GetCommandId() == cmd.GetCommandId() {
				t.Fatalf("the other node receives %v", c)
			}
		default:
			drained = true
		}
	}
	// The other node answers with the command of the first.
	n.answer(cmd, statusRejected, "listen=daemon_port_in_use")
	n.report(&daemonv1.NodeRuntimeReport{LockedFields: []string{"listen"},
		NodeSettingsOutcome: outcome(cmd.GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision(), statusRejected, "listen=daemon_port_in_use")})
	n.wantAddress("the other node", ":8443|8443|2022")

	n.d, n.conn = a, connA
	n.wantStatus("the first node", openapi.NodeDaemonSettingsPending)
	n.wantAddress("the first node", ":9443|9443|2022")
	if view, err := n.p.App.Infra.NodeRuntimeOf(t.Context(), nil, a.NodeID); err != nil || view.Reported || len(view.LockedDaemonFields) != 0 {
		t.Errorf("the first node has the report of the other: %+v, %v", view, err)
	}

	// An answer for a revision the panel never sent would also cover the next
	// changes.
	sent := cmd.GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision()
	n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(sent<<8, statusApplied)})
	n.wantStatus("an answer for an unknown revision", openapi.NodeDaemonSettingsPending)

	// The first node enrolls again: the old daemon can no longer answer.
	old := *a
	enrollment, err := n.p.App.Infra.IssueEnrollmentToken(t.Context(), a.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := n.p.EnrollWith(enrollment.Token)
	if err != nil {
		t.Fatal(err)
	}
	n.d = &old
	result := paneltest.ResultMsg(cmd.GetCommandId(), "")
	result.NodeSettings = outcome(cmd.GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision(), statusRejected, "listen=daemon_port_in_use")
	if err := n.process(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}); err == nil {
		t.Error("an answer of the previous enrollment was processed")
	}
	// The store refuses it too, whoever calls it.
	tx, err := n.p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := n.p.App.NodeSettings.ApplyOutcomeTx(t.Context(), tx, a.NodeID, int64(old.Epoch), result.NodeSettings); err != nil { //nolint:gosec // a test epoch
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	n.wantStatus("an answer of the previous enrollment", openapi.NodeDaemonSettingsPending)
	n.wantAddress("an answer of the previous enrollment", ":9443|9443|2022")
	n.d = again
	n.d.Contract = infra.DaemonSettingsContractVersion
	hello := n.hello(8443, 2022)
	if hello.GetNodeSettings().GetDaemon().GetListen() != ":9443" {
		t.Fatalf("the new daemon receives %v", hello.GetNodeSettings())
	}
	n.wantStatus("the new daemon", openapi.NodeDaemonSettingsPending)
	n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(hello.GetNodeSettings().GetSettingsRevision(), statusApplied)})
	v := n.wantStatus("the new daemon applied them", openapi.NodeDaemonSettingsApplied)
	n.wantAddress("the new daemon applied them", ":9443|9443|2022")
	if got := openListeners(v); !slices.Equal(got, []string{"listen=:8443"}) {
		t.Errorf("open listeners %v", got)
	}
}

// The values in force say where they come from, who can change them and which
// key does; a secret has no value, whatever the node sends.
//
// Task: TASK-0539 AC-03
func TestEffectiveDaemonSettings(t *testing.T) {
	n := newDaemonNode(t)
	const secret = "hunter2-secret-value"
	n.report(&daemonv1.NodeRuntimeReport{LockedFields: []string{"timezone", "pids"}, DaemonSettings: []*daemonv1.EffectiveDaemonSetting{
		{Key: "timezone", Value: new("Europe/Berlin"), Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_ENV},
		{Key: "log_max_size_mib", Value: new("20"), Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_REMOTE},
		{Key: "edge", Value: new("none"), Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_DEFAULT},
		{Key: "pids", Value: new("512"), Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_FLAG},
		{Key: "servers_dir", Value: new("/var/lib/halvo/servers"), Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_DEFAULT},
		{Key: "registry_auth_file", Value: new(secret), Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_ENV},
		{Key: "token", Value: new(secret), Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_FLAG},
		{Key: "token_file", Value: new(secret), Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_FLAG},
	}})
	key := func(s string) *string { return &s }
	want := []openapi.NodeDaemonSettingRow{
		{Name: "timezone", Value: new("Europe/Berlin"), Source: "env", Scope: "panel", Locked: true, EnvKey: key("HALVOD_TIMEZONE")},
		{Name: "log_max_size_mib", Value: new("20"), Source: "remote", Scope: "panel", EnvKey: key("HALVOD_LOG_MAX_SIZE")},
		{Name: "edge", Value: new("none"), Source: "default", Scope: "root"},
		{Name: "pids", Value: new("512"), Source: "flag", Scope: "panel", Locked: true},
		{Name: "servers_dir", Value: new("/var/lib/halvo/servers"), Source: "default", Scope: "local", Locked: true, EnvKey: key("HALVOD_SERVERS_DIR")},
		{Name: "registry_auth_file", Source: "env", Scope: "local", Locked: true, EnvKey: key("HALVOD_REGISTRY_AUTH_FILE")},
		{Name: "token", Source: "flag", Scope: "local", Locked: true},
		{Name: "token_file", Source: "flag", Scope: "local", Locked: true, EnvKey: key("HALVOD_TOKEN_FILE")},
	}
	res := n.p.Do(paneltest.Request{Method: http.MethodGet, Path: n.path(), Cookie: n.admin})
	if got := n.view(res); got.Effective == nil || !reflect.DeepEqual(*got.Effective, want) {
		t.Errorf("effective values:\n%s", res.Body)
	}
	var stored string
	if err := n.p.Pool.QueryRow(t.Context(), `SELECT row_to_json(d)::text FROM infra.node_daemon_settings d WHERE node_id = $1`, n.d.NodeID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, secret) || strings.Contains(string(res.Body), secret) || strings.Contains(n.p.Logs.String(), secret) {
		t.Error("a secret of the node was stored, returned or logged")
	}
}

// Rows outside their bounds are left out and logged without their text; the
// rest of the report counts.
//
// Task: TASK-0539 AC-01
func TestEffectiveDaemonSettingsAreBounded(t *testing.T) {
	row := func(key, value string) *daemonv1.EffectiveDaemonSetting {
		return &daemonv1.EffectiveDaemonSetting{Key: key, Value: &value, Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_ENV}
	}
	many := []*daemonv1.EffectiveDaemonSetting{}
	for i := range 200 {
		many = append(many, row(fmt.Sprintf("setting_%d", i), "x"))
	}
	large := []*daemonv1.EffectiveDaemonSetting{}
	for i := range 10 {
		large = append(large, row(fmt.Sprintf("setting_%d", i), strings.Repeat("x", 10<<10)))
	}
	for name, c := range map[string]struct {
		rows []*daemonv1.EffectiveDaemonSetting
		kept int
	}{
		"bad rows": {[]*daemonv1.EffectiveDaemonSetting{row("listen", ":8443"), row("listen", ":1"), row("Bad Name", "x"), row("log_level", "in\x00fo"),
			row("timezone", strings.Repeat("x", 17<<10)), {Key: "edge", Value: new("none")}, row("cpu_burst", "true")}, 2},
		"too many":  {many, 128},
		"too large": {large, 6},
	} {
		t.Run(name, func(t *testing.T) {
			n := newDaemonNode(t)
			n.report(&daemonv1.NodeRuntimeReport{LockedFields: []string{"listen"}, DaemonSettings: c.rows})
			v := n.get()
			if v.Effective == nil || len(*v.Effective) != c.kept {
				t.Fatalf("kept %v, want %d rows", v.Effective, c.kept)
			}
			wantProblem(t, "the locks of the report", n.patch(n.admin, map[string]any{"listen": ":9443"}), http.StatusConflict, apierrors.RemoteSettingsDisabled, "listen")
			if logs := n.p.Logs.String(); !strings.Contains(logs, "daemon settings left out") || strings.Contains(logs, "Bad Name") {
				t.Errorf("logs: %s", logs)
			}
		})
	}
}

// A runtime report with an unknown or repeated lock is refused as a whole, so
// it cannot unlock anything; every known name is accepted at once.
//
// Task: TASK-0539 AC-01
func TestRuntimeReportNames(t *testing.T) {
	locks := append(slices.Clone(infra.LockedFields), daemonsettings.Fields()...)
	unsupported := []string{"tmpfs_size_mib", "tmpfs_exec", "pids", "dns_servers", "bridge_mtu", "chown_on_start", "console_lines_per_second", "console_backlog_lines",
		"upload_limit_mib", "sftp_max_sessions_per_user_server", "sftp_max_authenticating_connections_per_ip", "sftp_key_only",
		"pull_private_allowlist", "pull_plain_http", "pull_max_redirects", "backup_export_max_bytes", "backup_archive_digest", nodesettings.DaemonField}
	if err := infra.ValidateNodeRuntime(&daemonv1.NodeRuntimeReport{LockedFields: locks, UnsupportedNodeSettings: unsupported}); err != nil {
		t.Errorf("every name: %v", err)
	}
	for _, name := range append(slices.Clone(localOnly), "sftp_read_only", "pull_disabled", "Listen", "") {
		if infra.ValidateNodeRuntime(&daemonv1.NodeRuntimeReport{LockedFields: []string{name}}) == nil {
			t.Errorf("lock %q accepted", name)
		}
	}
	if infra.ValidateNodeRuntime(&daemonv1.NodeRuntimeReport{LockedFields: []string{"listen", "listen"}}) == nil {
		t.Error("a repeated lock accepted")
	}
	for _, names := range [][]string{{"listen"}, {"daemon", "daemon"}, {"settings_revision"}} {
		if infra.ValidateNodeRuntime(&daemonv1.NodeRuntimeReport{UnsupportedNodeSettings: names}) == nil {
			t.Errorf("unsupported settings %v accepted", names)
		}
	}
}
