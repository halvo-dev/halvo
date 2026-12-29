package servers_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// The Docker networks of the tests: one with port allocations and one that
// gives each server an own address, of which it has four.
var (
	gamesNetwork = &daemonv1.CustomNetwork{Name: "games", Driver: daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_BRIDGE}
	lanNetwork   = &daemonv1.CustomNetwork{Name: "lan", Driver: daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_MACVLAN,
		Subnet: "10.9.0.0/24", Gateway: "10.9.0.1", IpRange: "10.9.0.8/30"}
)

// allowNetworks makes d a node with NodeLink v1.13 whose operator allows host
// networking and the networks.
func allowNetworks(t *testing.T, p *paneltest.Panel, d *paneltest.Daemon, networks ...*daemonv1.CustomNetwork) {
	t.Helper()
	d.Contract = "v1.13"
	d.MustHello(t)
	runtimeOf(t, p, d, &daemonv1.NodeRuntimeReport{HostNetworkAllowed: true, CustomNetworks: networks})
}

// newNetworkWorld is a lifecycle world whose node allows host networking, games
// and lan, has a macvlan pool and the ports 30000 to 30009.
func newNetworkWorld(t *testing.T) *lw {
	t.Helper()
	negotiateV113(t)
	w := newLW(t)
	allowNetworks(t, w.p, w.d, gamesNetwork, lanNetwork)
	setPool(t, w.p, w.admin, w.d.NodeID, pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/29"))
	w.mustAllocs("203.0.113.5", "30000-30009")
	return w
}

// network is what a server has of its network: its mode and name in the admin
// read, and in the spec the mode, the name, the own address with its gateway
// and the published ports.
func (w *lw) network(srv string) string {
	w.t.Helper()
	admin := w.adminServer(srv)
	view, _ := admin["server"].(map[string]any)
	spec := w.spec(srv)
	n := spec.GetNetwork()
	var ports []string
	for _, p := range spec.GetPorts() {
		ports = append(ports, fmt.Sprint(p.GetHostPort()))
	}
	mode := strings.ToLower(strings.TrimPrefix(n.GetMode().String(), "NETWORK_MODE_"))
	if spec.GetEgressIp() != "" {
		mode += " with egress"
	}
	return fmt.Sprintf("%v/%v %s/%s %s>%s %v", view["network_mode"], admin["network_name"], mode, n.GetNetworkName(), n.GetAddressV4(), n.GetGateway(), ports)
}

func (w *lw) wantNetwork(what, srv, want string) {
	w.t.Helper()
	if got := w.network(srv); got != want {
		w.t.Errorf("%s: the network is\n%s, want\n%s", what, got, want)
	}
}

func wantField(t *testing.T, what string, res paneltest.Response, pointer string) {
	t.Helper()
	wantStatus(t, what, res, http.StatusUnprocessableEntity, "validation_failed")
	wantPointer(t, res, pointer)
}

// defaultNetwork changes NodeSettings.default_network.
func defaultNetwork(p *paneltest.Panel, cookie, node, mode string, name any) paneltest.Response {
	d := map[string]any{"mode": mode}
	if name != nil {
		d["network_name"] = name
	}
	return patchNode(p, cookie, node, map[string]any{"default_network": d})
}

// A new server gets the mode of the request, or else the default of its node.
// It is shown in the admin read and complete in the spec: ports for bridge,
// host and a bridge network, one own address for macvlan and a network with
// addresses.
//
// Task: TASK-0535 AC-02
func TestNetworkModesOfANewServer(t *testing.T) {
	w := newNetworkWorld(t)
	ports := func(port int) map[string]any { return explicit(w.alloc("203.0.113.5", port)) }
	for _, c := range []struct {
		name    string
		def     [2]any
		body    map[string]any
		allocs  map[string]any
		network string
	}{
		{"default bridge", [2]any{"bridge", nil}, nil, ports(30000), "bridge/<nil> unspecified/ > [30000]"},
		{"host", [2]any{"bridge", nil}, map[string]any{"network_mode": "host"}, ports(30001), "host/<nil> host/ > [30001]"},
		{"host without allocations", [2]any{"bridge", nil}, map[string]any{"network_mode": "host"}, nil, "host/<nil> host/ > []"},
		{"custom with ports", [2]any{"bridge", nil}, map[string]any{"network_mode": "custom", "network_name": "games"}, ports(30002), "custom/games custom/games > [30002]"},
		{"custom with an address", [2]any{"bridge", nil}, map[string]any{"network_mode": "custom", "network_name": "lan"}, nil, "custom/lan custom/lan 10.9.0.8>10.9.0.1 []"},
		{"custom with a wanted address", [2]any{"bridge", nil}, map[string]any{"network_mode": "custom", "network_name": "lan"},
			auto("10.9.0.10", nil, nil, false, 1), "custom/lan custom/lan 10.9.0.10>10.9.0.1 []"},
		{"macvlan", [2]any{"bridge", nil}, map[string]any{"network_mode": "macvlan"}, nil, "macvlan/<nil> macvlan/ 10.77.1.0>10.77.0.1 []"},
		{"default host", [2]any{"host", nil}, nil, ports(30003), "host/<nil> host/ > [30003]"},
		{"default custom", [2]any{"custom", "lan"}, nil, nil, "custom/lan custom/lan 10.9.0.9>10.9.0.1 []"},
		{"default macvlan", [2]any{"macvlan", nil}, nil, nil, "macvlan/<nil> macvlan/ 10.77.1.1>10.77.0.1 []"},
		{"request over default", [2]any{"host", nil}, map[string]any{"network_mode": "bridge"}, ports(30004), "bridge/<nil> unspecified/ > [30004]"},
	} {
		mode, _ := c.def[0].(string)
		okStatus(t, c.name+", default", defaultNetwork(w.p, w.admin, w.d.NodeID, mode, c.def[1]), http.StatusOK)
		w.wantNetwork(c.name, w.mustCreateWith(c.allocs, c.body), c.network)
	}

	// The default is for a new server only, and an own address is all that its
	// server gets.
	lan := map[string]any{"network_mode": "custom", "network_name": "lan"}
	for name, c := range map[string]struct {
		body, allocs map[string]any
		pointer      string
	}{
		"a port for an own address":     {lan, ports(30005), "/allocations"},
		"two addresses":                 {lan, auto(nil, nil, nil, false, 2), "/allocations"},
		"a port range for an address":   {lan, auto(nil, 30000, 30009, false, 1), "/allocations"},
		"forced egress in host":         {map[string]any{"network_mode": "host", "force_outgoing_ip": true}, ports(30005), "/force_outgoing_ip"},
		"forced egress in custom":       {map[string]any{"network_mode": "custom", "network_name": "games", "force_outgoing_ip": true}, ports(30005), "/force_outgoing_ip"},
		"forced egress in host default": {map[string]any{"force_outgoing_ip": true}, ports(30005), "/force_outgoing_ip"},
		"custom without a name":         {map[string]any{"network_mode": "custom"}, nil, "/network_name"},
		"a name without custom":         {map[string]any{"network_mode": "host", "network_name": "games"}, nil, "/network_name"},
		"a name without a mode":         {map[string]any{"network_name": "games"}, nil, "/network_name"},
		"an unknown mode":               {map[string]any{"network_mode": "none"}, nil, "/network_mode"},
		"a mode in capitals":            {map[string]any{"network_mode": "Host"}, nil, "/network_mode"},
		"another container":             {map[string]any{"network_mode": "container:x"}, nil, "/network_mode"},
		"a reserved name":               {map[string]any{"network_mode": "custom", "network_name": "host"}, nil, "/network_name"},
		"a name like an option":         {map[string]any{"network_mode": "custom", "network_name": "--driver"}, nil, "/network_name"},
		"a name like a path":            {map[string]any{"network_mode": "custom", "network_name": "a/b"}, nil, "/network_name"},
	} {
		before := w.count(`SELECT count(*) FROM servers.servers`)
		res := w.createWith(c.allocs, c.body)
		wantField(t, name, res, c.pointer)
		if n := w.count(`SELECT count(*) FROM servers.servers`); n != before {
			t.Errorf("%s: a refused create stored a server", name)
		}
	}
	wantStatus(t, "an address outside the range", w.createWith(auto("10.9.0.20", nil, nil, false, 1), lan), http.StatusConflict, "allocation_unavailable")
	wantStatus(t, "forced egress in macvlan", w.createWith(auto(nil, nil, nil, false, 1), map[string]any{"network_mode": "macvlan", "force_outgoing_ip": true}),
		http.StatusUnprocessableEntity, "force_outgoing_ip_macvlan")
}

// host and custom need the consent of the node's operator, however the server
// gets the mode: without a report, with a report that does not allow it, and on
// a node that went back to an older daemon nothing is stored (S-15).
//
// Task: TASK-0535 AC-02, negative case 2
func TestNetworkModesNeedTheConsentOfTheNode(t *testing.T) {
	negotiateV113(t)
	w := newLW(t)
	w.mustAllocs("203.0.113.5", "30000-30009")
	srv := w.mustCreateWith(explicit(w.alloc("203.0.113.5", 30000)), nil)
	refused := func(what string) {
		t.Helper()
		before, servers := w.gen(srv), w.count(`SELECT count(*) FROM servers.servers`)
		for _, mode := range []map[string]any{{"network_mode": "host"}, {"network_mode": "custom", "network_name": "games"}} {
			name, _ := mode["network_mode"].(string)
			wantStatus(t, what+", create "+name, w.createWith(nil, mode), http.StatusUnprocessableEntity, "network_mode_unavailable")
			wantStatus(t, what+", change to "+name, w.patchStartup(srv, mode), http.StatusUnprocessableEntity, "network_mode_unavailable")
			wantStatus(t, what+", default "+name, defaultNetwork(w.p, w.admin, w.d.NodeID, name, mode["network_name"]), http.StatusUnprocessableEntity, "network_mode_unavailable")
		}
		if w.gen(srv) != before || w.count(`SELECT count(*) FROM servers.servers`) != servers || *w.text(`SELECT default_network_mode FROM infra.nodes WHERE id = $1`, w.d.NodeID) != "bridge" {
			t.Errorf("%s: a refusal changed something", what)
		}
	}
	refused("an older node")
	w.d.Contract = "v1.13"
	w.d.MustHello(t)
	refused("no report")
	runtimeOf(t, w.p, w.d, &daemonv1.NodeRuntimeReport{CustomNetworks: []*daemonv1.CustomNetwork{lanNetwork}})
	refused("a report without the consent")
	allowNetworks(t, w.p, w.d, gamesNetwork)
	host := w.mustCreateWith(explicit(w.alloc("203.0.113.5", 30001)), map[string]any{"network_mode": "host"})
	okStatus(t, "default", defaultNetwork(w.p, w.admin, w.d.NodeID, "custom", "games"), http.StatusOK)

	// The operator takes it back: the default is no way around it.
	runtimeOf(t, w.p, w.d, &daemonv1.NodeRuntimeReport{})
	wantStatus(t, "create with a withdrawn default", w.createWith(nil, nil), http.StatusUnprocessableEntity, "network_mode_unavailable")
	okStatus(t, "default bridge", defaultNetwork(w.p, w.admin, w.d.NodeID, "bridge", nil), http.StatusOK)
	refused("a withdrawn consent")

	// After a rollback the stored consent does not count, and the older daemon
	// would start the server without its mode.
	allowNetworks(t, w.p, w.d, gamesNetwork)
	w.d.Contract = "v1.12"
	w.d.MustHello(t)
	refused("a node that went back")
	outdatedReason(t, "start on the older node", w.do(w.admin, http.MethodPost, w.clientPath(host, "/power"), map[string]string{"action": "start"}))
	mustSwitch(t, w.p, w.admin, host, servers.NetworkBridge)
	w.start(host)
}

// Whoever creates or changes a server needs admin.servers.allocations on its
// node for the mode the server gets, whether the request names it, the node's
// default brings it or a transfer moves the server into it. Setting the default
// needs it as well (S-01).
//
// Task: TASK-0535 AC-02, negative case 2
func TestNetworkModesNeedTheirPermission(t *testing.T) {
	negotiateV113(t)
	w := newDW(t)
	a := w.node("a", 65536, []string{"eu"}, "192.0.2.1", "25565-25584")
	b := w.node("b", 16384, []string{"eu"}, "192.0.2.2", "25565-25584")
	other := &daemonv1.CustomNetwork{Name: "other", Driver: gamesNetwork.GetDriver()}
	for _, d := range []*paneltest.Daemon{a, b} {
		d.SPKI = pinA
		allowNetworks(t, w.p, d, gamesNetwork, other)
	}
	everywhere := func(perms ...string) map[string]authz.NodeScope {
		out := map[string]authz.NodeScope{}
		for _, p := range perms {
			out[p] = authz.AllNodes()
		}
		return out
	}
	scoped := func(grants map[string]authz.NodeScope, nodes ...string) map[string]authz.NodeScope {
		grants["admin.servers.allocations"] = authz.OnNodes(nodes...)
		return grants
	}
	const create, startup, transfer, read, manage = "admin.servers.create", "admin.servers.startup", "admin.servers.transfer", "admin.servers.read", "admin.nodes.manage"
	none := roleAdmin(t, w.p, w.root, "none", everywhere(create, startup, transfer, read, manage))
	onB := roleAdmin(t, w.p, w.root, "on-b", scoped(everywhere(create, startup, transfer, read, manage), b.NodeID))

	body := func(node, mode, name string) map[string]any {
		out := deployBody("modes", 512, map[string]any{"tags": []string{"eu"}})
		if node != "" {
			delete(out, "deploy")
			out["node_id"] = node
		}
		if mode != "" {
			out["network_mode"] = mode
		}
		if name != "" {
			out["network_name"] = name
		}
		return out
	}
	setDefault := func(d *paneltest.Daemon, mode string, name any) {
		t.Helper()
		okStatus(t, "default", defaultNetwork(w.p, w.admin, d.NodeID, mode, name), http.StatusOK)
	}
	server := func(node, mode, name string) string {
		t.Helper()
		res := w.create(w.admin, body(node, mode, name))
		okStatus(t, "server", res, http.StatusCreated)
		id := serverID(t, res)
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline', install_state = 'succeeded' WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	onNode := func(what string, res paneltest.Response, node string) {
		t.Helper()
		okStatus(t, what, res, http.StatusCreated)
		var c created
		if res.JSON(t, &c); c.NodeID != node {
			t.Errorf("%s: on %s, want %s", what, c.NodeID, node)
		}
	}
	forbidden := func(what string, res paneltest.Response) {
		t.Helper()
		wantStatus(t, what, res, http.StatusForbidden, "forbidden")
		for _, d := range []*paneltest.Daemon{a, b} {
			if strings.Contains(string(res.Body), d.NodeID) {
				t.Errorf("%s names a node: %s", what, res.Body)
			}
		}
	}

	for mode, name := range map[string]string{"host": "", "custom": "games"} {
		// A create that names the mode.
		forbidden("create, "+mode, w.create(none, body(a.NodeID, mode, name)))
		forbidden("create on another node, "+mode, w.create(onB, body(a.NodeID, mode, name)))
		onNode("create with the permission, "+mode, w.create(onB, body(b.NodeID, mode, name)), b.NodeID)
		forbidden("deploy, "+mode, w.create(none, body("", mode, name)))
		onNode("deploy where it is allowed, "+mode, w.create(onB, body("", mode, name)), b.NodeID)
		// A create that gets the mode from the node.
		var network any
		if name != "" {
			network = name
		}
		setDefault(a, mode, network)
		forbidden("create by default, "+mode, w.create(none, body(a.NodeID, "", "")))
		forbidden("create by default on another node, "+mode, w.create(onB, body(a.NodeID, "", "")))
		onNode("create against the default, "+mode, w.create(none, body(a.NodeID, "bridge", "")), a.NodeID)
		onNode("deploy past the default, "+mode, w.create(none, body("", "", "")), b.NodeID)
		setDefault(b, mode, network)
		forbidden("deploy by default everywhere, "+mode, w.create(none, body("", "", "")))
		onNode("deploy by default where it is allowed, "+mode, w.create(onB, body("", "", "")), b.NodeID)
		setDefault(a, "bridge", nil)
		setDefault(b, "bridge", nil)
		// A change of the server and of the default.
		change := map[string]any{"network_mode": mode}
		if name != "" {
			change["network_name"] = name
		}
		patch := func(cookie, srv string, members map[string]any) paneltest.Response {
			return w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + srv + "/startup", Cookie: cookie,
				Body: with(map[string]any{"expected_generation": configGeneration(t, w.p, srv)}, members)})
		}
		onA, onOther := server(a.NodeID, "", ""), server(b.NodeID, "", "")
		forbidden("change, "+mode, patch(none, onA, change))
		forbidden("change on another node, "+mode, patch(onB, onA, change))
		okStatus(t, "change with the permission, "+mode, patch(onB, onOther, change), http.StatusOK)
		forbidden("default, "+mode, defaultNetwork(w.p, none, a.NodeID, mode, network))
		forbidden("default of another node, "+mode, defaultNetwork(w.p, onB, a.NodeID, mode, network))
		okStatus(t, "default with the permission, "+mode, defaultNetwork(w.p, onB, b.NodeID, mode, network), http.StatusOK)
		okStatus(t, "the same default again, "+mode, defaultNetwork(w.p, none, b.NodeID, mode, network), http.StatusOK)
		if mode == "custom" {
			forbidden("another network", patch(none, onOther, map[string]any{"network_name": "other"}))
			forbidden("another default network", defaultNetwork(w.p, none, b.NodeID, "custom", "other"))
			okStatus(t, "another network with the permission", patch(onB, onOther, map[string]any{"network_name": "other"}), http.StatusOK)
		}
		// Giving the mode up needs nothing more.
		okStatus(t, "back to bridge, "+mode, patch(none, onOther, map[string]any{"network_mode": "bridge"}), http.StatusOK)
		okStatus(t, "default back to bridge, "+mode, defaultNetwork(w.p, none, b.NodeID, "bridge", nil), http.StatusOK)
		// A transfer into the mode on the target.
		moving, staying := server(a.NodeID, mode, name), server(b.NodeID, mode, name)
		move := func(cookie, srv, target string) paneltest.Response {
			return w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers/" + srv + "/transfer", Cookie: cookie,
				Body: map[string]any{"target_node_id": target, "allocations": map[string]any{"auto": autoAny()}}})
		}
		forbidden("transfer, "+mode, move(none, moving, b.NodeID))
		forbidden("transfer to another node, "+mode, move(onB, staying, a.NodeID))
		okStatus(t, "transfer with the permission on the target, "+mode, move(onB, moving, b.NodeID), http.StatusAccepted)
	}
	if n := count(t, w.p, `SELECT count(*) FROM servers.transfers`); n != 2 {
		t.Errorf("%d transfers", n)
	}
}

// The way of a server through all modes. It keeps its port allocations as long
// as its mode has ports, an own address belongs to the network it is from, and
// each change waits for the next start of an offline server.
//
// Task: TASK-0535 AC-02
func TestNetworkModeChanges(t *testing.T) {
	w := newNetworkWorld(t)
	srv := w.mustCreateWith(explicit(w.alloc("203.0.113.5", 30004), w.alloc("203.0.113.5", 30005)), nil)
	last := activitytest.LastID(t, w.p.Pool)
	custom := func(name string) map[string]any {
		return map[string]any{"network_mode": "custom", "network_name": name}
	}
	for _, c := range []struct {
		what    string
		body    map[string]any
		network string
		held    int
	}{
		{"host", map[string]any{"network_mode": "host"}, "host/<nil> host/ > [30004 30005]", 2},
		{"games", custom("games"), "custom/games custom/games > [30004 30005]", 2},
		{"another name only", map[string]any{"network_name": "lan"}, "custom/lan custom/lan 10.9.0.8>10.9.0.1 []", 1},
		{"macvlan", map[string]any{"network_mode": "macvlan"}, "macvlan/<nil> macvlan/ 10.77.1.0>10.77.0.1 []", 1},
		{"lan", custom("lan"), "custom/lan custom/lan 10.9.0.8>10.9.0.1 []", 1},
		{"games after an address", custom("games"), "custom/games custom/games > [30000]", 1},
		{"bridge", map[string]any{"network_mode": "bridge"}, "bridge/<nil> unspecified/ > [30000]", 1},
		{"lan again", custom("lan"), "custom/lan custom/lan 10.9.0.8>10.9.0.1 []", 1},
		{"host after an address", map[string]any{"network_mode": "host"}, "host/<nil> host/ > [30000]", 1},
	} {
		before, shown := w.gen(srv), w.config(srv)
		res := w.patchStartup(srv, c.body)
		okStatus(t, c.what, res, http.StatusOK)
		w.wantNetwork(c.what, srv, c.network)
		if w.gen(srv) != before+1 || w.config(srv) != shown+1 {
			t.Errorf("%s: generation %d after %d, shown %d after %d", c.what, w.gen(srv), before, w.config(srv), shown)
		}
		if n := w.count(`SELECT count(*) FROM infra.allocations WHERE server_id = $1`, srv); n != c.held {
			t.Errorf("%s: %d allocations, want %d", c.what, n, c.held)
		}
		if n := w.count(`SELECT count(*) FROM infra.allocations a WHERE kind = 'macvlan' AND NOT EXISTS (SELECT 1 FROM servers.servers s WHERE s.primary_allocation_id = a.id)`); n != 0 {
			t.Errorf("%s: %d addresses that belong to no server", c.what, n)
		}
	}
	var changed []string
	for _, e := range activitytest.Events(t, w.p.Pool, genactivity.AdminServerStartup) {
		if e.ID > last {
			changed = append(changed, fmt.Sprint(e.Properties["changed"]))
		}
	}
	if len(changed) != 9 || changed[0] != "[network_mode]" || changed[1] != "[network_mode network_name]" || changed[2] != "[network_name]" {
		t.Errorf("recorded: %v", changed)
	}

	before := w.network(srv)
	for name, c := range map[string]struct {
		body    map[string]any
		pointer string
	}{
		"custom without a name":     {map[string]any{"network_mode": "custom"}, "/network_name"},
		"a name in the mode host":   {map[string]any{"network_name": "games"}, "/network_name"},
		"a name with another mode":  {map[string]any{"network_mode": "bridge", "network_name": "games"}, "/network_name"},
		"an unknown mode":           {map[string]any{"network_mode": "none"}, "/network_mode"},
		"a mode in other spelling":  {map[string]any{"network_mode": "Host"}, "/network_mode"},
		"the network of another":    {map[string]any{"network_mode": "container:x"}, "/network_mode"},
		"a reserved name":           {custom("halvo"), "/network_name"},
		"a name that is no name":    {custom("games -v /:/host"), "/network_name"},
		"a name that is not a text": {map[string]any{"network_mode": "custom", "network_name": 5}, "/network_name"},
	} {
		wantField(t, name, w.patchStartup(srv, c.body), c.pointer)
	}
	w.runs(srv)
	wantStatus(t, "running", w.patchStartup(srv, map[string]any{"network_mode": "bridge"}), http.StatusConflict, "server_must_be_offline")
	w.offline(srv)
	if got := w.network(srv); got != before {
		t.Errorf("a refusal changed the network: %s", got)
	}

	// Forced egress exists in bridge only, in both directions.
	wantField(t, "forced egress of a host server", w.build(srv, map[string]any{"force_outgoing_ip": true}), "/force_outgoing_ip")
	okStatus(t, "bridge", w.patchStartup(srv, map[string]any{"network_mode": "bridge"}), http.StatusOK)
	okStatus(t, "forced egress", w.build(srv, map[string]any{"force_outgoing_ip": true}), http.StatusOK)
	wantField(t, "host with forced egress", w.patchStartup(srv, map[string]any{"network_mode": "host"}), "/force_outgoing_ip")
	w.wantNetwork("forced egress", srv, "bridge/<nil> unspecified with egress/ > [30000]")
}

// Two creates never get the same address, and a network without a free one
// refuses the server (S-11).
//
// Task: TASK-0535 AC-02
func TestOwnAddressRace(t *testing.T) {
	w := newNetworkWorld(t)
	results := make([]paneltest.Response, 8)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			results[i] = w.createWith(nil, map[string]any{"network_mode": "custom", "network_name": "lan"})
		})
	}
	wg.Wait()
	created := 0
	for _, res := range results {
		if res.Status == http.StatusCreated {
			created++
		} else {
			wantStatus(t, "no address left", res, http.StatusConflict, "allocation_unavailable")
		}
	}
	if n := w.count(`SELECT count(DISTINCT ip) FROM infra.allocations WHERE kind = 'macvlan' AND server_id IS NOT NULL`); created != 4 || n != 4 {
		t.Errorf("%d servers with %d addresses, want 4", created, n)
	}
}

// The network of the operator can overlap others: an address that the node, the
// panel, a port allocation or the gateway has is never given to a server, and the
// address of a server never becomes a port allocation. The node's own pool does
// not count the addresses of other networks.
//
// Task: TASK-0535 AC-02
func TestOwnAddressesStayApart(t *testing.T) {
	negotiateV113(t)
	w := newLW(t)
	network := &daemonv1.CustomNetwork{Name: "lan", Driver: daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_IPVLAN,
		Subnet: "10.9.0.0/28", Gateway: "10.9.0.1", IpRange: "10.9.0.0/29"}
	w.d.Contract = "v1.13"
	w.d.MustHello(t)
	runtimeOf(t, w.p, w.d, &daemonv1.NodeRuntimeReport{CustomNetworks: []*daemonv1.CustomNetwork{network},
		InterfaceAddresses: []*daemonv1.InterfaceAddress{{Interface: "eth0", Address: "10.9.0.2"}}})
	w.mustAllocs("10.9.0.4", "30000-30001")
	w.exec(`UPDATE infra.nodes SET public_url = 'https://10.9.0.5:8443' WHERE id = $1`, w.d.NodeID)
	w.exec(`UPDATE infra.panel_protection SET tuples = '[{"address":"10.9.0.6","port":443}]' WHERE singleton`)
	lan := map[string]any{"network_mode": "custom", "network_name": "lan"}
	var got []string
	for range 2 {
		ip, _ := macvlanAddr(t, w.p, w.mustCreateWith(nil, lan))
		got = append(got, ip)
	}
	// 0 is the subnet, 1 the gateway, 2 the node, 4 a port allocation, 5 the
	// public address of the node and 6 the panel.
	if want := []string{"10.9.0.3", "10.9.0.7"}; !slices.Equal(got, want) {
		t.Errorf("addresses %v, want %v", got, want)
	}
	wantStatus(t, "no address left", w.createWith(nil, lan), http.StatusConflict, "allocation_unavailable")
	for _, ip := range []string{"10.9.0.2", "10.9.0.4", "10.9.0.5", "10.9.0.6"} {
		wantStatus(t, "an address in use", w.createWith(auto(ip, nil, nil, false, 1), lan), http.StatusConflict, "allocation_unavailable")
	}
	wantStatus(t, "ports on the address of a server", w.nodeAllocs("10.9.0.3", "30000"), http.StatusConflict, "allocation_conflict")

	setPool(t, w.p, w.admin, w.d.NodeID, pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/29"))
	setPool(t, w.p, w.admin, w.d.NodeID, pool("10.78.0.0/16", "10.78.0.1", "10.78.1.0/29"))
	setPool(t, w.p, w.admin, w.d.NodeID, nil)
}

// The network of the operator can overlap the macvlan pool of the node. Only the
// address of a macvlan server is one of the pool: it blocks the change of the
// pool, the address of a server in the other network does not.
//
// Task: TASK-0535 AC-02
func TestPoolThatOverlapsANetwork(t *testing.T) {
	negotiateV113(t)
	w := newLW(t)
	allowNetworks(t, w.p, w.d, &daemonv1.CustomNetwork{Name: "lan", Driver: lanNetwork.GetDriver(), Subnet: "10.77.0.0/16", Gateway: "10.77.0.1", IpRange: "10.77.1.0/29"})
	setPool(t, w.p, w.admin, w.d.NodeID, pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/29"))
	w.mustAllocs("203.0.113.5", "30000") // for the switch to host
	change := func(pool any) paneltest.Response {
		return patchNode(w.p, w.admin, w.d.NodeID, map[string]any{"macvlan": map[string]any{"pool": pool}})
	}
	custom := w.mustCreateWith(nil, map[string]any{"network_mode": "custom", "network_name": "lan"})
	macvlan := w.mustCreateWith(nil, map[string]any{"network_mode": "macvlan"})
	const address = "custom/lan custom/lan 10.77.1.0>10.77.0.1 []"
	w.wantNetwork("custom", custom, address)
	w.wantNetwork("macvlan", macvlan, "macvlan/<nil> macvlan/ 10.77.1.1>10.77.0.1 []")
	wantStatus(t, "remove the pool of a macvlan server", change(nil), http.StatusConflict, "allocation_in_use")
	wantStatus(t, "a pool without its address", change(pool("10.77.0.0/16", "10.77.0.1", "10.77.1.4/30")), http.StatusConflict, "allocation_in_use")
	okStatus(t, "a pool without the address of the other", change(pool("10.77.0.0/16", "10.77.0.1", "10.77.1.1/32")), http.StatusOK)
	mustSwitch(t, w.p, w.admin, macvlan, servers.NetworkHost)
	okStatus(t, "remove the pool", change(nil), http.StatusOK)
	w.wantNetwork("custom without a pool", custom, address)
}

// The permission for the mode is decided again under the lock of the server: a
// change that was admitted before the permission was taken away stores nothing
// (S-01).
//
// Task: TASK-0535 AC-02, negative case 2
func TestNetworkModePermissionUnderTheLock(t *testing.T) {
	negotiateV113(t)
	w := newTW(t)
	allowNetworks(t, w.p, w.src, gamesNetwork)
	user, _ := adminDelegate(t, w, []string{"admin.servers.allocations", "admin.servers.read", "admin.servers.startup"}, authz.AllNodes())
	name, perms, everywhere := "startup only", []string{"admin.servers.read", "admin.servers.startup"}, authz.AllNodes()
	less, err := w.p.App.Roles.Create(t.Context(), paneltest.Subject(w.root), authz.RoleInput{Name: &name, Permissions: &perms, Nodes: &everywhere})
	if err != nil {
		t.Fatal(err)
	}
	ready, proceed := pauseAdmin(w)
	done, host := make(chan error, 1), servers.NetworkHost
	go func() {
		_, err := w.p.App.Servers.UpdateAdminStartup(authz.WithGrantCache(context.Background()), authz.Subject{UserID: user.ID}, w.srv,
			servers.AdminStartupInput{ExpectedGeneration: configGeneration(t, w.p, w.srv), NetworkMode: &host})
		done <- err
	}()
	paneltest.Wait(t, ready)
	if _, err := w.p.App.Roles.AssignRoles(t.Context(), paneltest.Subject(w.root), user.ID, []string{less.ID}); err != nil {
		t.Fatal(err)
	}
	before := adminServerSnapshot(w)
	proceed()
	if err := paneltest.Outcome(t, done); problem.CodeOf(err) != apierrors.Forbidden {
		t.Errorf("a permission that was taken away: %v, want forbidden", err)
	}
	if after := adminServerSnapshot(w); after != before {
		t.Errorf("a refusal changed the server from %s to %s", before, after)
	}
}

// A transfer with start_on_completion does not start a server in the mode host
// when its target went back to an older daemon, which would start it without
// the mode. The transfer itself ends as usual.
//
// Task: TASK-0535 AC-02, negative case 2
func TestTransferSkipsTheStartInANetworkMode(t *testing.T) {
	negotiateV113(t)
	for _, contract := range []string{"v1.13", "v1.12"} {
		w := newTW(t)
		allowNetworks(t, w.p, w.src)
		allowNetworks(t, w.p, w.dst)
		mustSwitch(t, w.p, w.admin, w.srv, servers.NetworkHost)
		res := w.start(w.srv, map[string]any{"target_node_id": w.dst.NodeID, "allocations": map[string]any{"auto": autoAny()}, "start_on_completion": true})
		wantStatus(t, "start", res, http.StatusAccepted, "")
		id := w.str(`SELECT id FROM servers.transfers WHERE server_id = $1`, w.srv)
		w.toVerified(id)
		w.advance(id)
		w.result(w.dst, w.cmd(id, "commit_command_id"), "", nil)
		w.dst.Contract = contract
		w.dst.MustHello(t)
		w.advance(id)
		w.wantState("committed", id, servers.TransferCommitted)
		want := 1
		if contract == "v1.12" {
			want = 0
		}
		if n := w.n(`SELECT count(*) FROM servers.commands WHERE server_id = $1 AND action = 'start'`, w.srv); n != want {
			t.Errorf("%d starts queued on a target with %s, want %d", n, contract, want)
		}
	}
}

// A server moves in the modes host and custom only to a node whose operator
// allows the same mode and a network with the same name and driver, and takes
// its address from the network of the target.
//
// Task: TASK-0535 AC-02, negative case 2
func TestTransferOfNetworkModes(t *testing.T) {
	negotiateV113(t)
	w := newTW(t)
	allowNetworks(t, w.p, w.src, gamesNetwork, lanNetwork)
	unavailable := func(what string) {
		t.Helper()
		wantStatus(t, what, w.start(w.srv, nil), http.StatusUnprocessableEntity, "network_mode_unavailable")
		if n := w.n(`SELECT count(*) FROM servers.transfers`) + w.n(`SELECT count(*) FROM infra.allocations WHERE node_id = $1 AND hold_state IS NOT NULL`, w.dst.NodeID); n != 0 {
			t.Errorf("%s: something is reserved", what)
		}
	}
	custom := func(name string) {
		t.Helper()
		res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/servers/" + w.srv + "/startup", Cookie: w.admin,
			Body: map[string]any{"expected_generation": configGeneration(t, w.p, w.srv), "network_mode": "custom", "network_name": name}})
		okStatus(t, "custom "+name, res, http.StatusOK)
	}
	mustSwitch(t, w.p, w.admin, w.srv, servers.NetworkHost)
	unavailable("host to an older node")
	w.dst.Contract = "v1.13"
	w.dst.MustHello(t)
	unavailable("host without a report")
	custom("lan")
	sameName := &daemonv1.CustomNetwork{Name: "lan", Driver: gamesNetwork.GetDriver()}
	allowNetworks(t, w.p, w.dst, gamesNetwork)
	unavailable("a network that the target lacks")
	allowNetworks(t, w.p, w.dst, sameName)
	unavailable("the same name with another driver")

	there := &daemonv1.CustomNetwork{Name: "lan", Driver: lanNetwork.GetDriver(), Subnet: "10.20.0.0/24", Gateway: "10.20.0.1", IpRange: "10.20.0.64/30"}
	allowNetworks(t, w.p, w.dst, there)
	wantField(t, "a port for an own address", w.start(w.srv, map[string]any{"target_node_id": w.dst.NodeID,
		"allocations": explicit(w.allocID(w.dst.NodeID, 30000))}), "/allocations")
	// Without a report the panel does not know the driver on the source.
	w.exec(`UPDATE infra.nodes SET custom_networks = '[]' WHERE id = $1`, w.src.NodeID)
	unavailable("an unknown driver on the source")
	allowNetworks(t, w.p, w.src, gamesNetwork, lanNetwork)

	stream := w.dst.Connect(t)
	id := w.mustStart()
	spec := w.deliver(stream, w.cmd(id, "prepare_command_id")).GetPrepareTransferIn().GetServerSpec()
	n := spec.GetNetwork()
	if n.GetMode() != daemonv1.NetworkMode_NETWORK_MODE_CUSTOM || n.GetNetworkName() != "lan" || n.GetAddressV4() != "10.20.0.64" || n.GetGateway() != "10.20.0.1" || len(spec.GetPorts()) != 0 {
		t.Errorf("the target gets %v with the ports %v", n, spec.GetPorts())
	}
	stream.Close()
	w.toVerified(id)
	w.advance(id)
	w.result(w.dst, w.cmd(id, "commit_command_id"), "", func(r *daemonv1.CommandResult) {
		r.CommitTransferIn = &daemonv1.CommitTransferInOutcome{Attempt: 1, Bytes: 100}
	})
	w.advance(id)
	if ip, _ := macvlanAddr(t, w.p, w.srv); ip != "10.20.0.64" || w.nodeOf(w.srv) != w.dst.NodeID || w.n(`SELECT count(*) FROM infra.allocations WHERE kind = 'macvlan'`) != 1 {
		t.Errorf("after the move: address %s on %s", ip, w.nodeOf(w.srv))
	}
}

// The admin read of a node shows what its operator allows, null as long as the
// node did not report it, the default network and the mark of a node with a
// host server. The default is checked and recorded like the other settings.
//
// Task: TASK-0535 AC-02
func TestNodeShowsItsNetworks(t *testing.T) {
	negotiateV113(t)
	w := newLW(t)
	shown := func() string {
		t.Helper()
		n := w.node()
		settings, _ := n["settings"].(map[string]any)
		return fmt.Sprint(n["host_network_allowed"], n["custom_networks"], n["data_mount_targets_allowed"], n["reduced_isolation"], settings["default_network"])
	}
	want := func(what, want string) {
		t.Helper()
		if got := shown(); got != want {
			t.Errorf("%s: the node shows\n%s, want\n%s", what, got, want)
		}
	}
	const notReported = "<nil> <nil> <nil> false map[mode:bridge]"
	want("an older node", notReported)
	w.d.Contract = "v1.13"
	w.d.MustHello(t)
	want("no report", notReported)
	runtimeOf(t, w.p, w.d, &daemonv1.NodeRuntimeReport{})
	want("nothing allowed", "false [] false false map[mode:bridge]")
	runtimeOf(t, w.p, w.d, &daemonv1.NodeRuntimeReport{HostNetworkAllowed: true, DataMountTargetsAllowed: true, CustomNetworks: []*daemonv1.CustomNetwork{gamesNetwork, lanNetwork}})
	const allowed = "true [map[driver:bridge gateway:<nil> ip_range:<nil> name:games subnet:<nil>] map[driver:macvlan gateway:10.9.0.1 ip_range:10.9.0.8/30 name:lan subnet:10.9.0.0/24]] true"
	want("allowed", allowed+" false map[mode:bridge]")
	host := w.mustCreateWith(nil, map[string]any{"network_mode": "host"})
	want("a host server", allowed+" true map[mode:bridge]")
	mustSwitch(t, w.p, w.admin, host, servers.NetworkBridge)

	last := activitytest.LastID(t, w.p.Pool)
	okStatus(t, "default custom", defaultNetwork(w.p, w.admin, w.d.NodeID, "custom", "lan"), http.StatusOK)
	okStatus(t, "the same again", defaultNetwork(w.p, w.admin, w.d.NodeID, "custom", "lan"), http.StatusOK)
	want("default custom", allowed+" false map[mode:custom network_name:lan]")
	var changed []string
	for _, e := range activitytest.Events(t, w.p.Pool, genactivity.AdminNodeUpdate) {
		if e.ID > last {
			changed = append(changed, fmt.Sprint(e.Properties["changed"]))
		}
	}
	if !slices.Equal(changed, []string{"[default_network]"}) {
		t.Errorf("recorded: %v", changed)
	}
	for name, c := range map[string]struct {
		value   any
		pointer string
	}{
		"no mode":           {map[string]any{}, "/default_network/mode"},
		"an unknown mode":   {map[string]any{"mode": "none"}, "/default_network/mode"},
		"no text":           {map[string]any{"mode": 1}, "/default_network/mode"},
		"no object":         {"host", "/default_network"},
		"custom, no name":   {map[string]any{"mode": "custom"}, "/default_network/network_name"},
		"a name for host":   {map[string]any{"mode": "host", "network_name": "lan"}, "/default_network/network_name"},
		"a reserved name":   {map[string]any{"mode": "custom", "network_name": "none"}, "/default_network/network_name"},
		"an unknown member": {map[string]any{"mode": "host", "driver": "bridge"}, "/default_network/driver"},
	} {
		wantField(t, name, patchNode(w.p, w.admin, w.d.NodeID, map[string]any{"default_network": c.value}), c.pointer)
	}
	wantStatus(t, "macvlan without a pool", defaultNetwork(w.p, w.admin, w.d.NodeID, "macvlan", nil), http.StatusConflict, "macvlan_unavailable")
	okStatus(t, "null keeps it", patchNode(w.p, w.admin, w.d.NodeID, map[string]any{"default_network": nil, "maintenance_mode": false}), http.StatusOK)
	want("after the refusals", allowed+" false map[mode:custom network_name:lan]")
	okStatus(t, "macvlan with its pool", patchNode(w.p, w.admin, w.d.NodeID, map[string]any{"default_network": map[string]any{"mode": "macvlan"},
		"macvlan": map[string]any{"pool": pool("10.77.0.0/16", "10.77.0.1", "10.77.1.0/29")}}), http.StatusOK)
	want("macvlan", allowed+" false map[mode:macvlan]")

	w.d.Contract = "v1.12"
	w.d.MustHello(t)
	want("a node that went back", "<nil> <nil> <nil> false map[mode:macvlan]")
}

// A deployment passes over a node whose operator does not allow the network,
// whose network has no free address or whose default network does not fit the
// request, and names the reason when no other node is left.
//
// Task: TASK-0535 AC-02, negative case 2
func TestDeployPassesOverANodeWithoutTheNetwork(t *testing.T) {
	negotiateV113(t)
	w := newDW(t)
	bigger := w.node("bigger", 65536, []string{"eu"}, "192.0.2.1", "25565-25569")
	allowed := w.node("allowed", 16384, []string{"eu"}, "192.0.2.2", "25565-25569")
	one := &daemonv1.CustomNetwork{Name: "lan", Driver: lanNetwork.GetDriver(), Subnet: "10.9.0.0/24", Gateway: "10.9.0.1", IpRange: "10.9.0.8/32"}
	body := func(extra map[string]any) map[string]any {
		return with(deployBody("s", 512, map[string]any{"tags": []string{"eu"}}), extra)
	}
	host, lan := map[string]any{"network_mode": "host"}, map[string]any{"network_mode": "custom", "network_name": "lan"}
	const unavailable, none = "network_mode_unavailable", "allocation_unavailable"
	w.wantNoNode(w.create(w.admin, body(host)), map[string]string{bigger.NodeID: unavailable, allowed.NodeID: unavailable})
	allowNetworks(t, w.p, allowed, one)
	for name, extra := range map[string]map[string]any{"host": host, "lan": lan} {
		res := w.create(w.admin, body(extra))
		okStatus(t, name, res, http.StatusCreated)
		var c created
		if res.JSON(t, &c); c.NodeID != allowed.NodeID {
			t.Errorf("%s: deployed to %s", name, c.NodeID)
		}
	}
	w.wantNoNode(w.create(w.admin, body(lan)), map[string]string{bigger.NodeID: unavailable, allowed.NodeID: none})
	w.wantNoNode(w.create(w.admin, body(map[string]any{"network_mode": "macvlan"})), map[string]string{bigger.NodeID: "macvlan_unavailable", allowed.NodeID: "macvlan_unavailable"})
	okStatus(t, "default host", defaultNetwork(w.p, w.admin, allowed.NodeID, "host", nil), http.StatusOK)
	res := w.create(w.admin, body(nil))
	okStatus(t, "by default", res, http.StatusCreated)
	var c created
	if res.JSON(t, &c); c.NodeID != bigger.NodeID {
		t.Errorf("by default: deployed to %s", c.NodeID)
	}
}
