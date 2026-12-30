package databases_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

type databaseWorld struct {
	t            *testing.T
	p            *paneltest.Panel
	s            *databases.Service
	admin, owner authz.Subject
	server, node string
	adminUser    paneltest.User
	ownerUser    paneltest.User
}

func databaseSetup(t *testing.T) *databaseWorld {
	t.Helper()
	p := paneltest.New(t, paneltest.Options{})
	root, owner := p.CreateUser("database-root", true), p.CreateUser("database-owner", false)
	n := p.EnrollNode("database-node")
	n.MustHello(t)
	server, _ := p.CreateServer(p.Login(root), n.NodeID, owner.ID)
	w := &databaseWorld{t: t, p: p, s: p.App.Databases, admin: paneltest.Subject(root), owner: paneltest.Subject(owner), server: server, node: n.NodeID, adminUser: root, ownerUser: owner}
	w.exec(`UPDATE servers.servers SET database_limit=100,provisioning='ready',install_state='skipped' WHERE id=$1`, server)
	return w
}
func (w *databaseWorld) exec(q string, args ...any) {
	w.t.Helper()
	if _, err := w.p.Pool.Exec(w.t.Context(), q, args...); err != nil {
		w.t.Fatal(err)
	}
}
func (w *databaseWorld) count(q string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.p.Pool.QueryRow(w.t.Context(), q, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}
func (w *databaseWorld) fakeHost(max *int32, nodes ...string) databases.Host {
	w.t.Helper()
	w.s.Client = &databases.Client{Protection: func(context.Context) (databases.Protection, error) {
		return databases.Protection{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432")}}, nil
	}}
	w.s.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}, nil
	}
	h, err := w.s.SaveHost(w.t.Context(), w.admin, "", databases.HostInput{Name: "Fixture", Host: "127.0.0.1", Port: 3306, AdminUser: "root", Password: secret.New("FixturePassword"), AllowPrivate: true, MaxDatabases: max, NodeIDs: nodes})
	if err != nil {
		w.t.Fatal(err)
	}
	return h
}
func (w *databaseWorld) reserve(h databases.Host, name string) databases.Database {
	w.t.Helper()
	d, err := w.s.CreateDatabase(w.t.Context(), w.admin, w.server, databases.CreateInput{HostID: h.ID, Name: name, MaxConnections: 7}, true)
	if err != nil {
		w.t.Fatal(err)
	}
	return d
}
func (w *databaseWorld) operation(d databases.Database) databases.Operation {
	w.t.Helper()
	if d.CurrentOperationID == nil {
		w.t.Fatal("missing operation")
	}
	o, err := w.s.GetOperation(w.t.Context(), w.admin, w.server, d.ID, *d.CurrentOperationID, true)
	if err != nil {
		w.t.Fatal(err)
	}
	return o
}

// AC: SPEC-0007 AC-09
func TestDatabaseReservationsQuotasRateUniquenessAndOutbox(t *testing.T) {
	w := databaseSetup(t)
	h := w.fakeHost(nil)
	w.exec(`UPDATE servers.servers SET database_limit=1 WHERE id=$1`, w.server)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	start := make(chan struct{})
	for _, name := range []string{"one", "two"} {
		wg.Go(func() {
			<-start
			_, err := w.s.CreateDatabase(t.Context(), w.admin, w.server, databases.CreateInput{HostID: h.ID, Name: name}, true)
			results <- err
		})
	}
	close(start)
	wg.Wait()
	close(results)
	won := 0
	for err := range results {
		if err == nil {
			won++
		} else {
			code(t, err, apierrors.DatabaseLimitReached)
		}
	}
	if won != 1 {
		t.Fatal("server quota race")
	}
	if w.count(`SELECT count(*) FROM river_job WHERE kind='databases.operation'`) != 1 {
		t.Fatal("reservation/outbox not atomic")
	}
	w.exec(`UPDATE servers.servers SET database_limit=100 WHERE id=$1`, w.server)
	d := w.reserve(h, "unique")
	_, err := w.s.CreateDatabase(t.Context(), w.admin, w.server, databases.CreateInput{HostID: h.ID, Name: "unique"}, true)
	code(t, err, apierrors.Conflict)
	if !strings.HasPrefix(*d.CurrentOperationID, "dbo_") || len(*d.CurrentOperationID) != 30 {
		t.Fatal("wrong operation ID")
	}
	var prefix string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT db_prefix FROM servers.servers WHERE id=$1`, w.server).Scan(&prefix); err != nil {
		t.Fatal(err)
	}
	if len(prefix) != 8 || d.Schema != "s"+prefix+"_unique" || !strings.HasPrefix(d.Username, "u"+prefix+"_") {
		t.Fatal("wrong names")
	}
	var envelope []byte
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT pending_password FROM databases.operations WHERE id=$1`, *d.CurrentOperationID).Scan(&envelope); err != nil {
		t.Fatal(err)
	}
	password, err := keys.Open(w.s.Master, "database-operation/"+*d.CurrentOperationID, envelope)
	if err != nil || len(password.Reveal()) != 32 || strings.Contains(string(envelope), password.Reveal()) {
		t.Fatal("pending password not sealed before SQL")
	}
	view, err := json.Marshal(w.operation(d))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"password", "credential", "preflight", "lease", "tls_mode", "ca_pem", "SQL", password.Reveal()} {
		if strings.Contains(string(view), field) {
			t.Fatal("operation leaked private journal data")
		}
	}
	_, err = w.s.DatabasePassword(t.Context(), w.owner, w.server, d.ID)
	code(t, err, apierrors.DatabaseBusy)
	_, err = w.s.GetOperation(t.Context(), w.owner, w.server, "db_other", *d.CurrentOperationID, false)
	code(t, err, apierrors.NotFound)
	original := w.s.Inserter
	w.s.Inserter = failedDatabaseInserter{}
	before := w.count(`SELECT count(*) FROM databases.databases`)
	_, err = w.s.CreateDatabase(t.Context(), w.admin, w.server, databases.CreateInput{HostID: h.ID, Name: "rollback"}, true)
	if err == nil || w.count(`SELECT count(*) FROM databases.databases`) != before {
		t.Fatal("failed outbox insertion persisted reservation")
	}
	w.s.Inserter = original
	for _, name := range []string{"rate_one", "rate_two"} {
		if _, err := w.s.CreateDatabase(t.Context(), w.owner, w.server, databases.CreateInput{HostID: h.ID, Name: name}, false); err != nil {
			t.Fatal(err)
		}
	}
	_, err = w.s.CreateDatabase(t.Context(), w.owner, w.server, databases.CreateInput{HostID: h.ID, Name: "rate_three"}, false)
	code(t, err, apierrors.RateLimited)
	w.p.Clock.Advance(time.Minute)
	if _, err := w.s.CreateDatabase(t.Context(), w.owner, w.server, databases.CreateInput{HostID: h.ID, Name: "rate_four"}, false); err != nil {
		t.Fatal(err)
	}
}

type failedDatabaseInserter struct{}

func (failedDatabaseInserter) InsertTx(context.Context, pgx.Tx, river.JobArgs, *river.InsertOpts) error {
	return errors.New("injected outbox failure")
}

// AC: SPEC-0007 AC-09
func TestDatabaseHostCapacityBindingAndAutomaticChoice(t *testing.T) {
	w := databaseSetup(t)
	one := int32(1)
	h := w.fakeHost(&one, w.node)
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	// Different server locks must still serialize on the host quota.
	var other string
	if err := w.p.Pool.QueryRow(t.Context(), `INSERT INTO servers.servers(id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,provisioning,runtime_state,observed_generation,created_at,database_limit) SELECT 'srv_01m834d12we2e8b2v8d8353hdf','other',node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,1,'ready','offline',0,created_at,100 FROM servers.servers WHERE id=$1 RETURNING id`, w.server).Scan(&other); err != nil {
		t.Fatal(err)
	}
	for _, server := range []string{w.server, other} {
		wg.Go(func() {
			<-start
			_, err := w.s.CreateDatabase(t.Context(), w.admin, server, databases.CreateInput{HostID: h.ID, Name: "a"}, true)
			results <- err
		})
	}
	close(start)
	wg.Wait()
	close(results)
	won := 0
	for err := range results {
		if err == nil {
			won++
		} else {
			code(t, err, apierrors.DatabaseHostUnavailable)
		}
	}
	if won != 1 {
		t.Fatal("host quota race")
	}
	otherNode := w.p.EnrollNode("ineligible")
	otherNode.MustHello(t)
	wrong := w.fakeHost(nil, otherNode.NodeID)
	_, err := w.s.CreateDatabase(t.Context(), w.admin, w.server, databases.CreateInput{HostID: wrong.ID, Name: "no"}, true)
	code(t, err, apierrors.DatabaseHostUnavailable)
	unbound := w.fakeHost(nil)
	d, err := w.s.CreateDatabase(t.Context(), w.owner, w.server, databases.CreateInput{Name: "auto"}, false)
	if err != nil || d.HostID != unbound.ID {
		t.Fatalf("automatic eligible host selection: %v", err)
	}
	// Start from two empty eligible hosts. Concurrent automatic placements
	// must spread to both, rather than both using the same stale count.
	w.exec(`DELETE FROM databases.operations WHERE database_id=$1`, d.ID)
	w.exec(`DELETE FROM databases.databases WHERE id=$1`, d.ID)
	_ = w.fakeHost(nil)
	places := make(chan string, 2)
	failures := make(chan error, 2)
	start = make(chan struct{})
	for _, server := range []string{w.server, other} {
		wg.Go(func() {
			<-start
			d, err := w.s.CreateDatabase(t.Context(), w.owner, server, databases.CreateInput{Name: "balanced"}, false)
			places <- d.HostID
			failures <- err
		})
	}
	close(start)
	wg.Wait()
	close(places)
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for host := range places {
		seen[host] = true
	}
	if len(seen) != 2 {
		t.Fatal("concurrent automatic creates did not choose the least-loaded host")
	}
	var prefixes int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(DISTINCT db_prefix) FROM servers.servers`).Scan(&prefixes); err != nil || prefixes != 2 {
		t.Fatal("prefixes not per-server unique")
	}
}

type databaseGrants []permissions.Permission

func (g databaseGrants) Grants(context.Context, authz.Subject, authz.Resource) ([]permissions.Permission, error) {
	return append(append([]permissions.Permission{}, g...), permissions.ServerDetailsRead), nil
}

func TestDatabaseUpdateAndViewPermissionsAreSeparate(t *testing.T) {
	w := databaseSetup(t)
	h := w.fakeHost(nil)
	d := w.reserve(h, "permissions")
	sealed, err := keys.Seal(w.s.Master, "database/"+d.ID, secret.New(strings.Repeat("A", 32)))
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE databases.operations SET state='succeeded',phase='verified',finished_at=$2 WHERE id=$1`, *d.CurrentOperationID, w.p.Clock.Now())
	w.exec(`UPDATE databases.databases SET state='ready',password=$2,user_owned=true,schema_owned=true WHERE id=$1`, d.ID, sealed)
	w.s.TxGrants = func(db.DBTX) authz.GrantSource { return databaseGrants{permissions.ServerDatabasesUpdate} }
	_, err = w.s.DatabasePassword(t.Context(), w.owner, w.server, d.ID)
	code(t, err, apierrors.Forbidden)
	o, err := w.s.ChangeDatabase(t.Context(), w.owner, w.server, d.ID, "rotate", false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mustJSON(t, o)), "password") {
		t.Fatal("rotate returns password")
	}
	w.s.TxGrants = func(db.DBTX) authz.GrantSource { return databaseGrants{permissions.ServerDatabasesViewPassword} }
	_, err = w.s.ChangeDatabase(t.Context(), w.owner, w.server, d.ID, "rotate", false)
	code(t, err, apierrors.Forbidden)
	_, err = w.s.DatabasePassword(t.Context(), w.owner, w.server, d.ID)
	code(t, err, apierrors.DatabaseBusy)
}
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestDatabasePendingSupersessionAndPinnedCleanup(t *testing.T) {
	w := databaseSetup(t)
	h := w.fakeHost(nil)
	d := w.reserve(h, "cancel")
	o, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, "delete", true)
	if err != nil {
		t.Fatal(err)
	}
	if w.operation(d).State != "canceled" || o.Kind != "delete" {
		t.Fatal("pending create not superseded")
	}
	_, err = w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, "delete", true)
	code(t, err, apierrors.DatabaseBusy)
	w.s.Client.Protection = func(context.Context) (databases.Protection, error) {
		return databases.Protection{}, errors.New("unreachable test host")
	}
	_, err = w.s.Advance(t.Context(), o.ID)
	if err != nil {
		t.Fatal(err)
	} // unreachable real TCP is safe and bounded.
	var state string
	var next time.Time
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT state,next_attempt_at FROM databases.operations WHERE id=$1`, o.ID).Scan(&state, &next); err != nil || state != "unknown" || !next.Equal(w.p.Clock.Now().Add(time.Minute)) {
		t.Fatal("unreachable operation did not persist retry")
	}
	finishDatabaseServerDeletion(t, w, beginDatabaseServerDeletion(t, w))
	if w.count(`SELECT count(*) FROM databases.databases WHERE id=$1 AND state='orphaned' AND server_id IS NULL AND former_server_id=$2 AND error_type='urn:halvo:problem:database_cleanup_failed'`, d.ID, w.server) != 1 {
		t.Fatal("cleanup did not retain orphan")
	}
	retry, err := w.s.RetryOrphan(t.Context(), w.admin, d.ID)
	if err != nil || retry.ID != o.ID || retry.NextAttemptAt != nil {
		t.Fatal("manual orphan retry changed operation")
	}
	for _, expected := range []time.Duration{2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour} {
		wait, err := w.s.Advance(t.Context(), o.ID)
		if err != nil || wait != expected {
			t.Fatalf("retry backoff=%s want=%s error=%v", wait, expected, err)
		}
		w.p.Clock.Advance(wait)
	}
	w.exec(`UPDATE databases.operations SET attempt=999 WHERE id=$1`, o.ID)
	for range 2 {
		wait, err := w.s.Advance(t.Context(), o.ID)
		if err != nil || wait != time.Hour {
			t.Fatal("attempt saturation stopped orphan retries")
		}
		w.p.Clock.Advance(wait)
	}
	if w.count(`SELECT attempt FROM databases.operations WHERE id=$1`, o.ID) != 1000 {
		t.Fatal("attempt exceeded contract bound")
	}
}

func TestDatabaseLegacyBindingFailsBeforeSendingCredential(t *testing.T) {
	w := databaseSetup(t)
	h := w.fakeHost(nil)
	d := w.reserve(h, "legacy")
	w.exec(`UPDATE databases.operations SET state='failed',finished_at=$2 WHERE id=$1`, *d.CurrentOperationID, w.p.Clock.Now())
	w.exec(`UPDATE databases.databases SET state='failed',connection=NULL WHERE id=$1`, d.ID)
	in := h.HostInput
	in.Password = secret.New("replacement-private-password")
	if _, err := w.s.SaveHost(t.Context(), w.admin, h.ID, in); err != nil {
		t.Fatal(err)
	}
	called := false
	w.s.Client.Protection = func(context.Context) (databases.Protection, error) {
		called = true
		return databases.Protection{}, errors.New("unexpected network policy call")
	}
	o, err := w.s.ChangeDatabase(t.Context(), w.admin, w.server, d.ID, "delete", true)
	if err != nil {
		t.Fatal(err)
	}
	if wait, err := w.s.Advance(t.Context(), o.ID); err != nil || wait != time.Minute {
		t.Fatalf("unbound legacy cleanup: %s %v", wait, err)
	}
	result, err := w.s.GetOperation(t.Context(), w.admin, w.server, d.ID, o.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if called || result.State != "unknown" || result.ErrorType == nil || *result.ErrorType != "urn:halvo:problem:database_host_changed" {
		t.Fatal("legacy credential was redirected without an admitted binding")
	}
}
