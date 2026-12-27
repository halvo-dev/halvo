package servers_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

func TestConsoleDefinitiveResultSupersedesUncertain(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	admin := p.CreateUser("console-review", true)
	cookie := p.Login(admin)
	d := p.EnrollNode("console-review")
	d.MustHello(t)
	server, _ := p.CreateServer(cookie, d.NodeID, admin.ID)
	for _, definitive := range []daemonv1.ConsoleWriteState{daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN, daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN} {
		command := ids.New(ids.Command)
		if _, err := p.Pool.Exec(t.Context(), `INSERT INTO servers.commands(id,server_id,node_id,action,generation,status,expires_at,created_at,console_line) VALUES($1,$2,$3,'console',1,'pending',now()+interval '1 minute',now(),'list')`, command, server, d.NodeID); err != nil {
			t.Fatal(err)
		}
		apply := func(state daemonv1.ConsoleWriteState, code string) {
			result := paneltest.ResultMsg(command, code)
			result.Console = &daemonv1.ConsoleCommandOutcome{State: state}
			if state == daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_WRITTEN {
				result.Console.BytesWritten = 5
			}
			if err := db.InTx(t.Context(), p.Pool, func(tx pgx.Tx) error {
				_, err := p.App.Servers.ApplyResult(t.Context(), tx, d.NodeID, result)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		apply(daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN, "console_write_uncertain")
		code := ""
		wantStatus, wantState := "succeeded", "written"
		if definitive == daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_NOT_WRITTEN {
			code = "server_not_running"
			wantStatus, wantState = "failed", "not_written"
		}
		apply(definitive, code)
		// A delayed non-definitive answer must never undo definitive evidence.
		apply(daemonv1.ConsoleWriteState_CONSOLE_WRITE_STATE_UNCERTAIN, "console_write_uncertain")
		var status, state string
		if err := p.Pool.QueryRow(t.Context(), `SELECT status,console_state FROM servers.commands WHERE id=$1`, command).Scan(&status, &state); err != nil {
			t.Fatal(err)
		}
		if status != wantStatus || state != wantState {
			t.Fatalf("definitive result lost: %s/%s", status, state)
		}
	}
}

type settingsCapture struct{ command *daemonv1.Command }

func (s *settingsCapture) Send(_ context.Context, _ string, command *daemonv1.Command) error {
	s.command = command
	return nil
}

func TestUpdateResourcesCarriesCompleteNodeSettings(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(65536, 4, 1), paneltest.Options{})
	w.p.App.Databases.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}, nil
	}
	if _, err := w.p.App.Databases.SaveHost(t.Context(), paneltest.Subject(w.root), "", databases.HostInput{Name: "Update snapshot", Host: "10.0.0.20", Port: 3306, AdminUser: "root", Password: secret.New("fixture-password"), TLSMode: "required", AllowPrivate: true, NodeIDs: []string{w.d.NodeID}, ContainerAccess: []openapi.DatabaseContainerAccess{{NodeId: w.d.NodeID, Address: "10.0.0.20", Port: 3306}}}); err != nil {
		t.Fatal(err)
	}
	server := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	res := w.update(server, map[string]any{"limits": limits(2048, 200, 1024)})
	capture := &settingsCapture{}
	w.p.App.Servers.SetSender(capture)
	if _, err := w.p.App.Servers.Deliver(t.Context(), commandID(t, res)); err != nil {
		t.Fatal(err)
	}
	actual := capture.command.GetUpdateResources().GetNodeSettings()
	expected, err := w.p.App.NodeSettings.WireSnapshot(t.Context(), w.d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(actual, expected) || len(actual.GetContainerAccess()) != 1 || len(actual.GetProtectedTuples()) == 0 || actual.GetSettingsRevision() == 0 {
		t.Fatal("resource update omitted complete revisioned settings")
	}
}

func TestNodeSettingsSizeReservedForCompleteSnapshot(t *testing.T) {
	t.Parallel()
	settings := &daemonv1.NodeSettings{}
	for i := 0; i < 16; i++ {
		settings.ContainerAccess = append(settings.ContainerAccess, &daemonv1.ContainerAccess{Address: "ffff:ffff:ffff:ffff:ffff:ffff:255.255.255.255", Port: 65535})
	}
	for i := 0; i < 64; i++ {
		settings.ProtectedTuples = append(settings.ProtectedTuples, &daemonv1.ProtectedTuple{Address: "ffff:ffff:ffff:ffff:ffff:ffff:255.255.255.255", Port: 65535})
	}
	// TASK-0539: the largest daemon settings and 16 panel origins of 255 bytes.
	names := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = strings.Repeat("x", 252) + fmt.Sprintf("%03d", i)
		}
		return out
	}
	const listener = "[2001:1db8:ffff:ffff:ffff:ffff:ffff:ffff]:65535"
	var proxies []string
	for i := range 64 {
		proxies = append(proxies, fmt.Sprintf("2001:db8:ffff:ffff:ffff:ffff:ffff:ff%02x/128", i+16))
	}
	daemon := daemonsettings.Settings{Listen: new(listener), SFTPListen: new(listener), LogLevel: new("error"), LogMaxSizeMiB: new(int64(100)), LogMaxFile: new(int64(10)),
		InstallerMemoryMiB: new(int64(16384)), Timezone: new(strings.Repeat("x", 64)), CPUBurst: new(true), DiskCheckIntervalSeconds: new(int64(3600)),
		SearchSkip: new(names(32)), PullTimeoutSeconds: new(int64(86400)), PullMaxBytes: new(int64(1 << 40)), TrustedProxies: &proxies, Edge: new("cloudflare"), ExtraOrigins: new(names(16))}
	if invalid := daemon.Invalid(); !slices.Equal(invalid, []string{daemonsettings.ExtraOrigins}) { // the names are no origins, but as long as one can be
		t.Fatalf("not the largest valid settings: %v", invalid)
	}
	settings.Daemon, settings.PanelOrigins = daemon.Proto(), names(16)
	if proto.Size(settings)+128 > servers.NodeSettingsReserveBytes {
		t.Fatal("server-spec size gate cannot fit complete node settings")
	}
}

func TestUpdateResourcesRejectsSnapshotAcrossEnrollment(t *testing.T) {
	t.Parallel()
	w := newRW(t, system(65536, 4, 1), paneltest.Options{})
	server := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	res := w.update(server, map[string]any{"limits": limits(2048, 200, 1024)})
	capture := &settingsCapture{}
	w.p.App.Servers.SetSender(capture)
	source := w.p.App.Servers.NodeSettingsSnapshot
	w.p.App.Servers.NodeSettingsSnapshot = func(ctx context.Context, node string, epoch int64) (*daemonv1.NodeSettings, error) {
		// Enrollment changes after delivery captures its expected identity.
		if _, err := w.p.Pool.Exec(ctx, `UPDATE infra.nodes SET enrollment_epoch=enrollment_epoch+1 WHERE id=$1`, node); err != nil {
			return nil, err
		}
		return source(ctx, node, epoch)
	}
	if _, err := w.p.App.Servers.Deliver(t.Context(), commandID(t, res)); err == nil || capture.command != nil {
		t.Fatal("resource command included settings from a different enrollment")
	}
}
