package nodelink_test

import (
	"net/http"
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Node.docker_mode is what the last Hello of the node said, alone and in the
// list. A daemon below v1.13, a daemon that says nothing and a value that the
// panel does not know show nothing, and never cost the Hello. A new enrollment
// starts without a value, and a node never changes another one (S-04).
//
// Task: TASK-0725 AC-01
func TestNodeDockerMode(t *testing.T) {
	negotiateHostFacts(t)
	p := paneltest.New(t, paneltest.Options{})
	w := &factsWorld{p: p, admin: p.Login(p.CreateUser("root", true))}
	d, silent, root := p.EnrollNode("node"), p.EnrollNode("silent"), p.EnrollNode("root")
	hello := func(d *paneltest.Daemon, contract string, value daemonv1.DockerMode) {
		t.Helper()
		d.Contract, d.SystemInfo = contract, proto.CloneOf(paneltest.System())
		d.SystemInfo.DockerMode = value
		d.MustHello(t)
	}
	hello(silent, infra.HostFactsContractVersion, daemonv1.DockerMode_DOCKER_MODE_UNSPECIFIED)
	hello(root, infra.HostFactsContractVersion, daemonv1.DockerMode_DOCKER_MODE_ROOT)

	check := func(when string, want any) {
		t.Helper()
		if got := w.get(t, d.NodeID)["docker_mode"]; got != want {
			t.Errorf("%s: %v, want %v", when, got, want)
		}
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes", Cookie: w.admin})
		var list struct {
			Data []map[string]any `json:"data"`
		}
		res.JSON(t, &list)
		modes := map[string]any{d.NodeID: want, silent.NodeID: nil, root.NodeID: "root"}
		if len(list.Data) != len(modes) {
			t.Fatalf("%s: %d nodes in the list", when, len(list.Data))
		}
		for _, n := range list.Data {
			id, _ := n["id"].(string)
			if n["docker_mode"] != modes[id] {
				t.Errorf("%s: the list shows %v for %v, want %v", when, n["docker_mode"], n["name"], modes[id])
			}
		}
	}

	check("before the first Hello", nil)
	for _, step := range []struct {
		when, contract string
		value          daemonv1.DockerMode
		want           any
	}{
		{"rootless", "v1.13", daemonv1.DockerMode_DOCKER_MODE_ROOTLESS, "rootless"},
		{"changed to root", "v1.13", daemonv1.DockerMode_DOCKER_MODE_ROOT, "root"},
		{"nothing reported", "v1.13", daemonv1.DockerMode_DOCKER_MODE_UNSPECIFIED, nil},
		{"rootless again", "v1.13", daemonv1.DockerMode_DOCKER_MODE_ROOTLESS, "rootless"},
		{"unknown value", "v1.13", 99, nil},
		{"rootless a third time", "v1.13", daemonv1.DockerMode_DOCKER_MODE_ROOTLESS, "rootless"},
		{"older daemon", "v1.12", daemonv1.DockerMode_DOCKER_MODE_UNSPECIFIED, nil},
		{"older daemon with the field", "v1.12", daemonv1.DockerMode_DOCKER_MODE_ROOTLESS, nil},
		{"last", "v1.13", daemonv1.DockerMode_DOCKER_MODE_ROOTLESS, "rootless"},
	} {
		hello(d, step.contract, step.value)
		check(step.when, step.want)
	}

	p.Clock.Advance(infra.OnlineWindow + 1)
	check("offline", "rootless")
	enrollment, err := p.App.Infra.IssueEnrollmentToken(t.Context(), d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if d, _, err = p.EnrollWith(enrollment.Token); err != nil {
		t.Fatal(err)
	}
	check("after a new enrollment", nil)
}
