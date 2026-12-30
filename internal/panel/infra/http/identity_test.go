package http_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

type identityPanel struct {
	*paneltest.Panel
	root paneltest.User
	// sudo and plain are sessions of the root admin with and without sudo mode.
	sudo, plain string
}

func newIdentityPanel(t *testing.T) *identityPanel {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	return &identityPanel{Panel: p, root: root, sudo: p.SudoLogin(root), plain: p.Login(root)}
}

func (p *identityPanel) patch(r paneltest.Request, nodeID string, body any) paneltest.Response {
	r.Method, r.Path, r.Body = http.MethodPatch, "/api/application/nodes/"+nodeID+"/identity", body
	return p.Do(r)
}

func (p *identityPanel) check(r paneltest.Request, nodeID string, body any) paneltest.Response {
	r.Method, r.Path, r.Body = http.MethodPost, "/api/application/nodes/"+nodeID+"/identity/check", body
	return p.Do(r)
}

// stored is "name|public URL" of a node.
func (p *identityPanel) stored(nodeID string) string {
	p.T.Helper()
	n, err := p.App.Infra.GetNode(context.Background(), nil, nodeID)
	if err != nil {
		p.T.Fatal(err)
	}
	return n.Name + "|" + n.PublicURL
}

func (p *identityPanel) wantStored(when, nodeID, want string) {
	p.T.Helper()
	if got := p.stored(nodeID); got != want {
		p.T.Fatalf("%s: stored %s, want %s", when, got, want)
	}
}

func (p *identityPanel) wantNode(when string, res paneltest.Response, want string) {
	p.T.Helper()
	var n openapi.Node
	if res.Status != http.StatusOK {
		p.T.Fatalf("%s: %d %s", when, res.Status, res.Body)
	}
	if res.JSON(p.T, &n); n.Name+"|"+n.PublicUrl != want {
		p.T.Fatalf("%s: answered %s|%s, want %s", when, n.Name, n.PublicUrl, want)
	}
	p.wantStored(when, n.Id, want)
}

// problemOf is "status code pointer=code …" of a refusal.
func problemOf(t *testing.T, res paneltest.Response) string {
	t.Helper()
	var p struct {
		Code   string `json:"code"`
		Errors []struct {
			Pointer string `json:"pointer"`
			Code    string `json:"code"`
		} `json:"errors"`
	}
	res.JSON(t, &p)
	out := fmt.Sprintf("%d %s", res.Status, p.Code)
	for _, e := range p.Errors {
		out += " " + e.Pointer + "=" + e.Code
	}
	return out
}

// The name and the address of a node change over the API. The name of another
// node and the address of another node that is in use are refused with the field;
// each change is recorded once with the names of the changed fields.
//
// Task: TASK-0704 AC-01
func TestUpdateNodeIdentity(t *testing.T) {
	p := newIdentityPanel(t)
	as := paneltest.Request{Cookie: p.sudo}
	id, _ := p.CreateNode("first")
	other, _ := p.CreateNode("second")
	ipv6, _ := p.CreateNode("third")
	node := activitytest.HasSubject("node", id)
	changed := func(res paneltest.Response, want string, fields ...string) {
		t.Helper()
		p.wantNode(strings.Join(fields, "+"), res, want)
		activitytest.AssertOne(t, p.Pool, genactivity.AdminNodeUpdate, node, activitytest.Actor(genactivity.UserActor, p.root.ID),
			activitytest.Props(map[string]any{"changed": fields}))
	}
	changed(p.patch(as, id, map[string]any{"name": "Alpha", "public_url": "https://NODE.example.test:8443/"}),
		"Alpha|https://node.example.test:8443", "name", "public_url")
	changed(p.patch(as, id, map[string]any{"public_url": "https://a.example.test"}), "Alpha|https://a.example.test", "public_url")
	changed(p.patch(as, id, map[string]any{"name": "Beta"}), "Beta|https://a.example.test", "name")

	p.wantNode("another node", p.patch(as, other, map[string]any{"public_url": "https://b.example.test"}), "second|https://b.example.test")
	p.wantNode("an IPv6 node", p.patch(as, ipv6, map[string]any{"public_url": "https://[2001:db8::5]:8443"}), "third|https://[2001:db8::5]:8443")
	before := activitytest.LastID(t, p.Pool)
	p.wantNode("the same values", p.patch(as, id, map[string]any{"name": "Beta", "public_url": "https://a.example.test/"}), "Beta|https://a.example.test")
	for _, c := range []struct {
		name string
		body any
		want string
	}{
		{"a taken name", map[string]any{"name": "second"}, "409 conflict /name=conflict"},
		{"an address in use", map[string]any{"public_url": "https://b.example.test"}, "409 conflict /public_url=conflict"},
		{"an address in use with the default port", map[string]any{"public_url": "https://B.example.test:443/"}, "409 conflict /public_url=conflict"},
		{"an IPv6 address in use in another spelling", map[string]any{"public_url": "https://[2001:db8:0:0::5]:8443"}, "409 conflict /public_url=conflict"},
		{"a name with an address in use", map[string]any{"name": "Gamma", "public_url": "https://b.example.test"}, "409 conflict /public_url=conflict"},
		{"a path", map[string]any{"public_url": "https://c.example.test/panel"}, "422 validation_failed /public_url=validation_failed"},
		{"plain http", map[string]any{"public_url": "http://c.example.test"}, "422 validation_failed /public_url=validation_failed"},
		{"a blank name", map[string]any{"name": "  "}, "422 validation_failed /name=validation_failed"},
		{"two wrong types", map[string]any{"name": nil, "public_url": 7}, "422 validation_failed /name=validation_failed /public_url=validation_failed"},
		{"no field", map[string]any{}, "422 validation_failed =validation_failed"},
		{"an unknown field", map[string]any{"name": "Gamma", "description": "x"}, "422 validation_failed /description=validation_failed"},
	} {
		if got := problemOf(t, p.patch(as, id, c.body)); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
		p.wantStored(c.name, id, "Beta|https://a.example.test")
	}
	activitytest.AssertNotRecorded(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.After(before))

	// The port tells two nodes behind one host name apart.
	p.wantNode("another port", p.patch(as, id, map[string]any{"public_url": "https://b.example.test:8443"}), "Beta|https://b.example.test:8443")
}

// A replacement is created at the address of the dead node while that one is
// still in the list. Both can be renamed then, and a decommissioned node keeps
// no address.
//
// Task: TASK-0704 AC-01
func TestAddressOfAReplacedNode(t *testing.T) {
	p := newIdentityPanel(t)
	as := paneltest.Request{Cookie: p.sudo}
	const address = "https://node.example.test"
	dead, _ := p.CreateNode("dead")
	p.wantNode("the first node", p.patch(as, dead, map[string]any{"public_url": address}), "dead|"+address)
	replacement, _, err := p.App.Infra.CreateNode(t.Context(), "replacement", address)
	if err != nil {
		t.Fatal(err)
	}
	p.wantNode("rename at a shared address", p.patch(as, replacement.ID, map[string]any{"name": "new", "public_url": address}), "new|"+address)

	spare, _ := p.CreateNode("spare")
	for _, id := range []string{dead, replacement.ID} {
		if got := problemOf(t, p.patch(as, spare, map[string]any{"public_url": address})); got != "409 conflict /public_url=conflict" {
			t.Fatalf("before the end of %s: %s", id, got)
		}
		if res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + id + "/decommission", Cookie: p.sudo,
			Body: map[string]any{"confirm_name": strings.Split(p.stored(id), "|")[0]}}); res.Status != http.StatusOK {
			t.Fatalf("decommission: %d %s", res.Status, res.Body)
		}
	}
	p.wantNode("the address of decommissioned nodes", p.patch(as, spare, map[string]any{"public_url": address}), "spare|"+address)
}

// An address no browser reaches is refused. A node that has one from before this
// rule loads as it is and can be renamed; only a new address has to be valid.
//
// Task: TASK-0704 AC-01
func TestAddressFromBeforeTheRule(t *testing.T) {
	p := newIdentityPanel(t)
	as := paneltest.Request{Cookie: p.sudo}
	const refused = "422 validation_failed /public_url=validation_failed"
	id, _ := p.CreateNode("old")
	for _, address := range []string{"https://node.example.test:", "https://3221225985:8443", "https://0xc0.0.2.1"} {
		if _, err := p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET name = 'old', public_url = $2 WHERE id = $1`, id, address); err != nil {
			t.Fatal(err)
		}
		p.wantNode("read", p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + id, Cookie: p.sudo}), "old|"+address)
		p.wantNode("rename", p.patch(as, id, map[string]any{"name": "new"}), "new|"+address)
		if got := problemOf(t, p.patch(as, id, map[string]any{"name": "newer", "public_url": address})); got != refused {
			t.Errorf("%s: %s", address, got)
		}
		if got := problemOf(t, p.check(as, id, map[string]any{"public_url": address})); got != refused {
			t.Errorf("check of %s: %s", address, got)
		}
		p.wantStored("refused", id, "new|"+address)
	}
	p.wantNode("a valid address", p.patch(as, id, map[string]any{"public_url": "https://192.0.2.1:8443"}), "new|https://192.0.2.1:8443")
}

// Browsers send the tokens of every user to the address, and admin.nodes.manage
// on a node gives no access to its servers. So a node manager and an application
// key change the name only, and the address and its check need a root admin's
// session in sudo mode, whatever the value is.
//
// Task: TASK-0704 AC-02
func TestAttackNodeAddressNeedsARootAdmin(t *testing.T) {
	p := newIdentityPanel(t)
	mine, _ := p.CreateNode("mine")
	other, _ := p.CreateNode("other")
	subj := authz.Subject{UserID: p.root.ID, RootAdmin: true}
	name := "Node managers"
	role, err := p.App.Roles.Create(t.Context(), subj, authz.RoleInput{Name: &name, Permissions: &[]string{"admin.nodes.manage"},
		Nodes: &authz.NodeScope{NodeIDs: []string{mine}}})
	if err != nil {
		t.Fatal(err)
	}
	manager := p.CreateUser("manager", false)
	if _, err := p.App.Roles.AssignRoles(t.Context(), subj, manager.ID, []string{role.ID}); err != nil {
		t.Fatal(err)
	}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/api-keys", Cookie: p.sudo,
		Body: map[string]any{"description": "automation", "scopes": []string{"admin.nodes.manage", "admin.nodes.read"}}})
	var created struct {
		Key string `json:"key"`
	}
	if res.JSON(t, &created); res.Status != http.StatusCreated {
		t.Fatalf("application key: %d %s", res.Status, res.Body)
	}
	managerSudo := paneltest.Request{Cookie: p.SudoLogin(manager)}
	key := paneltest.Request{Headers: map[string]string{"Authorization": "Bearer " + created.Key}}
	user := paneltest.Request{Cookie: p.SudoLogin(p.CreateUser("user", false))}
	rootPlain := paneltest.Request{Cookie: p.plain}

	stored := p.stored(mine)
	same := strings.Split(stored, "|")[1]
	for _, value := range []any{"https://evil.example.test", same, nil, 7} {
		for _, c := range []struct {
			who  string
			req  paneltest.Request
			want string
		}{
			{"a node manager in sudo mode", managerSudo, "403 root_session_required"},
			{"an application key", key, "403 root_session_required"},
			{"a root admin without sudo mode", rootPlain, "403 sudo_required"},
			{"a user", user, "403 forbidden"},
			{"nobody", paneltest.Request{}, "401 unauthorized"},
		} {
			if got := problemOf(t, p.patch(c.req, mine, map[string]any{"name": "taken over", "public_url": value})); got != c.want {
				t.Errorf("%s with %v: %s, want %s", c.who, value, got, c.want)
			}
		}
		p.wantStored("a refused address", mine, stored)
	}
	for _, c := range []struct {
		who  string
		req  paneltest.Request
		want string
	}{
		{"a node manager in sudo mode", managerSudo, "403 root_session_required"},
		{"an application key", key, "403 api_key_not_allowed"},
		{"a root admin without sudo mode", rootPlain, "403 sudo_required"},
		{"nobody", paneltest.Request{}, "401 unauthorized"},
	} {
		if got := problemOf(t, p.check(c.req, mine, map[string]any{"public_url": "https://evil.example.test"})); got != c.want {
			t.Errorf("%s checks: %s, want %s", c.who, got, c.want)
		}
	}

	// The name, and only of this node.
	p.wantNode("a node manager renames", p.patch(paneltest.Request{Cookie: p.Login(manager)}, mine, map[string]any{"name": "Mine"}), "Mine|"+same)
	p.wantNode("an application key renames", p.patch(key, mine, map[string]any{"name": "Ours"}), "Ours|"+same)
	stored = p.stored(other)
	for who, body := range map[string]any{"the name": map[string]any{"name": "Theirs"}, "the address": map[string]any{"public_url": "https://evil.example.test"}} {
		if got := problemOf(t, p.patch(managerSudo, other, body)); got != "404 not_found" {
			t.Errorf("%s of another node: %s", who, got)
		}
	}
	if got := problemOf(t, p.patch(user, mine, map[string]any{"name": "x"})); got != "403 forbidden" {
		t.Errorf("a user renames: %s", got)
	}
	p.wantStored("another node", other, stored)
}

// The check saves and records nothing, asks nothing about a node without a
// certificate, does not connect to a loopback address, and has a limit per
// account.
//
// Task: TASK-0704 AC-03
func TestCheckNodeAddressOperation(t *testing.T) {
	p := newIdentityPanel(t)
	as := paneltest.Request{Cookie: p.sudo}
	d := p.EnrollNode("node")
	d.MustHello(t)
	stored, last := p.stored(d.NodeID), activitytest.LastID(t, p.Pool)
	want := func(when, address, body string) {
		t.Helper()
		if res := p.check(as, d.NodeID, map[string]any{"public_url": address}); res.Status != http.StatusOK || strings.TrimSpace(string(res.Body)) != body {
			t.Errorf("%s: %d %s, want %s", when, res.Status, res.Body, body)
		}
	}
	want("no certificate reported", "https://node.example.test", `{"result":"unknown_key"}`)
	d.SPKI = make([]byte, infra.DataTLSSPKISize)
	d.SPKI[0] = 1
	d.MustHello(t)
	want("a loopback address", "https://127.0.0.1:8443", `{"result":"blocked"}`)
	want("a metadata address", "https://169.254.169.254", `{"result":"blocked"}`)
	want("plain http in dev mode", "http://127.0.0.1:8443", `{"result":"blocked"}`)
	for name, body := range map[string]any{"a path": map[string]any{"public_url": "https://a.example.test/x"}, "nothing": map[string]any{}, "a wrong type": map[string]any{"public_url": nil}} {
		if got := problemOf(t, p.check(as, d.NodeID, body)); got != "422 validation_failed /public_url=validation_failed" {
			t.Errorf("%s: %s", name, got)
		}
	}
	if got := problemOf(t, p.check(as, "node_01m834d12we2e8b2v8d8353hcz", map[string]any{"public_url": "https://127.0.0.1"})); got != "404 not_found" {
		t.Errorf("an unknown node: %s", got)
	}
	for range infra.AddressCheckLimit - 5 {
		want("within the limit", "https://127.0.0.1:8443", `{"result":"blocked"}`)
	}
	res := p.check(as, d.NodeID, map[string]any{"public_url": "https://127.0.0.1:8443"})
	if got := problemOf(t, res); got != "429 rate_limited" || res.Header.Get("Retry-After") == "" {
		t.Errorf("above the limit: %s, Retry-After %q", got, res.Header.Get("Retry-After"))
	}
	second := paneltest.Request{Cookie: p.SudoLogin(p.CreateUser("root2", true))}
	if res := p.check(second, d.NodeID, map[string]any{"public_url": "https://127.0.0.1:8443"}); res.Status != http.StatusOK {
		t.Errorf("another account: %d %s", res.Status, res.Body)
	}
	p.wantStored("after the checks", d.NodeID, stored)
	if now := activitytest.LastID(t, p.Pool); now != last {
		// The second root admin's sign-in is recorded, a check is not.
		activitytest.AssertNotRecorded(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.After(last))
	}
}

// New tokens for the console and the files lead to the new address, and the
// page that asks for them may connect to it.
//
// Task: TASK-0704 AC-03
func TestTokensCarryTheNewAddress(t *testing.T) {
	p := newIdentityPanel(t)
	d := p.EnrollNode("node")
	d.MustHello(t)
	owner := p.CreateUser("owner", false)
	srv, _ := p.CreateServer(p.sudo, d.NodeID, owner.ID)
	if _, err := p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline' WHERE id = $1`, srv); err != nil {
		t.Fatal(err)
	}
	cookie := p.Login(owner)
	ask := func(path string, body any) paneltest.Response {
		t.Helper()
		res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/servers/" + srv + path, Cookie: cookie, Body: body})
		if res.Status != http.StatusOK {
			t.Fatalf("%s: %d %s", path, res.Status, res.Body)
		}
		return res
	}
	p.wantNode("the change", p.patch(paneltest.Request{Cookie: p.sudo}, d.NodeID, map[string]any{"public_url": "https://moved.example.test:8443"}), "node|https://moved.example.test:8443")
	for path, body := range map[string]any{"/console-token": nil, "/files-token": map[string]string{"access": "write"}} {
		res := ask(path, body)
		if s := string(res.Body); !strings.Contains(s, "moved.example.test:8443/api/servers/"+srv) || strings.Contains(s, "127.0.0.1") {
			t.Errorf("%s does not lead to the new address only", path)
		}
		if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, " https://moved.example.test:8443 wss://moved.example.test:8443") {
			t.Errorf("%s: the page may not connect to the new address: %s", path, csp)
		}
	}
}

// An admin moves the node to another host while a new port is on its way. When
// the node refuses the port, the address keeps the host and gets the old port.
//
// Task: TASK-0704 AC-03
func TestANewHostDuringAPortChange(t *testing.T) {
	node, link := infra.SupportedContractVersions, nodelink.SupportedContractVersions
	infra.SupportedContractVersions = append([]string{infra.DaemonSettingsContractVersion}, node...)
	nodelink.SupportedContractVersions = infra.SupportedContractVersions
	t.Cleanup(func() { infra.SupportedContractVersions, nodelink.SupportedContractVersions = node, link })
	p := newIdentityPanel(t)
	as := paneltest.Request{Cookie: p.sudo}
	d := p.EnrollNode("node")
	d.Contract = infra.DaemonSettingsContractVersion
	d.SystemInfo = paneltest.System()
	d.SystemInfo.ApiPort = 8443
	p.wantNode("the start", p.patch(as, d.NodeID, map[string]any{"public_url": "https://old.example.test:8443"}), "node|https://old.example.test:8443")
	d.MustHello(t)
	if res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + d.NodeID + "/daemon-settings", Cookie: p.sudo, Body: map[string]any{"listen": ":9443"}}); res.Status != http.StatusOK {
		t.Fatalf("the port: %d %s", res.Status, res.Body)
	}
	p.wantStored("the port is on its way", d.NodeID, "node|https://old.example.test:9443")
	p.wantNode("the host", p.patch(as, d.NodeID, map[string]any{"public_url": "https://new.example.test:9443"}), "node|https://new.example.test:9443")

	var revision int64
	if err := p.Pool.QueryRow(t.Context(), `SELECT settings_revision FROM infra.nodes WHERE id = $1`, d.NodeID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if _, err := p.App.NodeLink.Process(t.Context(), d.NodeID, int64(d.Epoch), &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{ //nolint:gosec // a test epoch
		NodeRuntime: &daemonv1.NodeRuntimeReport{NodeSettingsOutcome: &daemonv1.NodeSettingsOutcome{SettingsRevision: uint64(revision), //nolint:gosec // a test revision
			Status:         daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_REJECTED,
			RejectedFields: []*daemonv1.RejectedNodeSetting{{Field: "listen", Code: string(apierrors.DaemonPortInUse)}}}}}}); err != nil {
		t.Fatal(err)
	}
	p.wantStored("the node refused the port", d.NodeID, "node|https://new.example.test:8443")
}
