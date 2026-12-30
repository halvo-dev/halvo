package nodelink_test

import (
	"net/http"
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Node.deployment is what the last Hello of the node said, alone and in the
// list. A daemon below v1.13, a daemon that says nothing and a value that the
// panel does not know show nothing, and never cost the Hello. A new enrollment
// starts without a value, and a node never changes another one (S-04).
//
// Task: TASK-0685 AC-01
func TestNodeDeployment(t *testing.T) {
	negotiateHostFacts(t)
	p := paneltest.New(t, paneltest.Options{})
	w := &factsWorld{p: p, admin: p.Login(p.CreateUser("root", true))}
	d, other := p.EnrollNode("node"), p.EnrollNode("other")
	other.Contract = infra.HostFactsContractVersion
	other.MustHello(t)

	check := func(when string, want any) {
		t.Helper()
		if got := w.get(t, d.NodeID)["deployment"]; got != want {
			t.Errorf("%s: %v, want %v", when, got, want)
		}
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes", Cookie: w.admin})
		var list struct {
			Data []map[string]any `json:"data"`
		}
		res.JSON(t, &list)
		if len(list.Data) != 2 {
			t.Fatalf("%s: %d nodes in the list", when, len(list.Data))
		}
		for _, n := range list.Data {
			switch {
			case n["id"] == d.NodeID && n["deployment"] != want:
				t.Errorf("%s: the list shows %v, want %v", when, n["deployment"], want)
			case n["id"] == other.NodeID && n["deployment"] != nil:
				t.Errorf("%s: the other node shows %v", when, n["deployment"])
			}
		}
	}
	hello := func(contract string, value daemonv1.DaemonDeployment) {
		t.Helper()
		d.Contract, d.SystemInfo = contract, proto.CloneOf(paneltest.System())
		d.SystemInfo.Deployment = value
		d.MustHello(t)
	}

	check("before the first Hello", nil)
	for _, step := range []struct {
		when, contract string
		value          daemonv1.DaemonDeployment
		want           any
	}{
		{"image", "v1.13", daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_IMAGE, "image"},
		{"changed to the service", "v1.13", daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_NATIVE, "native"},
		{"nothing reported", "v1.13", daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_UNSPECIFIED, nil},
		{"image again", "v1.13", daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_IMAGE, "image"},
		{"unknown value", "v1.13", 99, nil},
		{"image a third time", "v1.13", daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_IMAGE, "image"},
		{"older daemon", "v1.12", daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_UNSPECIFIED, nil},
		{"older daemon with the field", "v1.12", daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_IMAGE, nil},
		{"last", "v1.13", daemonv1.DaemonDeployment_DAEMON_DEPLOYMENT_IMAGE, "image"},
	} {
		hello(step.contract, step.value)
		check(step.when, step.want)
	}

	p.Clock.Advance(infra.OnlineWindow + 1)
	check("offline", "image")
	enrollment, err := p.App.Infra.IssueEnrollmentToken(t.Context(), d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if d, _, err = p.EnrollWith(enrollment.Token); err != nil {
		t.Fatal(err)
	}
	check("after a new enrollment", nil)
}
