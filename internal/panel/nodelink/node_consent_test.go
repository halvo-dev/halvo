package nodelink_test

import (
	"fmt"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// What the operator of a node allows belongs to the daemon and the host that
// reported it. Nothing counts as reported before a daemon with NodeLink v1.13
// reported it, also not after the report of an older one, and nothing of the
// previous host is left after a new enrollment.
//
// Task: TASK-0535 AC-02
func TestConsentFollowsTheDaemon(t *testing.T) {
	negotiateHostFacts(t)
	p := paneltest.New(t, paneltest.Options{})
	w := &factsWorld{p: p, admin: p.Login(p.CreateUser("root", true))}
	d := p.EnrollNode("node")
	report := func() {
		t.Helper()
		m := &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_NodeRuntime{NodeRuntime: &daemonv1.NodeRuntimeReport{HostNetworkAllowed: true, DataMountTargetsAllowed: true,
			CustomNetworks: []*daemonv1.CustomNetwork{{Name: "games", Driver: daemonv1.CustomNetworkDriver_CUSTOM_NETWORK_DRIVER_BRIDGE}}}}}
		if _, err := p.App.NodeLink.Process(t.Context(), d.NodeID, epoch(d), m); err != nil {
			t.Fatal(err)
		}
	}
	const nothing, all = "<nil> <nil> <nil>", "true [map[driver:bridge gateway:<nil> ip_range:<nil> name:games subnet:<nil>]] true"
	want := func(what, want string) {
		t.Helper()
		n := w.get(t, d.NodeID)
		if got := fmt.Sprint(n["host_network_allowed"], n["custom_networks"], n["data_mount_targets_allowed"]); got != want {
			t.Errorf("%s: the node shows %s, want %s", what, got, want)
		}
	}
	stored := func(what string) {
		t.Helper()
		var n int
		if err := p.Pool.QueryRow(t.Context(), `SELECT num_nonnulls(host_network_allowed, custom_networks, data_mount_targets_allowed) FROM infra.nodes WHERE id = $1`, d.NodeID).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d values are stored (%v)", what, n, err)
		}
	}

	d.Contract = "v1.12"
	d.MustHello(t)
	report()
	stored("the report of an older daemon")
	d.Contract = infra.DeleteFilesContractVersion
	d.MustHello(t)
	want("after the upgrade", nothing)
	report()
	want("reported", all)

	d.Contract = "v1.12"
	d.MustHello(t)
	report()
	d.Contract = infra.DeleteFilesContractVersion
	d.MustHello(t)
	want("after a rollback and an upgrade", nothing)
	report()
	want("reported again", all)

	enrollment, err := p.App.Infra.IssueEnrollmentToken(t.Context(), d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if d, _, err = p.EnrollWith(enrollment.Token); err != nil {
		t.Fatal(err)
	}
	stored("a new enrollment")
	d.Contract = infra.DeleteFilesContractVersion
	d.MustHello(t)
	want("after a new enrollment", nothing)
}
