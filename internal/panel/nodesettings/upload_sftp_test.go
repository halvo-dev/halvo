package nodesettings_test

import (
	"net/http"
	"slices"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

func uploadSFTPPatch(p *paneltest.Panel, nodeID, cookie string, fields map[string]any) paneltest.Response {
	body := map[string]any{
		"disk_overallocation_percent":   nil,
		"memory_overallocation_percent": nil,
		"reserved_shared_cores":         nil,
		"memory_reserve_mib":            nil,
	}
	for name, value := range fields {
		body[name] = value
	}
	return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + nodeID, Cookie: cookie, Body: body})
}

func uploadSFTPView(t *testing.T, res paneltest.Response, want nodesettings.UploadSFTP) *openapi.NodeSettings {
	t.Helper()
	var node openapi.Node
	if res.Status != http.StatusOK {
		t.Fatalf("node settings: %d %s", res.Status, res.Body)
	}
	res.JSON(t, &node)
	s := node.Settings
	if s == nil || s.UploadLimitMib == nil || s.SftpMaxSessionsPerUserServer == nil ||
		s.SftpMaxAuthenticatingConnectionsPerIp == nil || s.SftpKeyOnly == nil {
		t.Fatalf("missing upload/SFTP settings: %s", res.Body)
	}
	if *s.UploadLimitMib != int(want.UploadLimitMiB) || *s.SftpMaxSessionsPerUserServer != int(want.SFTPUserSessions) ||
		*s.SftpMaxAuthenticatingConnectionsPerIp != int(want.SFTPPreAuth) || *s.SftpKeyOnly != want.SFTPKeyOnly {
		t.Fatalf("want %+v, got %s", want, res.Body)
	}
	return s
}

func noUploadSFTPOverrides(s *daemonv1.NodeSettings) bool {
	return s != nil && s.UploadLimitMib == nil && s.SftpMaxSessionsPerUserServer == nil &&
		s.SftpMaxAuthenticatingConnectionsPerIp == nil && s.SftpKeyOnly == nil
}

// Task: TASK-0538 AC-01
func TestUploadSFTPSettingsUpdateAndAcknowledgement(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("upload-settings-admin", true))
	d := p.EnrollNode("upload-settings")
	d.Contract = "v1.12"
	d.MustHello(t)
	serverID, _ := p.CreateServer(admin, d.NodeID, "")
	registry, ok := p.App.Registry.(*nodelink.MemRegistry)
	if !ok {
		t.Fatal("unexpected registry")
	}
	conn := registry.Attach(d.NodeID, 1)
	defer registry.Detach(conn)

	readRevision := func() uint64 {
		t.Helper()
		var rev uint64
		if err := p.Pool.QueryRow(t.Context(), `SELECT settings_revision FROM infra.nodes WHERE id = $1`, d.NodeID).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	fields := map[string]any{
		"upload_limit_mib": nodesettings.MaxUploadLimitMiB, "sftp_max_sessions_per_user_server": 128,
		"sftp_max_authenticating_connections_per_ip": 256, "sftp_key_only": true,
	}
	want := nodesettings.UploadSFTP{UploadLimitMiB: 1048576, SFTPUserSessions: 128, SFTPPreAuth: 256, SFTPKeyOnly: true}
	before := readRevision()
	uploadSFTPView(t, uploadSFTPPatch(p, d.NodeID, admin, fields), want)
	rev := readRevision()
	if rev <= before {
		t.Fatalf("settings revision %d → %d", before, rev)
	}
	names := []string{"upload_limit_mib", "sftp_max_sessions_per_user_server", "sftp_max_authenticating_connections_per_ip", "sftp_key_only"}
	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.Prop("changed", names))

	checkWire := func(s *daemonv1.NodeSettings) {
		t.Helper()
		if s == nil || s.GetSettingsRevision() != rev ||
			s.GetUploadLimitMib() != 1048576 || s.GetSftpMaxSessionsPerUserServer() != 128 ||
			s.GetSftpMaxAuthenticatingConnectionsPerIp() != 256 || !s.GetSftpKeyOnly() {
			t.Fatalf("revision %d settings: %v", rev, s)
		}
	}
	var cmd *daemonv1.Command
	select {
	case cmd = <-conn.Out():
		checkWire(cmd.GetApplyNodeSettings().GetNodeSettings())
	default:
		t.Fatal("no ApplyNodeSettings push")
	}
	if get, err := d.Client().GetServer(t.Context(), &daemonv1.GetServerRequest{ServerId: serverID}); err != nil {
		t.Fatal(err)
	} else {
		checkWire(get.GetNodeSettings())
	}
	result := paneltest.ResultMsg(cmd.GetCommandId(), "")
	result.NodeSettings = &daemonv1.NodeSettingsOutcome{SettingsRevision: cmd.GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision() - 1}
	apply := func() {
		t.Helper()
		_, err := p.App.NodeLink.Process(t.Context(), d.NodeID, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}})
		if err != nil {
			t.Fatal(err)
		}
	}
	apply()
	if acknowledged(t, p, d.NodeID) {
		t.Fatal("stale revision acknowledged the update")
	}
	result.NodeSettings.SettingsRevision++
	apply()
	if !acknowledged(t, p, d.NodeID) {
		t.Fatal("persisted revision did not acknowledge the update")
	}
	fields["upload_limit_mib"], fields["sftp_key_only"] = nil, nil
	uploadSFTPView(t, uploadSFTPPatch(p, d.NodeID, admin, fields), want)
	if got := readRevision(); got != rev {
		t.Fatalf("null and unchanged values changed revision to %d", got)
	}
	checkWire(d.MustHello(t).GetNodeSettings())

	for _, version := range []string{"v1.11", "v1.10"} {
		d.Contract = version
		if wire := d.MustHello(t).GetNodeSettings(); !noUploadSFTPOverrides(wire) {
			t.Fatalf("%s received new fields: %v", version, wire)
		}
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + d.NodeID, Cookie: admin})
		view := uploadSFTPView(t, res, want)
		var unapplied []openapi.UnappliedNodeSetting
		for _, name := range names {
			unapplied = append(unapplied, openapi.UnappliedNodeSetting{Field: openapi.UnappliedNodeSettingField(name), Reason: openapi.UnappliedNodeOutdated})
		}
		if view.UnappliedFields == nil || !slices.Equal(*view.UnappliedFields, unapplied) {
			t.Fatalf("%s unapplied_fields: %s", version, res.Body)
		}
	}
	enrollment, err := p.App.Infra.IssueEnrollmentToken(t.Context(), d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.EnrollWith(enrollment.Token); err != nil {
		t.Fatal(err)
	}
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + d.NodeID, Cookie: admin})
	view := uploadSFTPView(t, res, want)
	if view.UnappliedFields != nil || view.NodeOutdated != nil {
		t.Fatalf("re-enrollment did not clear the old capability report: %s", res.Body)
	}
}

// Task: TASK-0538 AC-01
func TestUploadSFTPSettingsRejectInvalidOrUnsupportedPatch(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("upload-settings-admin", true))
	regular := p.Login(p.CreateUser("upload-settings-user", false))
	d := p.EnrollNode("uploads")
	before := revision(t, p, d.NodeID)
	refuse := func(cookie string, patch map[string]any, status int, reason string) {
		t.Helper()
		patch["disk_overallocation_percent"] = 100
		res := uploadSFTPPatch(p, d.NodeID, cookie, patch)
		if res.Status != status {
			t.Fatalf("want status %d, got %d: %s", status, res.Status, res.Body)
		}
		if reason != "" {
			var body struct{ Code, Reason string }
			res.JSON(t, &body)
			if body.Code != "feature_unavailable" || body.Reason != reason {
				t.Fatalf("want feature_unavailable with %s: %s", reason, res.Body)
			}
		}
		if got := revision(t, p, d.NodeID); got != before {
			t.Fatalf("refused request changed revision to %d", got)
		}
	}
	refuse(regular, map[string]any{"sftp_key_only": true}, http.StatusForbidden, "")
	refuse(admin, map[string]any{"sftp_key_only": true}, http.StatusServiceUnavailable, "node_outdated")
	for _, version := range []string{"v1.10", "v1.11"} {
		d.Contract = version
		d.MustHello(t)
		before = revision(t, p, d.NodeID)
		refuse(admin, map[string]any{"upload_limit_mib": 1}, http.StatusServiceUnavailable, "node_outdated")
	}
	d.Contract = "v1.12"
	d.MustHello(t)
	before = revision(t, p, d.NodeID)
	for _, field := range []struct {
		name string
		bad  []any
	}{
		{"upload_limit_mib", []any{-1, 1048577, 1.5}},
		{"sftp_max_sessions_per_user_server", []any{0, 129}},
		{"sftp_max_authenticating_connections_per_ip", []any{0, 257}},
		{"sftp_key_only", []any{"true"}},
	} {
		for _, value := range field.bad {
			refuse(admin, map[string]any{field.name: value}, http.StatusUnprocessableEntity, "")
		}
	}

	// Once the daemon reports fields it cannot apply, reject even a mixed
	// request. A default for an unsupported field does not need support.
	node, err := p.App.Infra.GetNode(t.Context(), nil, d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	registry, ok := p.App.Registry.(*nodelink.MemRegistry)
	if !ok {
		t.Fatal("unexpected registry")
	}
	conn := registry.Attach(d.NodeID, node.Epoch)
	defer registry.Detach(conn)
	registry.SetUnsupportedNodeSettings(conn, node.HelloSession, []string{"sftp_key_only"})
	refuse(admin, map[string]any{"upload_limit_mib": 1, "sftp_key_only": true}, http.StatusServiceUnavailable, "feature_unavailable")
	res := uploadSFTPPatch(p, d.NodeID, admin, map[string]any{"sftp_key_only": nil})
	if res.Status != http.StatusUnprocessableEntity {
		t.Fatalf("all-null patch: %d %s", res.Status, res.Body)
	}
	want := nodesettings.UploadSFTP{UploadLimitMiB: 1, SFTPUserSessions: 1, SFTPPreAuth: 1}
	res = uploadSFTPPatch(p, d.NodeID, admin, map[string]any{"upload_limit_mib": 1, "sftp_max_sessions_per_user_server": 1,
		"sftp_max_authenticating_connections_per_ip": 1, "sftp_key_only": false})
	s := uploadSFTPView(t, res, want)
	if s.DiskOverallocationPercent == 100 {
		t.Fatalf("refused update persisted another setting: %s", res.Body)
	}
	registry.SetUnsupportedNodeSettings(conn, node.HelloSession, []string{"upload_limit_mib"})
	res = p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + d.NodeID, Cookie: admin})
	s = uploadSFTPView(t, res, want)
	unapplied := []openapi.UnappliedNodeSetting{{Field: "upload_limit_mib", Reason: openapi.UnappliedFeatureUnavailable}}
	if s.UnappliedFields == nil || !slices.Equal(*s.UnappliedFields, unapplied) {
		t.Fatalf("missing runtime refusal reason: %s", res.Body)
	}
}

// Task: TASK-0538 AC-02
func TestUploadSFTPDefaultsPreserveLegacyBehavior(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("upload-defaults-admin", true))
	d := p.EnrollNode("upload-defaults")
	path := "/api/application/nodes/" + d.NodeID
	defaults := nodesettings.UploadSFTP{SFTPUserSessions: 4, SFTPPreAuth: 8}
	uploadSFTPView(t, p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: admin}), defaults)
	d.Contract = infra.PreviousContractVersion
	d.MustHello(t)
	fields := map[string]any{"upload_limit_mib": 0, "sftp_max_sessions_per_user_server": 4,
		"sftp_max_authenticating_connections_per_ip": 8, "sftp_key_only": false}
	uploadSFTPView(t, uploadSFTPPatch(p, d.NodeID, admin, fields), defaults)
	d.Contract = "v1.12"
	if got := d.MustHello(t).GetNodeSettings(); !noUploadSFTPOverrides(got) {
		t.Fatalf("defaults should select legacy behavior: %v", got)
	}
	uploadSFTPView(t, uploadSFTPPatch(p, d.NodeID, admin, map[string]any{"sftp_key_only": true}),
		nodesettings.UploadSFTP{SFTPUserSessions: 4, SFTPPreAuth: 8, SFTPKeyOnly: true})
	uploadSFTPView(t, uploadSFTPPatch(p, d.NodeID, admin, fields), defaults)
	if got := d.MustHello(t).GetNodeSettings(); !noUploadSFTPOverrides(got) {
		t.Fatalf("reset should select legacy behavior: %v", got)
	}
}
