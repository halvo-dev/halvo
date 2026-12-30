package nodelink_test

import (
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// A node on v1.13 stops a server in host mode that holds a port the daemon needs
// and reports a port conflict. The panel cannot store this reason yet
// (TASK-0535). The state change applies, and the events behind it arrive.
//
// Task: TASK-0559 AC-02
func TestTASK0559PortConflictOfAServer(t *testing.T) {
	negotiateHostFacts(t) // v1.13
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("admin", true))
	d := p.EnrollNode("node")
	d.Contract = infra.DeleteFilesContractVersion
	d.MustHello(t)
	server, _ := p.CreateServer(admin, d.NodeID, "")
	conflict := paneltest.Event(d.Epoch, 2, server, daemonv1.ServerState_SERVER_STATE_OFFLINE)
	conflict.GetStateChanged().ExitReason = daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT.Enum()
	conflict.GetStateChanged().ExitCode = proto.Int32(137)
	s := d.Connect(t)
	defer s.Close()
	for i, step := range []struct {
		event *daemonv1.ConnectRequest
		want  string
	}{
		{paneltest.Event(d.Epoch, 1, server, running), "running"},
		{conflict, "offline"},
		{paneltest.Event(d.Epoch, 3, server, starting), "starting"},
	} {
		if err := s.Send(step.event); err != nil {
			t.Fatal(err)
		}
		if got := ack(t, s).GetSeq(); got != uint64(i+1) {
			t.Fatalf("ack %d, want %d", got, i+1)
		}
		if got := p.Server(server).RuntimeState; got != step.want {
			t.Errorf("runtime state %s after event %d, want %s", got, i+1, step.want)
		}
	}
}
