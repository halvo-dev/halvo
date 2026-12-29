package nodesettings_test

import (
	"context"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
)

// The daemon settings and the settings of a node change together or not at all.
//
// Task: TASK-0529
func TestDaemonSettingsTogetherWithTheSettings(t *testing.T) {
	n := newDaemonNode(t)
	admin := paneltest.Subject(n.p.CreateUser("both-settings", true))
	stored := func() (out string) {
		t.Helper()
		if err := n.p.Pool.QueryRow(t.Context(), `SELECT jsonb_build_array(to_jsonb(n), (SELECT to_jsonb(d) FROM infra.node_daemon_settings d WHERE d.node_id = n.id),
 (SELECT jsonb_agg(t.tag) FROM infra.node_tags t WHERE t.node_id = n.id))::text FROM infra.nodes n WHERE id = $1`, n.d.NodeID).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	update := func(sub authz.Subject, upd servers.SettingsUpdate, port string) error {
		listen := ":" + port
		upd.Daemon = &nodesettings.DaemonUpdate{Values: daemonsettings.Settings{SFTPListen: &listen}, Fields: []string{daemonsettings.SFTPListen}}
		_, err := n.p.App.Servers.UpdateNodeSettings(t.Context(), sub, n.d.NodeID, upd)
		return err
	}
	before, tags := stored(), []string{"eu"}
	for name, tc := range map[string]struct {
		upd  servers.SettingsUpdate
		port string
		code apierrors.Code
	}{
		"a refused setting":         {servers.SettingsUpdate{Tags: &tags, Profile: infra.NodeProfileUpdate{SftpAlias: new("bad alias")}}, "2055", apierrors.ValidationFailed},
		"a refused daemon setting":  {servers.SettingsUpdate{Tags: &tags}, "8443", apierrors.DaemonPortInUse},
		"no port in a daemon value": {servers.SettingsUpdate{Tags: &tags}, "none", apierrors.ValidationFailed},
	} {
		if err := update(admin, tc.upd, tc.port); problem.CodeOf(err) != tc.code {
			t.Errorf("%s: %v, want %s", name, err, tc.code)
		}
		if after := stored(); after != before {
			t.Errorf("%s changed the node:\n%s\n%s", name, before, after)
		}
	}
	if err := update(admin, servers.SettingsUpdate{Tags: &tags}, "2055"); err != nil {
		t.Fatal(err)
	}
	n.command() // the node gets the new port
	if after, v := stored(), n.get(); after == before || v.Configured.SftpListen == nil || *v.Configured.SftpListen != ":2055" {
		t.Errorf("not changed: %s %+v", after, v.Configured)
	}
	for _, action := range []genactivity.Name{genactivity.AdminNodeUpdate, genactivity.AdminNodeDaemonSettingsUpdate} {
		if got := activitytest.Events(t, n.p.Pool, action); len(got) != 1 {
			t.Errorf("%d events %s, want 1", len(got), action)
		}
	}
}

// The node and the content security policy hear only of what concerns them.
//
// Task: TASK-0529
func TestWhoHearsOfACombinedUpdate(t *testing.T) {
	n := newDaemonNode(t)
	admin := paneltest.Subject(n.p.CreateUser("both-listeners", true))
	addresses, calls := 0, 0
	n.p.App.Infra.AddOriginsListener(func() { addresses++ })
	push := n.p.App.Servers.PushNodeSettings
	n.p.App.Servers.PushNodeSettings = func(ctx context.Context, id string) { calls++; push(ctx, id) }
	n.set(map[string]any{"sftp_listen": ":2055"})
	sftp, listen, sameListen, other := ":2055", ":9443", ":8443", ":2056"
	for _, step := range []struct {
		name              string
		field             string
		values            daemonsettings.Settings
		tag               string
		pushes, addresses int
	}{
		{"only a tag changes", daemonsettings.SFTPListen, daemonsettings.Settings{SFTPListen: &sftp}, "eu", 0, 0},
		{"the SFTP port", daemonsettings.SFTPListen, daemonsettings.Settings{SFTPListen: &other}, "us", 1, 0},
		{"the port of the address", daemonsettings.Listen, daemonsettings.Settings{Listen: &listen}, "asia", 1, 1},
		{"and back", daemonsettings.Listen, daemonsettings.Settings{Listen: &sameListen}, "asia", 1, 1},
	} {
		addresses, calls = 0, 0
		if _, err := n.p.App.Servers.UpdateNodeSettings(t.Context(), admin, n.d.NodeID, servers.SettingsUpdate{
			Tags: &[]string{step.tag}, Daemon: &nodesettings.DaemonUpdate{Values: step.values, Fields: []string{step.field}},
		}); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		pushes := 0
		for len(n.conn.Out()) > 0 {
			<-n.conn.Out()
			pushes++
		}
		if calls != step.pushes || pushes != step.pushes || addresses != step.addresses {
			t.Errorf("%s: %d pushes with %d frames and %d new addresses, want %d and %d", step.name, calls, pushes, addresses, step.pushes, step.addresses)
		}
	}
}
