package nodesettings_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

// setPublicURL is what an admin does on the page of the node.
func (n *daemonNode) setPublicURL(url string) {
	n.t.Helper()
	if _, err := n.p.Pool.Exec(n.t.Context(), `UPDATE infra.nodes SET public_url = $2 WHERE id = $1`, n.d.NodeID, url); err != nil {
		n.t.Fatal(err)
	}
}

// publicURL is the public URL of the node.
func (n *daemonNode) publicURL() string {
	n.t.Helper()
	var url string
	if err := n.p.Pool.QueryRow(n.t.Context(), `SELECT public_url FROM infra.nodes WHERE id = $1`, n.d.NodeID).Scan(&url); err != nil {
		n.t.Fatal(err)
	}
	return url
}

// reenroll enrolls the node again: another daemon with its own listeners.
func (n *daemonNode) reenroll() {
	n.t.Helper()
	enrollment, err := n.p.App.Infra.IssueEnrollmentToken(n.t.Context(), n.d.NodeID)
	if err != nil {
		n.t.Fatal(err)
	}
	if n.d, _, err = n.p.EnrollWith(enrollment.Token); err != nil {
		n.t.Fatal(err)
	}
	n.d.Contract = infra.DaemonSettingsContractVersion
}

// wantHistory checks that the history of the listeners does not grow.
func (n *daemonNode) wantHistory(want int) {
	n.t.Helper()
	var got int
	if err := n.p.Pool.QueryRow(n.t.Context(), `SELECT jsonb_array_length(listeners->'changes') FROM infra.node_daemon_settings WHERE node_id = $1`, n.d.NodeID).Scan(&got); err != nil || got != want {
		n.t.Errorf("%d listener changes, want %d (%v)", got, want, err)
	}
}

// A listener may get the port that the proxy in front of the node has in the
// public URL. The panel did not write that port, so it does not take it back.
//
// Task: TASK-0539 AC-02
func TestARefusedChangeKeepsTheURLOfAProxy(t *testing.T) {
	for name, refuse := range map[string]func(*daemonNode, *daemonv1.Command){
		"rejected": func(n *daemonNode, cmd *daemonv1.Command) {
			n.answer(cmd, statusRejected, "listen=daemon_port_in_use")
		},
		"rolled back": func(n *daemonNode, cmd *daemonv1.Command) {
			n.answer(cmd, statusApplied)
			n.wantAddress("applied", "|443|2022")
			n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(cmd.GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision(), statusRolledBack)})
		},
		"rejected after another change": func(n *daemonNode, _ *daemonv1.Command) {
			second := n.set(map[string]any{"listen": ":9443"})
			n.wantAddress("the second change", "|9443|2022")
			n.answer(second, statusRejected, "listen=daemon_port_in_use")
		},
	} {
		t.Run(name, func(t *testing.T) {
			n := newDaemonNode(t)
			n.setPublicURL("https://node.example.test")
			cmd := n.set(map[string]any{"listen": ":443"})
			n.wantAddress("the change", "|443|2022")
			refuse(n, cmd)
			n.wantAddress("refused", "|8443|2022")
			n.hello(8443, 2022)
			n.wantAddress("the next Hello", "|8443|2022")
		})
	}
}

// An admin who enters another URL while a change is on its way keeps it.
//
// Task: TASK-0539 AC-02
func TestARefusedChangeKeepsAURLEnteredSince(t *testing.T) {
	n := newDaemonNode(t)
	rev := n.set(map[string]any{"listen": ":9443"}).GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision()
	n.setPublicURL("https://node.example.test:7443")
	n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(rev, statusRejected, "listen=daemon_port_in_use")})
	n.wantAddress("refused", ":7443|8443|2022")
	n.answer(n.set(map[string]any{"listen": ":9444"}), statusApplied)
	n.wantAddress("another change", ":7443|9444|2022")

	// The URL now gets the port that the panel wrote last, for a forwarding.
	n.setPublicURL("https://node.example.test:9443")
	n.answer(n.set(map[string]any{"listen": ":9445"}), statusApplied)
	n.wantAddress("a forwarding", ":9443|9445|2022")
}

// An operator sets the listener on the node while a change of the panel is on
// its way. The node does not move, so it has no previous listener to serve.
//
// Task: TASK-0539 AC-02
func TestAListenerLockedBeforeTheAnswerStays(t *testing.T) {
	n := newDaemonNode(t)
	cmd := n.set(map[string]any{"listen": ":9443", "sftp_listen": ":2222"})
	n.report(&daemonv1.NodeRuntimeReport{LockedFields: []string{"listen"}})
	n.answer(cmd, statusApplied)
	if got := openListeners(n.wantStatus("the answer", openapi.NodeDaemonSettingsApplied)); !slices.Equal(got, []string{"sftp_listen=:2022"}) {
		t.Errorf("open listeners %v", got)
	}
	n.hello(8443, 2222)
	n.wantAddress("the Hello", ":8443|8443|2222")
}

// After a new enrollment the listeners are those of the new daemon, so a
// refused change leads back to them and not to the ones of the old daemon.
//
// Task: TASK-0539 AC-02
func TestARefusedChangeAfterANewEnrollment(t *testing.T) {
	for name, c := range map[string]struct {
		port    uint32 // of the new daemon
		address string
	}{
		"the same listener": {9443, ":9443|9443|2022"},
		"another listener":  {8443, ":8443|8443|2022"},
	} {
		t.Run(name, func(t *testing.T) {
			n := newDaemonNode(t)
			n.answer(n.set(map[string]any{"listen": ":9443"}), statusApplied)
			n.hello(9443, 2022)
			n.reenroll()
			n.hello(c.port, 2022)
			if v := n.get(); len(v.OpenListeners) != 0 {
				t.Errorf("open listeners of the old daemon: %v", openListeners(v))
			}
			n.attach()
			n.wantAddress("the new daemon", c.address)
			cmd := n.set(map[string]any{"listen": ":9444"})
			n.wantAddress("the change", ":9444|9444|2022")
			n.answer(cmd, statusRejected, "listen=daemon_port_in_use")
			n.wantAddress("refused", c.address)
		})
	}
}

// An operator sets the listener on the node after the panel changed it: the
// public URL goes back with the Hello, and comes again when the local value is
// gone. No answer to the settings of the panel moves it meanwhile.
//
// Task: TASK-0539 AC-02
func TestTheURLFollowsAListenerSetOnTheNode(t *testing.T) {
	n := newDaemonNode(t)
	cmd := n.set(map[string]any{"listen": ":9443"})
	rev := cmd.GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision()
	n.answer(cmd, statusApplied)
	n.hello(9443, 2022)
	n.p.Clock.Advance(11 * time.Minute)

	told := 0
	n.p.App.Infra.AddOriginsListener(func() { told++ })
	n.hello(9443, 2022)
	if told != 0 {
		t.Errorf("a Hello with the same listener changed the public URL")
	}
	n.hello(8443, 2022)
	n.wantAddress("set on the node", ":8443|8443|2022")
	if told != 1 {
		t.Errorf("the content security policy learned %d times of the public URL", told)
	}
	n.report(&daemonv1.NodeRuntimeReport{LockedFields: []string{"listen"}, NodeSettingsOutcome: outcome(rev, statusApplied)})
	n.wantAddress("locked", ":8443|8443|2022")
	if got := openListeners(n.wantStatus("locked", openapi.NodeDaemonSettingsApplied)); len(got) != 0 {
		t.Errorf("open listeners %v", got)
	}
	wantProblem(t, "a reset", n.patch(n.admin, map[string]any{"listen": nil}), http.StatusConflict, apierrors.RemoteSettingsDisabled, "listen")

	// Another change is answered while the listener is locked.
	n.answer(n.set(map[string]any{"log_level": "debug"}), statusApplied)
	n.wantAddress("another change", ":8443|8443|2022")
	if got := openListeners(n.get()); len(got) != 0 {
		t.Errorf("open listeners after another change %v", got)
	}

	n.hello(9443, 2022)
	n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(rev, statusApplied)})
	n.wantAddress("no longer set on the node", ":9443|9443|2022")
}

// A Hello brings the answers from before a restart along. Its ports are newer:
// here the operator has set the listener on the node that the change had asked
// for in vain.
//
// Task: TASK-0539 AC-02
func TestTheHelloWinsOverTheAnswersInIt(t *testing.T) {
	n := newDaemonNode(t)
	n.hello(8443, 0)
	cmd := n.set(map[string]any{"listen": ":9443"})
	result := paneltest.ResultMsg(cmd.GetCommandId(), "")
	result.NodeSettings = outcome(cmd.GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision(), statusRejected, "listen=daemon_port_in_use")
	n.d.SystemInfo.ApiPort = 9443
	if _, err := n.d.Hello(nil, []*daemonv1.CommandStatus{{CommandId: cmd.GetCommandId(), Result: result}}); err != nil {
		t.Fatal(err)
	}
	n.wantStatus("the answer", openapi.NodeDaemonSettingsRejected, "listen=daemon_port_in_use")
	n.wantAddress("the Hello", ":9443|9443|0")
}

// An operator tries several listeners on the node. Only the last one counts as
// used, beside the one the panel wants.
//
// Task: TASK-0539 AC-02
func TestListenersTriedOnTheNodeAreForgotten(t *testing.T) {
	n := newDaemonNode(t)
	n.answer(n.set(map[string]any{"listen": ":9443"}), statusApplied)
	for _, port := range []uint32{8443, 8444, 8445} {
		n.hello(port, 2022)
	}
	n.wantAddress("the last one", ":8445|8445|2022")
	n.wantHistory(2)
}

// A daemon that cannot open its listener after a restart starts with another
// one and refuses the settings it had applied.
//
// Task: TASK-0539 AC-02
func TestARestartWithAnotherListener(t *testing.T) {
	n := newDaemonNode(t)
	n.answer(n.set(map[string]any{"listen": ":9443"}), statusApplied)
	n.answer(n.set(map[string]any{"listen": ":9444"}), statusApplied)
	n.hello(8443, 2022)
	n.wantAddress("the Hello", ":8443|8443|2022")
	rejected := outcome(uint64(revision(t, n.p, n.d.NodeID)), statusRejected, "listen=daemon_port_in_use") //nolint:gosec // a test revision
	n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: rejected})
	n.wantStatus("the report", openapi.NodeDaemonSettingsRejected, "listen=daemon_port_in_use")
	n.wantAddress("the report", ":8443|8443|2022")
}

// A daemon before v1.13 ignores the settings of the panel. The public URL goes
// back to its own listener without a manual edit, the settings wait, and the
// next capable daemon brings them into force again.
//
// Task: TASK-0539 AC-02
func TestAnOlderDaemonTakesItsAddressBack(t *testing.T) {
	n := newDaemonNode(t)
	n.answer(n.set(map[string]any{"listen": ":9443", "sftp_listen": ":2222"}), statusApplied)
	n.hello(9443, 2222)
	n.p.Clock.Advance(11 * time.Minute)
	for range 3 {
		n.d.Contract = infra.UploadSFTPContractVersion
		n.hello(8443, 2022)
		n.wantAddress("older", ":8443|8443|2022")
		if v := n.wantStatus("older", openapi.NodeDaemonSettingsPending); v.Effective != nil || v.Configured.Listen == nil || *v.Configured.Listen != ":9443" {
			t.Errorf("older: %+v", v)
		}
		n.d.Contract = infra.DaemonSettingsContractVersion
		n.hello(9443, 2222)
		n.wantAddress("updated again", ":9443|9443|2222")
		n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(uint64(revision(t, n.p, n.d.NodeID)), statusApplied)}) //nolint:gosec // a test revision
		if got := openListeners(n.wantStatus("updated again", openapi.NodeDaemonSettingsApplied)); len(got) != 0 {
			t.Errorf("open listeners %v", got)
		}
	}
	n.wantHistory(2)
}

// A node whose listeners the panel never changed keeps its public URL,
// whatever its Hello says.
//
// Task: TASK-0539 AC-02
func TestTheURLOfAnotherNodeStays(t *testing.T) {
	n := newDaemonNode(t)
	n.hello(9443, 2022)
	n.wantAddress("without settings", ":8443|9443|2022")
	n.answer(n.set(map[string]any{"log_level": "debug"}), statusApplied)
	n.hello(8443, 2022)
	n.hello(9443, 2022)
	n.wantAddress("without a listener of the panel", ":8443|9443|2022")
}

// No container gets access to a port the node may use for itself: that of a
// change on its way and that of a previous listener which is still open (S-15).
//
// Task: TASK-0539 AC-01
func TestDatabaseHostsKeepOffTheListeners(t *testing.T) {
	n := newDaemonNode(t)
	admin := paneltest.Subject(n.p.CreateUser("listener-host-admin", true))
	hosts := n.p.App.Databases
	hosts.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}, nil
	}
	id := ""
	grant := func(when string, port uint16, allowed bool) {
		t.Helper()
		host, err := hosts.SaveHost(t.Context(), admin, id, databases.HostInput{Name: "listener", Host: "10.0.0.20", Port: port, AdminUser: "root", Password: secret.New("a-database-password"),
			TLSMode: "required", AllowPrivate: true, NodeIDs: []string{n.d.NodeID},
			ContainerAccess: []openapi.DatabaseContainerAccess{{NodeId: n.d.NodeID, Address: "10.0.0.20", Port: int64(port)}}})
		var p *problem.Error
		switch refused := errors.As(err, &p) && p.Code == apierrors.ContainerAccessProtected; {
		case allowed && err == nil:
			id = host.ID
		case allowed || !refused:
			t.Fatalf("%s: port %d: %v", when, port, err)
		}
	}
	grant("a free port", 3306, true)
	n.command() // the grant goes to the node, too
	rev := n.set(map[string]any{"listen": ":9443", "sftp_listen": ":2222"}).GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision()
	// The Hello of the old listeners makes them the reported ones again.
	n.hello(8443, 2022)
	for _, port := range []uint16{8443, 2022, 9443, 2222} {
		grant("on its way", port, false)
	}
	n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(rev, statusApplied)})
	n.hello(9443, 2222)
	for _, port := range []uint16{8443, 2022, 9443, 2222} {
		grant("still open", port, false)
	}
	n.p.Clock.Advance(10*time.Minute + time.Second)
	grant("closed", 8443, true)
	grant("in use", 9443, false)
}

// A loopback listener keeps the link to the panel, so the node would not go back
// from it, but no browser reaches it. It needs a proxy with its own port.
//
// Task: TASK-0539 AC-01
func TestALoopbackListenerNeedsAProxy(t *testing.T) {
	n := newDaemonNode(t)
	for _, listen := range []string{"127.0.0.1:8443", "127.8.9.1:9443", "[::1]:9443"} {
		wantProblem(t, listen, n.patch(n.admin, map[string]any{"listen": listen, "log_max_file": 7}), http.StatusUnprocessableEntity, apierrors.ValidationFailed, "listen")
	}
	if v := n.get(); v.Configured.Listen != nil || v.Configured.LogMaxFile != nil {
		t.Errorf("a refused change is stored: %+v", v.Configured)
	}
	n.wantAddress("refused", ":8443|8443|2022")
	// SFTP has no public URL: a tunnel may end on the node.
	n.answer(n.set(map[string]any{"sftp_listen": "127.0.0.1:2222"}), statusApplied)

	n.setPublicURL("https://node.example.test")
	n.answer(n.set(map[string]any{"listen": "127.0.0.1:9443"}), statusApplied)
	n.wantAddress("behind a proxy", "|9443|2222")

	// A development setup is on one machine.
	for _, host := range []string{"127.0.0.1", "localhost", "[::1]"} {
		n.setPublicURL("http://" + host + ":9443")
		n.answer(n.set(map[string]any{"listen": "127.0.0.1:9444"}), statusApplied)
		if got := n.publicURL(); got != "http://"+host+":9444" {
			t.Errorf("public URL %s", got)
		}
		n.answer(n.set(map[string]any{"listen": "127.0.0.1:9443"}), statusApplied)
	}
}

// The panel wrote the port of the public URL, and an admin then entered the one
// of a proxy. From then on the URL is the admin's, also when the proxy later
// gets the port that the panel had written.
//
// Task: TASK-0539 AC-02
func TestAProxyEnteredAfterAChangeKeepsItsPort(t *testing.T) {
	const proxy, sameAsBefore = "https://node.example.test:7443", "https://node.example.test:9443"
	t.Run("a Hello", func(t *testing.T) {
		n := newDaemonNode(t)
		n.answer(n.set(map[string]any{"listen": ":9443"}), statusApplied)
		n.hello(9443, 2022)
		n.setPublicURL(proxy)
		n.hello(8443, 2022)
		n.wantAddress("the proxy", ":7443|8443|2022")
		n.setPublicURL(sameAsBefore)
		n.hello(8443, 2022)
		n.wantAddress("the port of before", ":9443|8443|2022")
	})
	t.Run("a refusal", func(t *testing.T) {
		n := newDaemonNode(t)
		n.set(map[string]any{"listen": ":9443"})
		rev := uint64(revision(t, n.p, n.d.NodeID)) //nolint:gosec // a test revision
		n.setPublicURL(proxy)
		n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(rev, statusRejected, "listen=daemon_port_in_use")})
		n.setPublicURL(sameAsBefore)
		n.hello(8443, 2022)
		n.wantAddress("the port of before", ":9443|8443|2022")
		// Nothing waits for an answer any more, so the next change leaves it, too.
		n.answer(n.set(map[string]any{"listen": ":9444"}), statusApplied)
		n.wantAddress("the next change", ":9443|9444|2022")
	})
}

// An admin enters the URL for a listener that the node has not confirmed yet.
// The URL leads to it, so it goes along with the next change.
//
// Task: TASK-0539 AC-02
func TestAURLEnteredForAListenerOnItsWay(t *testing.T) {
	n := newDaemonNode(t)
	n.setPublicURL("https://node.example.test")
	n.set(map[string]any{"listen": ":9443"})
	n.setPublicURL("https://node.example.test:9443")
	n.answer(n.set(map[string]any{"listen": ":9444"}), statusApplied)
	n.wantAddress("the next change", ":9444|9444|2022")
	n.hello(9444, 2022)
	n.wantAddress("the Hello", ":9444|9444|2022")
}

// The node repeats its answers in every runtime report. Only the first one
// moves the address: the ports of a later Hello are newer.
//
// Task: TASK-0539 AC-02
func TestARepeatedAnswerMovesNothing(t *testing.T) {
	n := newDaemonNode(t)
	n.answer(n.set(map[string]any{"listen": ":9443"}), statusApplied)
	n.hello(8443, 2022)
	n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(uint64(revision(t, n.p, n.d.NodeID)), statusApplied)}) //nolint:gosec // a test revision
	n.wantAddress("repeated", ":8443|8443|2022")
}

// An IPv6 address keeps its brackets with and without a port.
//
// Task: TASK-0539 AC-02
func TestTheURLWithAnIPv6AddressFollows(t *testing.T) {
	n := newDaemonNode(t)
	n.setPublicURL("https://[2001:db8::5]:8443")
	for _, c := range []struct{ listen, url string }{
		{":443", "https://[2001:db8::5]"},
		{"[2001:db8::5]:9443", "https://[2001:db8::5]:9443"},
	} {
		n.answer(n.set(map[string]any{"listen": c.listen}), statusApplied)
		if got := n.publicURL(); got != c.url {
			t.Errorf("listen %s: public URL %s, want %s", c.listen, got, c.url)
		}
	}
}

// longURL is a public URL of size bytes without a port.
func longURL(size int) string {
	const label = "node-with-a-very-long-name-in-its-public-address."
	size -= len("https://")
	return "https://" + strings.Repeat(label, size/len(label)) + strings.Repeat("x", size%len(label))
}

// The column takes 255 bytes. A URL that would grow beyond them with the port
// stays: an admin learns it from the refused change, while a node that moved by
// itself must still get through with its Hello and its answers.
//
// Task: TASK-0539 AC-02
func TestAPublicURLTooLongForThePort(t *testing.T) {
	const longest = 255
	n := newDaemonNode(t)
	n.setPublicURL(longURL(longest))
	n.hello(443, 2022)
	wantProblem(t, "a change", n.patch(n.admin, map[string]any{"listen": ":8443", "log_max_file": 7}), http.StatusUnprocessableEntity, apierrors.ValidationFailed, "listen")
	if v := n.get(); v.Configured.Listen != nil || v.Configured.LogMaxFile != nil {
		t.Errorf("a refused change is stored: %+v", v.Configured)
	}
	want := func(when, url string, port int32) {
		t.Helper()
		var got int32
		if err := n.p.Pool.QueryRow(t.Context(), `SELECT api_port FROM infra.nodes WHERE id = $1`, n.d.NodeID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if n.publicURL() != url || got != port {
			t.Fatalf("%s: %s, port %d; want %s, port %d", when, n.publicURL(), got, url, port)
		}
	}
	warnings := func() int { return strings.Count(n.p.Logs.String(), "too long for the port of its listener") }

	n.setPublicURL(longURL(longest - len(":8443")))
	n.answer(n.set(map[string]any{"listen": ":8443"}), statusApplied)
	want("room for the port", longURL(longest-len(":8443"))+":8443", 8443)

	// The operator goes back on the node, and the URL grows meanwhile.
	n.hello(443, 2022)
	n.setPublicURL(longURL(longest))
	if warnings() != 0 {
		t.Error("a warning without a reason")
	}
	n.hello(8443, 2022)
	want("a Hello", longURL(longest), 8443)
	if warnings() != 1 {
		t.Errorf("%d warnings after the Hello", warnings())
	}
	// A change of something else does not suffer from it.
	n.answer(n.set(map[string]any{"sftp_listen": ":2222"}), statusApplied)
	want("a change of SFTP", longURL(longest), 8443)

	// The Hello before the change takes effect has the port that does not fit.
	n.hello(443, 2222)
	n.set(map[string]any{"listen": ":443"})
	n.hello(8443, 2222)
	n.report(&daemonv1.NodeRuntimeReport{NodeSettingsOutcome: outcome(uint64(revision(t, n.p, n.d.NodeID)), statusApplied)}) //nolint:gosec // a test revision
	want("back in line", longURL(longest), 443)
}
