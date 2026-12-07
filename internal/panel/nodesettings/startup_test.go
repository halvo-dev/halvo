package nodesettings_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

func TestStartBumpsAllNodesAndPushesAfterCommitWithoutDiscovery(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := paneltest.Subject(p.CreateUser("startup-settings", true))
	online, offline := p.EnrollNode("startup-online"), p.EnrollNode("startup-offline")
	online.MustHello(t)
	offline.MustHello(t)
	p.App.Databases.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}, nil
	}
	_, err := p.App.Databases.SaveHost(t.Context(), admin, "", databases.HostInput{
		Name: "Retained allowances", Host: "10.0.0.20", Port: 3306, AdminUser: "root", Password: secret.New("fixture-password"), TLSMode: "required", AllowPrivate: true,
		NodeIDs: []string{online.NodeID, offline.NodeID}, ContainerAccess: []openapi.DatabaseContainerAccess{{NodeId: online.NodeID, Address: "10.0.0.20", Port: 3306}, {NodeId: offline.NodeID, Address: "10.0.0.20", Port: 3306}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var floor int64
	if err := p.Pool.QueryRow(t.Context(), `SELECT floor(extract(epoch FROM clock_timestamp())*1000000)::bigint`).Scan(&floor); err != nil {
		t.Fatal(err)
	}
	future := floor + int64(time.Hour/time.Microsecond)
	for _, node := range []string{online.NodeID, offline.NodeID} {
		if _, err := p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET settings_revision=$2 WHERE id=$1`, node, future); err != nil {
			t.Fatal(err)
		}
	}
	restored, unenrolled := ids.New(ids.Node), ids.New(ids.Node)
	if _, err := p.Pool.Exec(t.Context(), `INSERT INTO infra.nodes(id,name,public_url,public_key,enrollment_epoch,enrolled_at,hello_session,created_at,settings_revision) VALUES($1,'restored-startup','http://127.0.0.1:18100',decode(repeat('00',32),'hex'),1,now(),0,now(),850),($2,'unenrolled-startup','http://127.0.0.1:18101',NULL,0,NULL,0,now(),850)`, restored, unenrolled); err != nil {
		t.Fatal(err)
	}
	nodes := []string{online.NodeID, offline.NodeID, restored, unenrolled}
	s := p.App.NodeSettings
	before := map[string]nodesettings.Snapshot{}
	for _, node := range nodes {
		before[node], err = s.Snapshot(t.Context(), node)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Pool.Exec(t.Context(), `UPDATE infra.node_settings_delivery SET acked=true,command_id=$2,expires_at=$3,next_attempt_at=$3 WHERE node_id=$1`, node, ids.New(ids.Command), p.Clock.Now().Add(24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	wireRevision := before[online.NodeID].Settings.GetSettingsRevision() + 1
	registry, ok := p.App.Registry.(*nodelink.MemRegistry)
	if !ok {
		t.Fatal("unexpected registry")
	}
	connection := registry.Attach(online.NodeID, 1)
	defer registry.Detach(connection)
	discoveries := 0
	s.Protection = func(context.Context) ([]*daemonv1.ProtectedTuple, error) {
		discoveries++
		return nil, errors.New("discovery unavailable")
	}
	send := s.Send
	sent := map[string]nodesettings.Snapshot{}
	s.Send = func(ctx context.Context, node, command string, expires time.Time, snapshot nodesettings.Snapshot) error {
		// A different transaction can lock the entire bumped set before any
		// send. All revisions and outbox resets must already be committed.
		tx, err := p.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `SELECT id FROM infra.nodes WHERE id=ANY($1::text[]) ORDER BY id FOR UPDATE NOWAIT`, nodes); err != nil {
			return err
		}
		var committed int64
		if err := tx.QueryRow(ctx, `SELECT revision FROM infra.node_settings_delivery WHERE node_id=$1 AND command_id=$2 AND NOT acked`, node, command).Scan(&committed); err != nil {
			return err
		}
		if committed != snapshot.Revision {
			return errors.New("startup sent an uncommitted revision")
		}
		sent[node] = snapshot
		return send(ctx, node, command, expires, snapshot)
	}
	if err := s.BumpOnStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if discoveries != 0 || len(sent) != 3 {
		t.Fatalf("startup discovery/send count: %d/%d", discoveries, len(sent))
	}
	for _, node := range nodes {
		after, err := s.Snapshot(t.Context(), node)
		if err != nil {
			t.Fatal(err)
		}
		if after.Revision <= before[node].Revision || after.Revision < floor || after.Revision <= 900 {
			t.Fatal("startup did not advance above the restored daemon revision and clock floor")
		}
		if before[node].Revision == future && after.Revision != future+1 {
			t.Fatal("startup bumped a node more than once")
		}
		if acknowledged(t, p, node) {
			t.Fatal("startup retained a restored acknowledgement")
		}
		copy, ok := proto.Clone(after.Settings).(*daemonv1.NodeSettings)
		if !ok {
			t.Fatal("unexpected snapshot")
		}
		copy.SettingsRevision = before[node].Settings.GetSettingsRevision()
		if !proto.Equal(copy, before[node].Settings) {
			t.Fatal("startup changed the retained settings or allowances")
		}
		if node != unenrolled && sent[node].Revision != after.Revision {
			t.Fatal("startup did not attempt the newly committed revision")
		}
	}
	select {
	case command := <-connection.Out():
		settings := command.GetApplyNodeSettings().GetNodeSettings()
		if settings.GetSettingsRevision() != wireRevision || len(settings.GetContainerAccess()) != 1 || len(settings.GetProtectedTuples()) == 0 {
			t.Fatal("connected node did not receive the complete startup snapshot")
		}
	default:
		t.Fatal("connected node did not receive the startup push")
	}
	hello := offline.MustHello(t).GetNodeSettings()
	if hello.GetSettingsRevision() != wireRevision || len(hello.GetContainerAccess()) != 1 {
		t.Fatal("offline node did not recover the startup revision on Hello")
	}
	// Delivery failures do not roll back startup and remain durable for retry.
	var pending int
	if err := p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM infra.node_settings_delivery WHERE node_id=ANY($1::text[]) AND NOT acked AND next_attempt_at>$2`, []string{offline.NodeID, restored}, p.Clock.Now()).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 2 {
		t.Fatal("offline startup delivery was not retained for retry")
	}
}
