package nodesettings_test

import (
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// containerDefaults are the values of a node nobody configured.
func containerDefaults() map[string]any {
	return map[string]any{"tmpfs_size_mib": 100.0, "tmpfs_exec": false, "pids": 512.0, "dns_servers": []any{},
		"bridge_mtu": 0.0, "chown_on_start": false, "console_lines_per_second": 2000.0, "console_backlog_lines": 500.0}
}

func containerView(t *testing.T, res paneltest.Response, want map[string]any) {
	t.Helper()
	if res.Status != http.StatusOK {
		t.Fatalf("node settings: %d %s", res.Status, res.Body)
	}
	var node struct{ Settings map[string]any }
	res.JSON(t, &node)
	got := map[string]any{}
	for name := range want {
		got[name] = node.Settings[name]
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("settings %v, want %v", got, want)
	}
}

func getNode(p *paneltest.Panel, nodeID, cookie string) paneltest.Response {
	return p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + nodeID, Cookie: cookie})
}

func noContainerOverrides(s *daemonv1.NodeSettings) bool {
	return s != nil && s.GetTmpfsSizeMib() == 0 && !s.GetTmpfsExec() && s.GetPids() == 0 && len(s.GetDnsServers()) == 0 &&
		s.GetBridgeMtu() == 0 && !s.GetChownOnStart() && s.GetConsoleLinesPerSecond() == 0 && s.GetConsoleBacklogLines() == 0
}

// containerFields are the fields of v1.11; TestBridgeMTU covers bridge_mtu.
var containerFields = []string{"tmpfs_size_mib", "tmpfs_exec", "pids", "dns_servers", "chown_on_start",
	"console_lines_per_second", "console_backlog_lines"}

// Task: TASK-0534 AC-02
func TestContainerDefaultsUpdateAndDelivery(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("container-admin", true))
	d := p.EnrollNode("container")
	d.Contract = infra.ContainerContractVersion
	d.MustHello(t)
	registry, ok := p.App.Registry.(*nodelink.MemRegistry)
	if !ok {
		t.Fatal("unexpected registry")
	}
	conn := registry.Attach(d.NodeID, 1)
	defer registry.Detach(conn)

	containerView(t, getNode(p, d.NodeID, admin), containerDefaults())
	before := revision(t, p, d.NodeID)
	fields := map[string]any{"tmpfs_size_mib": 4096, "tmpfs_exec": true, "pids": 32768,
		"dns_servers": []string{"192.0.2.53", "2001:DB8:0::53"}, "chown_on_start": true,
		"console_lines_per_second": 20000, "console_backlog_lines": 5000}
	want := map[string]any{"tmpfs_size_mib": 4096.0, "tmpfs_exec": true, "pids": 32768.0,
		"dns_servers": []any{"192.0.2.53", "2001:db8::53"}, "chown_on_start": true,
		"console_lines_per_second": 20000.0, "console_backlog_lines": 5000.0}
	containerView(t, uploadSFTPPatch(p, d.NodeID, admin, fields), want)
	rev := revision(t, p, d.NodeID)
	if rev <= before {
		t.Fatalf("settings revision %d → %d", before, rev)
	}
	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.Prop("changed", containerFields))
	checkWire := func(s *daemonv1.NodeSettings) {
		t.Helper()
		if s.GetTmpfsSizeMib() != 4096 || !s.GetTmpfsExec() || s.GetPids() != 32768 ||
			!slices.Equal(s.GetDnsServers(), []string{"192.0.2.53", "2001:db8::53"}) ||
			!s.GetChownOnStart() || s.GetConsoleLinesPerSecond() != 20000 || s.GetConsoleBacklogLines() != 5000 {
			t.Fatalf("wire settings: %v", s)
		}
	}
	select {
	case cmd := <-conn.Out():
		checkWire(cmd.GetApplyNodeSettings().GetNodeSettings())
	default:
		t.Fatal("no ApplyNodeSettings push")
	}

	// Null and absent members keep the values, and an unchanged value costs
	// no revision.
	keep := map[string]any{"pids": 32768}
	for _, name := range containerFields {
		if name != "pids" {
			keep[name] = nil
		}
	}
	containerView(t, uploadSFTPPatch(p, d.NodeID, admin, keep), want)
	if got := revision(t, p, d.NodeID); got != rev {
		t.Fatalf("null and unchanged values changed the revision to %d", got)
	}
	checkWire(d.MustHello(t).GetNodeSettings())

	// A node that falls back to v1.10 gets none of them and the API says so.
	d.Contract = infra.OldestContractVersion
	if wire := d.MustHello(t).GetNodeSettings(); !noContainerOverrides(wire) {
		t.Fatalf("v1.10 received the defaults: %v", wire)
	}
	var node openapi.Node
	res := getNode(p, d.NodeID, admin)
	res.JSON(t, &node)
	unapplied := []openapi.UnappliedNodeSetting{}
	for _, name := range containerFields {
		unapplied = append(unapplied, openapi.UnappliedNodeSetting{Field: openapi.UnappliedNodeSettingField(name), Reason: openapi.UnappliedNodeOutdated})
	}
	if node.Settings.UnappliedFields == nil || !slices.Equal(*node.Settings.UnappliedFields, unapplied) {
		t.Fatalf("unapplied_fields: %s", res.Body)
	}

	// Going back to the defaults needs no support by the node and clears the
	// overrides.
	containerView(t, uploadSFTPPatch(p, d.NodeID, admin, containerDefaults()), containerDefaults())
	d.Contract = infra.ContainerContractVersion
	if wire := d.MustHello(t).GetNodeSettings(); !noContainerOverrides(wire) {
		t.Fatalf("defaults must select the built-in values: %v", wire)
	}
}

// Every activity entry lists at most 20 names, also when one request changes
// more settings than that.
//
// Task: TASK-0534 AC-02
func TestNodeUpdateActivityStaysInBounds(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("container-admin", true))
	d := p.EnrollNode("container")
	d.Contract = infra.UploadSFTPContractVersion
	d.MustHello(t)
	res := uploadSFTPPatch(p, d.NodeID, admin, map[string]any{
		"disk_overallocation_percent": 7, "memory_overallocation_percent": 7, "memory_reserve_mib": 2048,
		"backup_upload_limit_kib": 7, "backup_download_limit_kib": 7, "backup_local_max_bytes": 1 << 30,
		"sftp_read_only": true, "tags": []string{"seven"}, "maintenance_mode": true,
		"upload_limit_mib": 7, "sftp_max_sessions_per_user_server": 7, "sftp_max_authenticating_connections_per_ip": 7, "sftp_key_only": true,
		"tmpfs_size_mib": 7, "tmpfs_exec": true, "pids": 7, "dns_servers": []string{"192.0.2.7"}, "chown_on_start": true,
		"console_lines_per_second": 7, "console_backlog_lines": 7})
	if res.Status != http.StatusOK {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	var names int
	if err := p.Pool.QueryRow(t.Context(), `SELECT jsonb_array_length(properties->'changed') FROM activity.events WHERE event = 'admin:node.update'`).Scan(&names); err != nil {
		t.Fatal(err)
	}
	if names != 20 {
		t.Fatalf("%d changed names, want 20", names)
	}
}

// Task: TASK-0534 AC-02, negative cases 1 and 2
func TestContainerDefaultsRefusals(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("container-admin", true))
	regular := p.Login(p.CreateUser("container-user", false))
	d := p.EnrollNode("container")
	refuse := func(cookie string, patch map[string]any, status int, reason string) {
		t.Helper()
		before := revision(t, p, d.NodeID)
		patch["disk_overallocation_percent"] = 100
		res := uploadSFTPPatch(p, d.NodeID, cookie, patch)
		var body struct{ Reason string }
		if res.Status == status && reason != "" {
			res.JSON(t, &body)
		}
		if res.Status != status || body.Reason != reason {
			t.Errorf("%v: want %d %q, got %d: %s", patch, status, reason, res.Status, res.Body)
		}
		if got := revision(t, p, d.NodeID); got != before {
			t.Errorf("%v: refused request changed the revision to %d", patch, got)
		}
	}
	refuse(regular, map[string]any{"pids": 100}, http.StatusForbidden, "")
	refuse(admin, map[string]any{"pids": 100}, http.StatusServiceUnavailable, "node_outdated")
	d.Contract = infra.OldestContractVersion
	d.MustHello(t)
	refuse(admin, map[string]any{"dns_servers": []string{"192.0.2.53"}}, http.StatusServiceUnavailable, "node_outdated")
	d.Contract = infra.ContainerContractVersion
	d.MustHello(t)

	// The panel listens on DNS port 53 of 192.0.2.10; the node has the
	// address 192.0.2.20.
	if _, err := p.Pool.Exec(t.Context(), `UPDATE infra.panel_protection SET tuples = '[{"address":"192.0.2.10","port":53},{"address":"192.0.2.11","port":443}]' WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(t.Context(), `INSERT INTO infra.allocations (id, node_id, ip, port, created_at) VALUES ('alc_dns', $1, '192.0.2.20', 25999, now())`, d.NodeID); err != nil {
		t.Fatal(err)
	}
	for name, values := range map[string][]any{
		"tmpfs_size_mib": {0, 4097, 1.5, "1"}, "tmpfs_exec": {"true", 1}, "pids": {0, -1, 32769},
		"bridge_mtu":     {-1, 1, 1279, 65536, 1400.5, "1400", true},
		"chown_on_start": {"false"}, "console_lines_per_second": {0, 20001}, "console_backlog_lines": {0, 5001},
		"dns_servers": {"192.0.2.53", []any{53}, []any{nil}, []string{"192.0.2.1", "192.0.2.2", "192.0.2.3", "192.0.2.4"},
			[]string{"192.0.2.53", "192.0.2.53"}, []string{"2001:db8::1", "2001:DB8:0::1"}, []string{""}, []string{"dns.example.test"}, []string{"192.0.2.53:53"},
			[]string{"127.0.0.1"}, []string{"::1"}, []string{"169.254.169.254"}, []string{"169.254.1.1"}, []string{"fe80::1"}, []string{"fe80::1%eth0"},
			[]string{"0.0.0.0"}, []string{"0.1.2.3"}, []string{"::"}, []string{"::192.0.2.1"}, []string{"::ffff:192.0.2.1"}, []string{"255.255.255.255"},
			[]string{"224.0.0.1"}, []string{"ff02::1"}, []string{"fd00:ec2::254"}, []string{"192.0.2.10"}, []string{"192.0.2.53", "192.0.2.20"}},
	} {
		for _, value := range values {
			refuse(admin, map[string]any{name: value}, http.StatusUnprocessableEntity, "")
		}
	}
	res := uploadSFTPPatch(p, d.NodeID, admin, map[string]any{"dns_servers": []string{"192.0.2.11"}})
	want := containerDefaults()
	want["dns_servers"] = []any{"192.0.2.11"}
	containerView(t, res, want)

	// A daemon that reports a field as unsupported refuses only this field.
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
	registry.SetUnsupportedNodeSettings(conn, node.HelloSession, []string{"chown_on_start"})
	refuse(admin, map[string]any{"pids": 100, "chown_on_start": true}, http.StatusServiceUnavailable, "feature_unavailable")
	want["pids"] = 100.0
	containerView(t, uploadSFTPPatch(p, d.NodeID, admin, map[string]any{"pids": 100, "chown_on_start": false}), want)
}

// The MTU of the server network goes to a v1.13 node and back to Docker's
// default. The panel shows it as saved, next to the MTU the network has.
//
// Task: TASK-0675 AC-01, AC-02
func TestBridgeMTU(t *testing.T) {
	n := newDaemonNode(t)
	mtu := func(want float64) map[string]any { return with(containerDefaults(), "bridge_mtu", want) }
	patch := func(value any) paneltest.Response {
		return uploadSFTPPatch(n.p, n.d.NodeID, n.admin, map[string]any{"bridge_mtu": value})
	}
	wantWire := func(when string, want uint32) {
		t.Helper()
		if got := n.command().GetApplyNodeSettings().GetNodeSettings(); got.GetBridgeMtu() != want {
			t.Errorf("%s: the node receives %v, want the MTU %d", when, got, want)
		}
		if got := n.hello(8443, 2022).GetNodeSettings(); got.GetBridgeMtu() != want {
			t.Errorf("%s: Hello carries %v, want the MTU %d", when, got, want)
		}
	}
	for _, value := range []uint32{1280, 65535, 1400} {
		containerView(t, patch(value), mtu(float64(value)))
		wantWire("set", value)
	}
	activitytest.AssertRecorded(t, n.p.Pool, genactivity.AdminNodeUpdate, activitytest.Prop("changed", []string{"bridge_mtu"}))

	// Servers keep the network in use, so the node reports its MTU until then.
	n.report(&daemonv1.NodeRuntimeReport{DaemonSettings: []*daemonv1.EffectiveDaemonSetting{
		{Key: "bridge_mtu", Value: new("1500"), Source: daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_REMOTE}}})
	effective := n.get().Effective
	if effective == nil || len(*effective) != 1 || (*effective)[0].Name != "bridge_mtu" || (*effective)[0].Value == nil || *(*effective)[0].Value != "1500" {
		t.Errorf("values in force: %v, want the MTU 1500 of the network", effective)
	}

	// Null and the stored value change nothing.
	before := revision(t, n.p, n.d.NodeID)
	for _, value := range []any{nil, 1400} {
		containerView(t, uploadSFTPPatch(n.p, n.d.NodeID, n.admin, map[string]any{"bridge_mtu": value, "pids": 512}), mtu(1400))
	}
	if got := revision(t, n.p, n.d.NodeID); got != before {
		t.Errorf("null and the stored value raised the revision from %d to %d", before, got)
	}
	containerView(t, patch(0), mtu(0))
	wantWire("reset", 0)

	if res := uploadSFTPPatch(n.p, n.d.NodeID, n.p.Login(n.p.CreateUser("mtu-user", false)), map[string]any{"bridge_mtu": 1400}); res.Status != http.StatusForbidden {
		t.Errorf("a regular user: %d %s", res.Status, res.Body)
	}
}

// with returns a copy of m with one other value.
func with(m map[string]any, name string, value any) map[string]any {
	out := maps.Clone(m)
	out[name] = value
	return out
}

// A daemon below v1.13 refuses every start while its network has another MTU
// than the settings. So a value needs v1.13, a node that goes back to an
// earlier version no longer receives it, and the panel says so. Docker's
// default is accepted for every node.
//
// Task: TASK-0675 AC-02
func TestBridgeMTUNeedsV113(t *testing.T) {
	n := newDaemonNode(t)
	set := func(fields map[string]any) paneltest.Response {
		return uploadSFTPPatch(n.p, n.d.NodeID, n.admin, fields)
	}
	refused := func(when, reason string, fields map[string]any) {
		t.Helper()
		before := revision(t, n.p, n.d.NodeID)
		res := set(fields)
		var body struct{ Code, Reason string }
		res.JSON(t, &body)
		if res.Status != http.StatusServiceUnavailable || body.Code != string(apierrors.FeatureUnavailable) || body.Reason != reason {
			t.Errorf("%s: %d %s, want feature_unavailable with %s", when, res.Status, res.Body, reason)
		}
		if got := revision(t, n.p, n.d.NodeID); got != before {
			t.Errorf("%s: a refused change raised the revision", when)
		}
	}
	unapplied := func(when string, want ...openapi.UnappliedNodeSetting) {
		t.Helper()
		var node openapi.Node
		getNode(n.p, n.d.NodeID, n.admin).JSON(t, &node)
		var got []openapi.UnappliedNodeSetting
		if node.Settings.UnappliedFields != nil {
			got = *node.Settings.UnappliedFields
		}
		if !slices.Equal(got, want) || node.Settings.BridgeMtu == nil || *node.Settings.BridgeMtu != 1400 {
			t.Errorf("%s: unapplied %v, MTU %v; want %v and the saved 1400", when, got, node.Settings.BridgeMtu, want)
		}
	}
	containerView(t, set(map[string]any{"bridge_mtu": 1400}), with(containerDefaults(), "bridge_mtu", 1400.0))
	unapplied("v1.13")

	node, err := n.p.App.Infra.GetNode(t.Context(), nil, n.d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	registry := n.p.App.Registry.(*nodelink.MemRegistry) //nolint:forcetypeassert // checked in attach
	registry.SetUnsupportedNodeSettings(n.conn, node.HelloSession, []string{"bridge_mtu"})
	refused("a build without the setting", "feature_unavailable", map[string]any{"bridge_mtu": 1450})
	unapplied("a build without the setting", openapi.UnappliedNodeSetting{Field: openapi.UnappliedBridgeMtu, Reason: openapi.UnappliedFeatureUnavailable})
	// The gate of the MTU does not let another setting pass.
	registry.SetUnsupportedNodeSettings(n.conn, node.HelloSession, []string{"pids"})
	refused("next to a default that the build lacks", "feature_unavailable", map[string]any{"bridge_mtu": 1450, "pids": 100})
	registry.SetUnsupportedNodeSettings(n.conn, node.HelloSession, nil)

	outdated := openapi.UnappliedNodeSetting{Field: openapi.UnappliedBridgeMtu, Reason: openapi.UnappliedNodeOutdated}
	for _, version := range []string{infra.UploadSFTPContractVersion, infra.ContainerContractVersion, infra.OldestContractVersion} {
		n.d.Contract = version
		if s := n.hello(8443, 2022).GetNodeSettings(); s == nil || s.GetBridgeMtu() != 0 {
			t.Errorf("a %s node receives %v", version, s)
		}
		unapplied(version, outdated)
		refused(version, "node_outdated", map[string]any{"bridge_mtu": 1450})
	}
	// The version of the other defaults is not enough, and a value that both
	// miss is refused as a whole.
	n.d.Contract = infra.ContainerContractVersion
	n.hello(8443, 2022)
	refused("next to another default", "node_outdated", map[string]any{"pids": 100, "bridge_mtu": 1450})
	containerView(t, set(map[string]any{"pids": 100}), with(with(containerDefaults(), "bridge_mtu", 1400.0), "pids", 100.0))
	containerView(t, set(map[string]any{"pids": 512, "bridge_mtu": 0}), containerDefaults())

	// A node that never said Hello.
	n.d = n.p.EnrollNode("new")
	refused("before the first Hello", "node_outdated", map[string]any{"bridge_mtu": 1400})
	containerView(t, set(map[string]any{"bridge_mtu": 0}), containerDefaults())
}
