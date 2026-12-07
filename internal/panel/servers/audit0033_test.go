package servers_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
)

// Audit follow-ups of TASK-0033 (F10–F13).

// withoutUnlimited is the M1 grant model without admin.servers.unlimited.
type withoutUnlimited struct{}

func (withoutUnlimited) Grants(ctx context.Context, s authz.Subject, r authz.Resource) ([]permissions.Permission, error) {
	held, err := authz.M1Grants{}.Grants(ctx, s, r)
	return slices.DeleteFunc(held, func(p permissions.Permission) bool { return p == permissions.AdminServersUnlimited }), err
}

// F10 (S-01, SPEC-0004 § 16): a resource update that re-supplies a true
// unlimited flag needs admin.servers.unlimited even when the flag does not
// change; false/false unchanged does not.
func TestAuditUnlimitedTrueStillNeedsPermission(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(262144, 8, 1), paneltest.Options{Grants: withoutUnlimited{}})
	id := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	w.exec("UPDATE servers.servers SET provisioning = 'ready' WHERE id = $1", id)
	body := func(disk, cpu bool) map[string]any {
		return map[string]any{"limits": map[string]any{"memory_mib": 1024, "cpu_percent": 100, "disk_mib": 1024,
			"unlimited": map[string]any{"disk": disk, "cpu": cpu}}}
	}
	wantStatus(t, "false/false unchanged", w.update(id, body(false, false)), http.StatusAccepted, "")
	w.exec("UPDATE servers.resource_updates SET state = 'applied' WHERE server_id = $1", id)
	for name, c := range map[string]struct{ disk, cpu bool }{"unchanged true disk": {true, false}, "unchanged true cpu": {false, true}} {
		w.exec("UPDATE servers.servers SET unlimited_disk = $2, unlimited_cpu = $3 WHERE id = $1", id, c.disk, c.cpu)
		wantStatus(t, name, w.update(id, body(c.disk, c.cpu)), http.StatusForbidden, "forbidden")
	}
}

// F13 (S-07): ResourceUpdateOutcome field sets have at most five entries
// and no duplicates.
func TestAuditUpdateOutcomeBounds(t *testing.T) {
	t.Parallel()
	all := []daemonv1.ResourceField{daemonv1.ResourceField_RESOURCE_FIELD_MEMORY, daemonv1.ResourceField_RESOURCE_FIELD_CPU,
		daemonv1.ResourceField_RESOURCE_FIELD_CPUSET, daemonv1.ResourceField_RESOURCE_FIELD_JVM, daemonv1.ResourceField_RESOURCE_FIELD_DISK}
	if err := servers.ValidateUpdateOutcome(&daemonv1.ResourceUpdateOutcome{AppliedLive: all, OnRestart: all}); err != nil {
		t.Fatalf("five distinct fields refused: %v", err)
	}
	six := append(slices.Clone(all), daemonv1.ResourceField_RESOURCE_FIELD_DISK)
	dup := []daemonv1.ResourceField{daemonv1.ResourceField_RESOURCE_FIELD_DISK, daemonv1.ResourceField_RESOURCE_FIELD_DISK}
	for name, o := range map[string]*daemonv1.ResourceUpdateOutcome{
		"six applied_live": {AppliedLive: six}, "six on_restart": {OnRestart: six},
		"duplicate applied_live": {AppliedLive: dup}, "duplicate on_restart": {OnRestart: dup},
	} {
		if servers.ValidateUpdateOutcome(o) == nil {
			t.Errorf("%s accepted", name)
		}
		// The same bound applies to a CommandResult (Connect and Hello).
		r := paneltest.ResultMsg("cmd_01m834d12we2e8b2v8d8353hcz", "")
		r.ResourceUpdate = o
		if servers.ValidateResult(r) == nil {
			t.Errorf("%s accepted in a CommandResult", name)
		}
	}
}

// F12 (SPEC-0004 AC-32: the latest outcome): an older start's outcome that
// arrives after a newer one (a late Connect result, or a Hello replaying
// finished commands newest first) changes neither the effective startup
// nor the applied container.
// AC: SPEC-0004 AC-32
func TestAuditOlderStartDoesNotReplaceLatestStartup(t *testing.T) {
	t.Parallel()
	for _, via := range []string{"connect", "hello"} {
		t.Run(via, func(t *testing.T) {
			t.Parallel()
			w := newLW(t)
			srv := w.ownedServer(nil)
			outcome := func(cmd, jar, container string) *daemonv1.CommandResult {
				r := paneltest.ResultMsg(cmd, "")
				a := running(srv, 512, 50, daemonv1.CpuMode_CPU_MODE_SHARED)
				a.ContainerId = container
				r.Start = &daemonv1.StartOutcome{EffectiveArgv: []string{"java", "-jar", jar}, Applied: a}
				return r
			}
			// The old start is accepted and lost locally; a new one runs.
			old := commandID(t, w.power(w.ownerSession, srv, "start"))
			w.accept(old)
			w.p.Clock.Advance(2*time.Minute + time.Second)
			if err := w.p.App.Servers.Sweep(context.Background()); err != nil {
				t.Fatal(err)
			}
			w.mustHello(nil)
			w.resyncSeq()
			cur := commandID(t, w.power(w.ownerSession, srv, "start"))
			w.accept(cur)
			switch via {
			case "connect":
				w.mustProcess(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: outcome(cur, "new.jar", "c-new")}})
				w.mustProcess(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: outcome(old, "old.jar", "c-old")}})
			case "hello":
				w.mustHello(func(r *daemonv1.HelloRequest) {
					r.Commands = []*daemonv1.CommandStatus{
						{CommandId: cur, Result: outcome(cur, "new.jar", "c-new")},
						{CommandId: old, Result: outcome(old, "old.jar", "c-old")},
					}
				})
			}
			s := w.server(srv)
			es, _ := s["effective_startup"].(map[string]any)
			if es == nil || es["argv"].([]any)[2] != "new.jar" {
				t.Fatalf("effective startup after an older outcome: %v", s["effective_startup"])
			}
			if _, leaked := es["command_id"]; leaked {
				t.Fatal("the ordering key is in the API")
			}
			if got := str(w.text("SELECT applied_resources->>'container_id' FROM servers.servers WHERE id = $1", srv)); got != "c-new" {
				t.Fatalf("applied container after an older outcome: %s", got)
			}
		})
	}
}

// Final review X5 (F12, D60): a newer start's outcome first arrives in a
// Hello whose start-outcome argv was cut (no effective startup stored yet);
// a later Connect result of an older start changes neither the applied
// container nor shows its argv.
func TestAuditTruncatedHelloThenOlderResult(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	outcome := func(cmd, jar, container string) *daemonv1.CommandResult {
		r := paneltest.ResultMsg(cmd, "")
		a := running(srv, 512, 50, daemonv1.CpuMode_CPU_MODE_SHARED)
		a.ContainerId = container
		r.Start = &daemonv1.StartOutcome{EffectiveArgv: []string{"java", "-jar", jar}, Applied: a}
		return r
	}
	old := commandID(t, w.power(w.ownerSession, srv, "start"))
	w.accept(old)
	w.p.Clock.Advance(2*time.Minute + time.Second)
	if err := w.p.App.Servers.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.mustHello(nil)
	w.resyncSeq()
	cur := commandID(t, w.power(w.ownerSession, srv, "start"))
	w.accept(cur)
	w.mustHello(func(r *daemonv1.HelloRequest) {
		r.Truncation = &daemonv1.HelloTruncation{StartOutcomeArgv: true}
		r.Commands = []*daemonv1.CommandStatus{{CommandId: cur, Result: outcome(cur, "new.jar", "c-new")}}
	})
	w.resyncSeq()
	if s := w.server(srv); s["effective_startup"] != nil {
		t.Fatalf("a key-only entry is shown: %v", s["effective_startup"])
	}
	w.mustProcess(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: outcome(old, "old.jar", "c-old")}})
	if s := w.server(srv); s["effective_startup"] != nil {
		t.Fatalf("an older outcome became the effective startup: %v", s["effective_startup"])
	}
	if got := str(w.text("SELECT applied_resources->>'container_id' FROM servers.servers WHERE id = $1", srv)); got != "c-new" {
		t.Fatalf("applied container after the older result: %s", got)
	}
	// The next full outcome of a newer start is shown.
	w.offline(srv)
	next := commandID(t, w.power(w.ownerSession, srv, "start"))
	w.accept(next)
	w.mustProcess(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: outcome(next, "next.jar", "c-next")}})
	if es, _ := w.server(srv)["effective_startup"].(map[string]any); es == nil || es["argv"].([]any)[2] != "next.jar" {
		t.Fatalf("a newer full outcome is not shown: %v", es)
	}
}
