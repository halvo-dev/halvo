package nodesettings_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

var pullFields = []string{"pull_private_allowlist", "pull_plain_http", "pull_max_redirects"}

type target = map[string]any

// pullText is "host ports, …|mode|redirects" of the API view.
func pullText(t *testing.T, res paneltest.Response) (string, []openapi.UnappliedNodeSetting) {
	t.Helper()
	var node openapi.Node
	if res.Status != http.StatusOK {
		t.Fatalf("node: %d %s", res.Status, res.Body)
	}
	res.JSON(t, &node)
	s := node.Settings
	if s == nil || s.PullPrivateAllowlist == nil || s.PullPlainHttp == nil || s.PullMaxRedirects == nil {
		t.Fatalf("node without the pull settings: %s", res.Body)
	}
	entries := []string{}
	for _, e := range *s.PullPrivateAllowlist {
		entries = append(entries, fmt.Sprint(e.Host, " ", e.Ports))
	}
	var unapplied []openapi.UnappliedNodeSetting
	if s.UnappliedFields != nil {
		unapplied = *s.UnappliedFields
	}
	return fmt.Sprintf("%s|%s|%d", strings.Join(entries, ", "), *s.PullPlainHttp, *s.PullMaxRedirects), unapplied
}

// wirePull is the same of a snapshot for the node; "-" is a value that is not
// sent, so the daemon uses its default.
func wirePull(s *daemonv1.NodeSettings) string {
	entries := []string{}
	for _, e := range s.GetPullPrivateAllowlist() {
		entries = append(entries, fmt.Sprint(e.GetHost(), " ", e.GetPorts()))
	}
	redirects := "-"
	if s != nil && s.PullMaxRedirects != nil {
		redirects = fmt.Sprint(s.GetPullMaxRedirects())
	}
	return fmt.Sprintf("%s|%s|%s", strings.Join(entries, ", "), strings.TrimPrefix(s.GetPullPlainHttp().String(), "PULL_PLAIN_HTTP_"), redirects)
}

// The three settings are stored, shown and pushed. Null keeps a value, an empty
// list removes every entry, and an unchanged value costs no revision. The
// activity log names the changed fields and none of the addresses, which would
// leave the panel through a webhook.
//
// Task: TASK-0692 AC-01 (SPEC-0014 D78)
func TestPullSettingsUpdateAndDelivery(t *testing.T) {
	p, admin, d, hello := exportNode(t)
	registry, ok := p.App.Registry.(*nodelink.MemRegistry)
	if !ok {
		t.Fatal("unexpected registry")
	}
	if got := wirePull(hello(infra.PullSettingsContractVersion, false)); got != "|UNSPECIFIED|-" {
		t.Fatalf("a new node has overrides: %s", got)
	}
	conn := registry.Attach(d.NodeID, 1)
	defer registry.Detach(conn)
	check := func(when string, res paneltest.Response, want string) {
		t.Helper()
		if got, unapplied := pullText(t, res); got != want || len(unapplied) != 0 {
			t.Fatalf("%s: %s, unapplied %v; want %s", when, got, unapplied, want)
		}
	}
	patch := func(fields map[string]any) paneltest.Response { return uploadSFTPPatch(p, d.NodeID, admin, fields) }
	check("defaults", getNode(p, d.NodeID, admin), "|off|5")
	before := revision(t, p, d.NodeID)

	const entries = "10.20.0.0/16 [80 443], mirror.lan.example [8443], fd12:3456:789a::/48 [443]"
	check("stored", patch(map[string]any{"pull_plain_http": "private", "pull_max_redirects": 0, "pull_private_allowlist": []target{
		{"host": "10.20.0.0/16", "ports": []int{443, 80, 443}},
		{"host": "Mirror.LAN.example", "ports": []int{8443}},
		{"host": "FD12:3456:789a::/48", "ports": []int{443}},
	}}), entries+"|private|0")
	rev := revision(t, p, d.NodeID)
	if rev <= before {
		t.Fatalf("settings revision %d → %d", before, rev)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.HasSubject("node", d.NodeID), activitytest.Props(map[string]any{"changed": pullFields}))
	select {
	case cmd := <-conn.Out():
		if got := wirePull(cmd.GetApplyNodeSettings().GetNodeSettings()); got != entries+"|PRIVATE|0" {
			t.Fatalf("push: %s", got)
		}
	default:
		t.Fatal("no ApplyNodeSettings push")
	}

	check("null and unchanged", patch(map[string]any{"pull_plain_http": nil, "pull_max_redirects": 0, "pull_private_allowlist": []target{
		{"host": "10.20.0.0/16", "ports": []int{80, 443}},
		{"host": "mirror.lan.example", "ports": []int{8443}},
		{"host": "fd12:3456:789a::/48", "ports": []int{443}},
	}}), entries+"|private|0")
	if got := revision(t, p, d.NodeID); got != rev {
		t.Fatalf("null and unchanged values changed the revision to %d", got)
	}
	last := activitytest.LastID(t, p.Pool)
	check("one field", patch(map[string]any{"pull_plain_http": "all"}), entries+"|all|0")
	activitytest.AssertOne(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.After(last), activitytest.Props(map[string]any{"changed": []string{"pull_plain_http"}}))
	if got := wirePull(hello(infra.PullSettingsContractVersion, false)); got != entries+"|ALL|0" {
		t.Fatalf("hello: %s", got)
	}
	check("empty list", patch(map[string]any{"pull_private_allowlist": []target{}}), "|all|0")
	check("defaults again", patch(map[string]any{"pull_plain_http": "off", "pull_max_redirects": 5}), "|off|5")
	if got := wirePull(hello(infra.PullSettingsContractVersion, false)); got != "|UNSPECIFIED|-" {
		t.Fatalf("hello after the reset: %s", got)
	}
}

// A refused entry is named with its part, and the detail says why; the entries
// next to it are not named. Nothing of the request is stored.
//
// AC: SPEC-0014 AC-14
// Task: TASK-0692 AC-01 (SPEC-0014 D78, AC-14)
func TestPullSettingsRefusals(t *testing.T) {
	p, admin, d, hello := exportNode(t)
	hello(infra.PullSettingsContractVersion, false)
	many := func(n int) []any {
		list := make([]any, 0, n)
		for i := range n {
			list = append(list, target{"host": fmt.Sprintf("10.0.0.%d", i+1), "ports": []int{443}})
		}
		return list
	}
	ports := func(n int) []int {
		list := make([]int, 0, n)
		for i := range n {
			list = append(list, i+1)
		}
		return list
	}
	const (
		hostPart  = "/pull_private_allowlist/1/host"
		portsPart = "/pull_private_allowlist/1/ports"
		public    = "only private addresses need an entry"
		malformed = "the host is an address, a prefix or a DNS name without a wildcard"
	)
	type refusal struct {
		field    string
		value    any
		pointers []string
		detail   string
	}
	var cases []refusal
	second := func(entry any, detail string, pointers ...string) { // next to a valid entry
		cases = append(cases, refusal{"pull_private_allowlist", []any{target{"host": "192.168.1.5", "ports": []int{80}}, entry}, pointers, detail})
	}
	for host, reason := range map[string]string{
		"203.0.113.7":                  public,
		"8.8.8.8":                      public,
		"127.0.0.1":                    public,
		"169.254.169.254":              public,
		"224.0.0.1":                    public,
		"0.0.0.0":                      public,
		"240.0.0.1":                    public,
		"::1":                          public,
		"fe80::1":                      public,
		"2001:db8::1":                  public,
		"fd00:ec2::254":                "this address is never a target",
		"100.100.100.200":              "this address is never a target",
		"10.0.0.0/7":                   "the prefix",
		"10.1.2.3/16":                  "the prefix has bits set after its length",
		"fd00::/40":                    "the prefix is too short",
		"::ffff:10.0.0.1":              "a zone or an IPv4-mapped address",
		"*.lan.example":                malformed,
		"http://mirror.lan.example":    malformed,
		"mirror.lan.example:443":       malformed,
		"":                             malformed,
		strings.Repeat("a", 64) + ".b": malformed,
	} {
		second(target{"host": host, "ports": []int{443}}, hostPart+": "+reason, hostPart)
	}
	for _, list := range [][]int{{}, ports(17)} {
		second(target{"host": "10.0.0.1", "ports": list}, portsPart+": it needs 1 to 16 ports", portsPart)
	}
	for _, port := range []int{0, 65536} {
		second(target{"host": "10.0.0.1", "ports": []int{443, port}}, portsPart+": a port is 1 to 65535", portsPart)
	}
	second(target{"host": "8.8.8.8", "ports": []int{}}, portsPart+": it needs 1 to 16 ports", hostPart, portsPart)
	second(target{"host": "10.0.0.1"}, "", portsPart)
	second(target{"host": "10.0.0.1", "ports": 443}, "", portsPart)
	second(target{"host": "10.0.0.1", "ports": []any{"443"}}, "", portsPart)
	second(target{"host": "10.0.0.1", "ports": []any{-1}}, "", portsPart)
	second(target{"host": "10.0.0.1", "ports": []any{443.5}}, "", portsPart)
	second(target{"host": 10, "ports": []int{443}}, "", hostPart)
	second(target{"ports": []int{443}}, "", hostPart)
	second(target{"host": "10.0.0.1", "ports": []int{443}, "note": "x"}, "", "/pull_private_allowlist/1/note")
	second("10.0.0.1", "", "/pull_private_allowlist/1")
	cases = append(cases,
		refusal{"pull_private_allowlist", many(33), []string{"/pull_private_allowlist"}, "at most 32 entries"},
		refusal{"pull_private_allowlist", "10.0.0.1", []string{"/pull_private_allowlist"}, ""},
		refusal{"pull_plain_http", "always", []string{"/pull_plain_http"}, ""},
		refusal{"pull_plain_http", true, []string{"/pull_plain_http"}, ""},
		refusal{"pull_max_redirects", 11, []string{"/pull_max_redirects"}, ""},
		refusal{"pull_max_redirects", -1, []string{"/pull_max_redirects"}, ""},
		refusal{"pull_max_redirects", "5", []string{"/pull_max_redirects"}, ""},
	)
	before := revision(t, p, d.NodeID)
	for _, c := range cases {
		res := uploadSFTPPatch(p, d.NodeID, admin, map[string]any{c.field: c.value, "disk_overallocation_percent": 100})
		var body struct {
			Code   apierrors.Code
			Detail string
			Errors []struct{ Pointer string }
		}
		if res.Status == http.StatusUnprocessableEntity {
			res.JSON(t, &body)
		}
		pointers := []string{}
		for _, e := range body.Errors {
			pointers = append(pointers, e.Pointer)
		}
		if body.Code != apierrors.ValidationFailed || !slices.Equal(pointers, c.pointers) || !strings.Contains(body.Detail, c.detail) || c.detail == "" && body.Detail != "" {
			t.Errorf("%s %v: %d %s; want %v, detail %q", c.field, c.value, res.Status, res.Body, c.pointers, c.detail)
		}
	}
	if got := revision(t, p, d.NodeID); got != before {
		t.Errorf("a refused request changed the revision to %d", got)
	}
	if got, _ := pullText(t, getNode(p, d.NodeID, admin)); got != "|off|5" {
		t.Errorf("a refused request stored %s", got)
	}
	// The bounds themselves are allowed.
	list := many(32)
	list[31] = target{"host": "10.0.0.0/8", "ports": ports(16)}
	if res := uploadSFTPPatch(p, d.NodeID, admin, map[string]any{"pull_private_allowlist": list, "pull_max_redirects": 10}); res.Status != http.StatusOK {
		t.Errorf("32 entries: %d %s", res.Status, res.Body)
	}
}

// Only the permission for the settings of this node changes what its pulls may
// reach: neither a user without a role, nor a role that reads the node, nor one
// that manages another node.
//
// Task: TASK-0692 AC-01 (S-01, S-15)
func TestPullSettingsNeedTheNodePermission(t *testing.T) {
	p, admin, d, hello := exportNode(t)
	hello(infra.PullSettingsContractVersion, false)
	other := p.EnrollNode("other")
	root := authz.Subject{UserID: p.CreateUser("root", true).ID, RootAdmin: true}
	member := func(name, nodeID string, keys ...string) string {
		scope := authz.OnNodes(nodeID)
		role, err := p.App.Roles.Create(t.Context(), root, authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &scope})
		if err != nil {
			t.Fatal(err)
		}
		user := p.CreateUser(name, false)
		if _, err := p.App.Roles.AssignRoles(t.Context(), root, user.ID, []string{role.ID}); err != nil {
			t.Fatal(err)
		}
		return p.Login(user)
	}
	read, manage := string(permissions.AdminNodesRead), string(permissions.AdminNodesManage)
	patches := []map[string]any{
		{"pull_private_allowlist": []target{{"host": "10.0.0.1", "ports": []int{443}}}},
		{"pull_plain_http": "all"},
		{"pull_max_redirects": 10},
	}
	before := revision(t, p, d.NodeID)
	for _, c := range []struct {
		who, cookie string
		status      int
	}{
		{"user", p.Login(p.CreateUser("pull-user", false)), http.StatusForbidden},
		{"reader", member("reader", d.NodeID, read), http.StatusForbidden},
		{"manager of another node", member("elsewhere", other.NodeID, read, manage), http.StatusNotFound},
	} {
		for _, patch := range patches {
			if res := uploadSFTPPatch(p, d.NodeID, c.cookie, patch); res.Status != c.status {
				t.Errorf("%s, %v: %d %s, want %d", c.who, patch, res.Status, res.Body, c.status)
			}
		}
	}
	if got := revision(t, p, d.NodeID); got != before {
		t.Errorf("a refused request changed the revision to %d", got)
	}
	manager := member("manager", d.NodeID, read, manage)
	for _, patch := range patches {
		if res := uploadSFTPPatch(p, d.NodeID, manager, patch); res.Status != http.StatusOK {
			t.Errorf("manager, %v: %d %s", patch, res.Status, res.Body)
		}
	}
	if got, _ := pullText(t, getNode(p, d.NodeID, admin)); got != "10.0.0.1 [443]|all|10" {
		t.Errorf("stored %s", got)
	}
}

// A node below v1.13 gets none of the values, and the panel names them as not
// applied, with the reason. It takes no new value for such a node except the
// default, also when the node says that it cannot apply one.
//
// Task: TASK-0692 AC-03
func TestPullSettingsOfAnOlderNode(t *testing.T) {
	p, admin, d, hello := exportNode(t)
	patches := map[string]any{"pull_private_allowlist": []target{{"host": "10.0.0.1", "ports": []int{443}}}, "pull_plain_http": "private", "pull_max_redirects": 4}
	refused := func(when, reason string, fields ...string) {
		t.Helper()
		before := revision(t, p, d.NodeID)
		for _, field := range fields {
			res := uploadSFTPPatch(p, d.NodeID, admin, map[string]any{field: patches[field], "disk_overallocation_percent": 100})
			var body struct{ Reason string }
			if res.Status == http.StatusServiceUnavailable {
				res.JSON(t, &body)
			}
			if body.Reason != reason {
				t.Errorf("%s, %s: %d %s, want 503 %s", when, field, res.Status, res.Body, reason)
			}
		}
		if got := revision(t, p, d.NodeID); got != before {
			t.Errorf("%s: a refused request changed the revision to %d", when, got)
		}
	}
	refused("before the first Hello", "node_outdated", pullFields...)
	hello(infra.UploadSFTPContractVersion, false)
	refused("v1.12", "node_outdated", pullFields...)
	if res := uploadSFTPPatch(p, d.NodeID, admin, map[string]any{"pull_private_allowlist": []target{}, "pull_plain_http": "off", "pull_max_redirects": 5}); res.Status != http.StatusOK {
		t.Errorf("the defaults need no support: %d %s", res.Status, res.Body)
	}

	hello(infra.PullSettingsContractVersion, false)
	if res := uploadSFTPPatch(p, d.NodeID, admin, patches); res.Status != http.StatusOK {
		t.Fatalf("v1.13: %d %s", res.Status, res.Body)
	}
	const stored = "10.0.0.1 [443]|private|4"
	for contract, sent := range map[string]string{
		infra.OldestContractVersion:       "|UNSPECIFIED|-",
		infra.ContainerContractVersion:    "|UNSPECIFIED|-",
		infra.UploadSFTPContractVersion:   "|UNSPECIFIED|-",
		infra.PullSettingsContractVersion: "10.0.0.1 [443]|PRIVATE|4",
	} {
		if got := wirePull(hello(contract, false)); got != sent {
			t.Errorf("%s gets %s, want %s", contract, got, sent)
		}
		var want []openapi.UnappliedNodeSetting
		if contract != infra.PullSettingsContractVersion {
			for _, field := range pullFields {
				want = append(want, openapi.UnappliedNodeSetting{Field: openapi.UnappliedNodeSettingField(field), Reason: openapi.UnappliedNodeOutdated})
			}
		}
		if got, unapplied := pullText(t, getNode(p, d.NodeID, admin)); got != stored || !slices.Equal(unapplied, want) {
			t.Errorf("%s: %s, unapplied %v; want %v", contract, got, unapplied, want)
		}
	}

	// A v1.13 node that reports one of them as unsupported.
	hello(infra.PullSettingsContractVersion, false)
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
	registry.SetUnsupportedNodeSettings(conn, node.HelloSession, []string{"pull_plain_http"})
	want := []openapi.UnappliedNodeSetting{{Field: openapi.UnappliedPullPlainHttp, Reason: openapi.UnappliedFeatureUnavailable}}
	if _, unapplied := pullText(t, getNode(p, d.NodeID, admin)); !slices.Equal(unapplied, want) {
		t.Errorf("unapplied %v, want %v", unapplied, want)
	}
	refused("unsupported", "feature_unavailable", "pull_plain_http")
}

// A value that a flag of the node sets is locked: a change of it is refused and
// nothing of the update is stored, with and without --no-remote-settings.
//
// Task: TASK-0692 AC-01, AC-02 (SPEC-0014 D59, D78)
func TestLockedPullSettingsAreRefused(t *testing.T) {
	all := map[string]any{"pull_private_allowlist": []target{{"host": "10.0.0.1", "ports": []int{443}}}, "pull_plain_http": "private", "pull_max_redirects": 4}
	for name, c := range map[string]struct {
		disabled bool
		locked   []string
	}{
		"one flag":           {false, []string{"pull_private_allowlist"}},
		"no remote settings": {true, pullFields},
	} {
		t.Run(name, func(t *testing.T) {
			n := newDaemonNode(t)
			n.report(&daemonv1.NodeRuntimeReport{RemoteSettingsDisabled: c.disabled, LockedFields: c.locked})
			before := revision(t, n.p, n.d.NodeID)
			wantProblem(t, "locked", uploadSFTPPatch(n.p, n.d.NodeID, n.admin, all), http.StatusConflict, apierrors.RemoteSettingsDisabled, c.locked...)
			if got := revision(t, n.p, n.d.NodeID); got != before {
				t.Errorf("a refused change raised the revision %d → %d", before, got)
			}
			if got, _ := pullText(t, getNode(n.p, n.d.NodeID, n.admin)); got != "|off|5" {
				t.Errorf("a refused change stored %s", got)
			}
			n.report(&daemonv1.NodeRuntimeReport{}) // the operator removes the flags
			if got, _ := pullText(t, uploadSFTPPatch(n.p, n.d.NodeID, n.admin, all)); got != "10.0.0.1 [443]|private|4" {
				t.Errorf("stored %s", got)
			}
		})
	}
}

// The activity log names at most 20 fields of an update. The pull settings are
// always among them.
//
// Task: TASK-0692 AC-01 (S-15)
func TestPullSettingsAreRecordedAmongManyChanges(t *testing.T) {
	p, admin, d, hello := exportNode(t)
	hello(infra.PullSettingsContractVersion, true)
	res := uploadSFTPPatch(p, d.NodeID, admin, map[string]any{
		"disk_overallocation_percent": 7, "memory_overallocation_percent": 7, "memory_reserve_mib": 1025,
		"backup_upload_limit_kib": 7, "backup_download_limit_kib": 7, "backup_local_max_bytes": 1 << 31,
		"sftp_read_only": true, "maintenance_mode": true, "tags": []string{"eu"},
		"auto_allocation":  map[string]any{"enabled": true, "port_start": 30000, "port_end": 30010},
		"upload_limit_mib": 7, "sftp_max_sessions_per_user_server": 7, "sftp_max_authenticating_connections_per_ip": 7, "sftp_key_only": true,
		"tmpfs_size_mib": 7, "tmpfs_exec": true, "pids": 100, "chown_on_start": true, "console_lines_per_second": 7, "console_backlog_lines": 7,
		"backup_export_max_bytes": 7, "backup_archive_digest": "after_backup",
		"pull_private_allowlist": []target{{"host": "10.0.0.1", "ports": []int{443}}}, "pull_plain_http": "all", "pull_max_redirects": 1,
	})
	if res.Status != http.StatusOK {
		t.Fatalf("update: %d %s", res.Status, res.Body)
	}
	changed, ok := activitytest.AssertOne(t, p.Pool, genactivity.AdminNodeUpdate).Properties["changed"].([]any)
	if !ok || len(changed) != 20 {
		t.Fatalf("changed: %v", changed)
	}
	for _, field := range pullFields {
		if !slices.Contains(changed, any(field)) {
			t.Errorf("%s is not named in %v", field, changed)
		}
	}
}
