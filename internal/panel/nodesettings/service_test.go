package nodesettings_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

type delivery struct {
	command  string
	at       time.Time
	snapshot nodesettings.Snapshot
}

func revision(t *testing.T, p *paneltest.Panel, node string) int64 {
	t.Helper()
	var v int64
	if err := p.Pool.QueryRow(t.Context(), `SELECT settings_revision FROM infra.nodes WHERE id=$1`, node).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}
func acknowledged(t *testing.T, p *paneltest.Panel, node string) bool {
	t.Helper()
	var v bool
	if err := p.Pool.QueryRow(t.Context(), `SELECT acked FROM infra.node_settings_delivery WHERE node_id=$1`, node).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSettingsRevocationRetryAndAcknowledgement(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := paneltest.Subject(p.CreateUser("settingsadmin", true))
	d := p.EnrollNode("settings")
	d.MustHello(t)
	s := p.App.NodeSettings
	deliveries := []delivery{}
	s.Send = func(ctx context.Context, node, command string, _ time.Time, snapshot nodesettings.Snapshot) error {
		// The entire snapshot and command identity must be committed first.
		tx, err := p.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `SELECT id FROM infra.nodes WHERE id=$1 FOR UPDATE NOWAIT`, node); err != nil {
			return err
		}
		var committed string
		if err := tx.QueryRow(ctx, `SELECT command_id FROM infra.node_settings_delivery WHERE node_id=$1`, node).Scan(&committed); err != nil {
			return err
		}
		if committed != command {
			return errors.New("command sent before commit")
		}
		clone, ok := proto.Clone(snapshot.Settings).(*daemonv1.NodeSettings)
		if !ok {
			return errors.New("unexpected snapshot")
		}
		snapshot.Settings = clone
		deliveries = append(deliveries, delivery{command, p.Clock.Now(), snapshot})
		return nil
	}
	p.App.Databases.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}, nil
	}
	in := databases.HostInput{Name: "Node database", Host: "10.0.0.20", Port: 3306, AdminUser: "root", Password: secret.New("fixture-password"), TLSMode: "required", AllowPrivate: true, NodeIDs: []string{d.NodeID}, ContainerAccess: []openapi.DatabaseContainerAccess{{NodeId: d.NodeID, Address: "10.0.0.20", Port: 3306}}}
	host, err := p.App.Databases.SaveHost(t.Context(), admin, "", in)
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 1 || len(deliveries[0].snapshot.Settings.GetContainerAccess()) != 1 {
		t.Fatalf("grant delivery=%v", deliveries)
	}
	grant := deliveries[0]
	in.Password = secret.Secret{}
	in.ContainerAccess = nil
	revokedAt := p.Clock.Now()
	if _, err := p.App.Databases.SaveHost(t.Context(), admin, host.ID, in); err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 2 {
		t.Fatalf("revocation was not pushed after commit: %d", len(deliveries))
	}
	revoke := deliveries[1]
	if revoke.at.Sub(revokedAt) > 60*time.Second || len(revoke.snapshot.Settings.GetContainerAccess()) != 0 || revoke.snapshot.Revision <= grant.snapshot.Revision {
		t.Fatal("revocation was late or not revisioned")
	}
	ack := func(command string, success bool) bool {
		var found bool
		if err := db.InTx(t.Context(), p.Pool, func(tx pgx.Tx) error {
			var err error
			found, err = s.AcknowledgeTx(t.Context(), tx, d.NodeID, 1, command, success)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if ack(grant.command, true) || acknowledged(t, p, d.NodeID) {
		t.Fatal("a stale grant acknowledgement settled the revocation")
	}
	for i := 0; i < 9; i++ {
		p.Clock.Advance(nodesettings.RetryInterval)
		if err := s.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(deliveries) != 11 {
		t.Fatalf("retry stopped without acknowledgement: %d deliveries", len(deliveries))
	}
	for _, v := range deliveries[1:] {
		if v.snapshot.Revision != revoke.snapshot.Revision || len(v.snapshot.Settings.GetContainerAccess()) != 0 {
			t.Fatal("retry resurrected an old snapshot")
		}
	}
	latest := deliveries[len(deliveries)-1]
	if latest.command == revoke.command {
		t.Fatal("expired command envelope was not renewed")
	}
	if !ack(latest.command, false) || acknowledged(t, p, d.NodeID) {
		t.Fatal("failed read-back was acknowledged")
	}
	p.Clock.Advance(nodesettings.RetryInterval)
	if err := s.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if deliveries[len(deliveries)-1].command == latest.command {
		t.Fatal("retry reused a terminal failed command")
	}
	// A new service instance resumes the same PostgreSQL outbox.
	restarted := &nodesettings.Service{Pool: p.Pool, Clock: p.Clock, Protection: s.Protection, Send: s.Send}
	p.Clock.Advance(nodesettings.RetryInterval)
	if err := restarted.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	latest = deliveries[len(deliveries)-1]
	if !ack(latest.command, true) || !acknowledged(t, p, d.NodeID) {
		t.Fatal("current applied result not acknowledged")
	}
	count := len(deliveries)
	p.Clock.Advance(nodesettings.RetryInterval)
	if err := s.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != count {
		t.Fatal("retry continued after acknowledgement")
	}
}

func TestSettingsRevisionAtomicityProtectionAndEpoch(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("revision")
	d.MustHello(t)
	s := p.App.NodeSettings
	before := revision(t, p, d.NodeID)
	tx, err := p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `UPDATE infra.nodes SET backup_upload_limit_kib=100 WHERE id=$1`, d.NodeID); err != nil {
		t.Fatal(err)
	}
	var inside int64
	if err := tx.QueryRow(t.Context(), `SELECT settings_revision FROM infra.nodes WHERE id=$1`, d.NodeID).Scan(&inside); err != nil {
		t.Fatal(err)
	}
	if inside <= before {
		t.Fatal("settings and revision did not change atomically")
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if revision(t, p, d.NodeID) != before {
		t.Fatal("rollback leaked a revision")
	}
	var got nodesettings.Snapshot
	s.Send = func(_ context.Context, _, _ string, _ time.Time, v nodesettings.Snapshot) error { got = v; return nil }
	admin := paneltest.Subject(p.CreateUser("revisionadmin", true))
	upload := int64(200)
	if _, err := p.App.Servers.UpdateNodeSettings(t.Context(), admin, d.NodeID, servers.SettingsUpdate{BackupUploadLimitKiB: &upload}); err != nil {
		t.Fatal(err)
	}
	if got.Revision <= before || got.Settings.GetBackupUploadLimitKib() != 200 {
		t.Fatal("resource settings did not publish a full committed snapshot")
	}
	current := revision(t, p, d.NodeID)
	s.Protection = func(context.Context) ([]*daemonv1.ProtectedTuple, error) {
		return []*daemonv1.ProtectedTuple{{Address: "", Port: 15432}, {Address: "10.1.2.3", Port: 9443}}, nil
	}
	if err := s.RefreshProtection(t.Context()); err != nil {
		t.Fatal(err)
	}
	changed := revision(t, p, d.NodeID)
	if changed <= current {
		t.Fatal("protection change had no revision")
	}
	if err := s.RefreshProtection(t.Context()); err != nil {
		t.Fatal(err)
	}
	if revision(t, p, d.NodeID) != changed {
		t.Fatal("no-op protection refresh changed revision")
	}
	s.Protection = func(context.Context) ([]*daemonv1.ProtectedTuple, error) { return nil, errors.New("discovery failed") }
	if err := s.RefreshProtection(t.Context()); err == nil {
		t.Fatal("failed discovery was not reported")
	}
	failed, err := s.Snapshot(t.Context(), d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if failed.Revision != changed || len(failed.Settings.GetProtectedTuples()) != 2 {
		t.Fatal("discovery failure changed the last successful protection view")
	}
	// Enrollment fencing invalidates both command identity and ack state.
	if _, err := p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET enrollment_epoch=enrollment_epoch+1 WHERE id=$1`, d.NodeID); err != nil {
		t.Fatal(err)
	}
	var acked bool
	if err := db.InTx(t.Context(), p.Pool, func(tx pgx.Tx) error {
		var err error
		acked, err = s.AcknowledgeTx(t.Context(), tx, d.NodeID, 1, ids.New(ids.Command), true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if acked {
		t.Fatal("old enrollment acknowledged settings")
	}
}

func TestHostRevisionCoversOldAndNewBindingsAtomically(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := paneltest.Subject(p.CreateUser("binding-revision-admin", true))
	nodes := []string{}
	for _, name := range []string{"old-binding", "new-binding", "unaffected"} {
		d := p.EnrollNode(name)
		d.MustHello(t)
		nodes = append(nodes, d.NodeID)
	}
	sent := map[string]int{}
	p.App.NodeSettings.Send = func(_ context.Context, node, _ string, _ time.Time, _ nodesettings.Snapshot) error {
		sent[node]++
		return nil
	}
	p.App.Databases.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}, nil
	}
	in := databases.HostInput{Name: "Move binding", Host: "10.0.0.20", Port: 3306, AdminUser: "root", Password: secret.New("fixture-password"), TLSMode: "required", AllowPrivate: true, NodeIDs: []string{nodes[0]}, ContainerAccess: []openapi.DatabaseContainerAccess{{NodeId: nodes[0], Address: "10.0.0.20", Port: 3306}}}
	host, err := p.App.Databases.SaveHost(t.Context(), admin, "", in)
	if err != nil {
		t.Fatal(err)
	}
	if sent[nodes[0]] != 1 || sent[nodes[1]] != 0 || sent[nodes[2]] != 0 {
		t.Fatal("host creation swept unrelated pending nodes")
	}
	before := []int64{revision(t, p, nodes[0]), revision(t, p, nodes[1]), revision(t, p, nodes[2])}
	in.NodeIDs = []string{nodes[1]}
	in.ContainerAccess[0].NodeId = nodes[1]
	in.Password = secret.Secret{}
	if _, err := p.App.Databases.SaveHost(t.Context(), admin, host.ID, in); err != nil {
		t.Fatal(err)
	}
	if revision(t, p, nodes[0]) <= before[0] || revision(t, p, nodes[1]) <= before[1] || revision(t, p, nodes[2]) != before[2] {
		t.Fatal("host change did not invalidate exactly the old/new nodes")
	}
	if sent[nodes[0]] != 2 || sent[nodes[1]] != 1 || sent[nodes[2]] != 0 {
		t.Fatal("binding move did not push exactly the old/new nodes")
	}
	before[1] = revision(t, p, nodes[1])
	tx, err := p.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := nodesettings.BumpNodesTx(t.Context(), tx, []string{nodes[1]}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if revision(t, p, nodes[1]) != before[1] {
		t.Fatal("rolled-back host hook leaked its revision")
	}
	if err := p.App.Databases.DeleteHost(t.Context(), admin, host.ID); err != nil {
		t.Fatal(err)
	}
	if revision(t, p, nodes[1]) <= before[1] {
		t.Fatal("host deletion did not invalidate its node")
	}
}
