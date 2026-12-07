package nodesettings_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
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
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

func TestDiscoveryFailurePreservesEveryNodeSnapshot(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := paneltest.Subject(p.CreateUser("discovery-review", true))
	p.App.Databases.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}, nil
	}
	nodes := []string{}
	before := []*daemonv1.NodeSettings{}
	for _, name := range []string{"discovery-one", "discovery-two", "discovery-unbound"} {
		d := p.EnrollNode(name)
		d.MustHello(t)
		nodes = append(nodes, d.NodeID)
		if name != "discovery-unbound" {
			_, err := p.App.Databases.SaveHost(t.Context(), admin, "", databases.HostInput{Name: name, Host: "10.0.0.20", Port: 3306, AdminUser: "root", Password: secret.New("fixture-password"), TLSMode: "required", AllowPrivate: true, NodeIDs: []string{d.NodeID}, ContainerAccess: []openapi.DatabaseContainerAccess{{NodeId: d.NodeID, Address: "10.0.0.20", Port: 3306}}})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, node := range nodes {
		settings, err := p.App.NodeSettings.WireSnapshot(t.Context(), node)
		if err != nil {
			t.Fatal(err)
		}
		if len(settings.GetProtectedTuples()) == 0 {
			t.Fatal("missing initial protection")
		}
		before = append(before, settings)
	}
	var calls int
	p.App.NodeSettings.Protection = func(context.Context) ([]*daemonv1.ProtectedTuple, error) {
		calls++
		return nil, errors.New("DNS unavailable")
	}
	if err := p.App.NodeSettings.RefreshProtection(t.Context()); err == nil {
		t.Fatal("discovery failure was not reported")
	}
	// Repeated failures never expire or empty the last good view (D71).
	p.Clock.Advance(24 * time.Hour)
	if err := p.App.NodeSettings.RefreshProtection(t.Context()); err == nil {
		t.Fatal("discovery failure was not reported")
	}
	p.App.NodeSettings.Send = func(context.Context, string, string, time.Time, nodesettings.Snapshot) error { return nil }
	for i, node := range nodes {
		settings, err := p.App.NodeSettings.WireSnapshotForEpoch(t.Context(), node, 1)
		if err != nil {
			t.Fatal(err)
		}
		if !proto.Equal(settings, before[i]) {
			t.Fatal("DNS failure changed a node's revision, protection or container access")
		}
		if err := p.App.NodeSettings.Deliver(t.Context(), node); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.App.NodeSettings.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("snapshot/delivery sweep performed discovery: %d calls", calls)
	}
}

func TestProtectionRefreshSerializesAcrossPanelInstances(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("serialized-refresh")
	d.MustHello(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	entered := make(chan int32, 2)
	first, second := make(chan struct{}), make(chan struct{})
	var releaseFirst, releaseSecond sync.Once
	defer releaseFirst.Do(func() { close(first) })
	defer releaseSecond.Do(func() { close(second) })
	var calls atomic.Int32
	source := func(ctx context.Context) ([]*daemonv1.ProtectedTuple, error) {
		n := calls.Add(1)
		entered <- n
		gate := first
		if n == 2 {
			gate = second
		}
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		address := "10.1.0.1"
		if n == 2 {
			address = "10.1.0.2"
		}
		return []*daemonv1.ProtectedTuple{{Address: address, Port: 9443}}, nil
	}
	a := &nodesettings.Service{Pool: p.Pool, Protection: source}
	b := &nodesettings.Service{Pool: p.Pool, Protection: source}
	finished := make(chan error, 2)
	go func() { finished <- a.RefreshProtection(ctx) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go func() { finished <- b.RefreshProtection(ctx) }()
	// Wait for the second refresher to block on the advisory lock, rather
	// than using sleeps or relying on goroutine scheduling.
	for {
		select {
		case <-entered:
			t.Fatal("second discovery ran before the first publication completed")
		default:
		}
		var waiting bool
		if err := p.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND application_name='halvo-node-settings-refresher' AND wait_event='advisory')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
	}
	releaseFirst.Do(func() { close(first) })
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	older, err := a.Snapshot(ctx, d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	releaseSecond.Do(func() { close(second) })
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	latest, err := a.Snapshot(ctx, d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if older.Settings.GetProtectedTuples()[0].GetAddress() != "10.1.0.1" || latest.Settings.GetProtectedTuples()[0].GetAddress() != "10.1.0.2" || latest.Revision <= older.Revision {
		t.Fatal("an older protection view was published with a higher revision")
	}
}

func TestAcknowledgementRequiresCurrentRevision(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("ack-revision-guard")
	d.MustHello(t)
	s := p.App.NodeSettings
	var command string
	s.Send = func(_ context.Context, _, id string, _ time.Time, _ nodesettings.Snapshot) error {
		command = id
		return nil
	}
	if err := s.Deliver(t.Context(), d.NodeID); err != nil {
		t.Fatal(err)
	}
	if command == "" {
		t.Fatal("missing command")
	}
	// Simulate stale outbox state without invalidating its command identity.
	if _, err := p.Pool.Exec(t.Context(), `UPDATE infra.node_settings_delivery SET revision=revision-1 WHERE node_id=$1`, d.NodeID); err != nil {
		t.Fatal(err)
	}
	if err := db.InTx(t.Context(), p.Pool, func(tx pgx.Tx) error {
		found, err := s.AcknowledgeTx(t.Context(), tx, d.NodeID, 1, command, true)
		if found {
			t.Error("a stale outbox revision acknowledged current desired settings")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if acknowledged(t, p, d.NodeID) {
		t.Fatal("revision guard was bypassed")
	}
}

func TestSettingsRevisionAfterDatabaseRestore(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	// An explicit row models a restored backup: the daemon has revision 900,
	// but the restored panel snapshot contains 850. No trigger is disabled.
	node := ids.New(ids.Node)
	if _, err := p.Pool.Exec(t.Context(), `INSERT INTO infra.nodes(id,name,public_url,public_key,enrollment_epoch,enrolled_at,hello_session,created_at,settings_revision) VALUES($1,'restored','http://127.0.0.1:18100',decode(repeat('00',32),'hex'),1,now(),0,now(),850)`, node); err != nil {
		t.Fatal(err)
	}
	var floor int64
	if err := p.Pool.QueryRow(t.Context(), `SELECT floor(extract(epoch FROM clock_timestamp())*1000000)::bigint`).Scan(&floor); err != nil {
		t.Fatal(err)
	}
	if err := db.InTx(t.Context(), p.Pool, func(tx pgx.Tx) error { return nodesettings.BumpNodesTx(t.Context(), tx, []string{node}) }); err != nil {
		t.Fatal(err)
	}
	current := revision(t, p, node)
	if current < floor || current <= 900 {
		t.Fatalf("restored panel issued revision %d below daemon or clock floor %d", current, floor)
	}
	// A clock floor behind the current counter must still increment it.
	var future int64
	if err := p.Pool.QueryRow(t.Context(), `UPDATE infra.nodes SET settings_revision=$2 WHERE id=$1 RETURNING settings_revision`, node, current+int64(time.Hour/time.Microsecond)).Scan(&future); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET backup_upload_limit_kib=123 WHERE id=$1`, node); err != nil {
		t.Fatal(err)
	}
	if revision(t, p, node) != future+1 {
		t.Fatal("counter ahead of wall clock did not increment monotonically")
	}
}
