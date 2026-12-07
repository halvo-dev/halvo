package backups_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/jackc/pgx/v5"
)

func algoRepositories(t *testing.T, w *world, count int) []string {
	t.Helper()
	r := w.repository(t)
	var repositories []string
	var credentials [][]byte
	var serverKeys [][]byte
	for i := range count {
		id := fmt.Sprintf("brp_%026d", i)
		repositories = append(repositories, id)
		credential, err := keys.Seal(w.s.Master, "repository/"+id+"/credential", secret.New("algo-fixture-credential"))
		if err != nil {
			t.Fatal(err)
		}
		credentials = append(credentials, credential)
		serverKey, err := keys.Seal(w.s.Master, "repository/"+id+"/server", secret.New("algo-fixture-key"))
		if err != nil {
			t.Fatal(err)
		}
		serverKeys = append(serverKeys, serverKey)
	}
	_, err := w.p.Pool.Exec(t.Context(), `INSERT INTO backups.repositories(id,origin_server_id,origin_server_name,target_id,node_id,path,server_key,credential_user,credential_password,state,bound_bytes,created_at,used_measured_at)
 SELECT sibling.id,r.origin_server_id,r.origin_server_name,r.target_id,r.node_id,sibling.id,sibling.server_key,sibling.id,sibling.credential,'ready',r.bound_bytes,$3,$3
 FROM backups.repositories r CROSS JOIN unnest($2::text[],$4::bytea[],$5::bytea[]) sibling(id,credential,server_key) WHERE r.id=$1`, r.ID, repositories, w.p.Clock.Now().Add(-48*time.Hour), credentials, serverKeys)
	if err != nil {
		t.Fatal(err)
	}
	return repositories
}

type algoBackend struct {
	backups.DiskBackend
	repositories, targets int
}

type algoGateway struct {
	gateway
	watermark gatewayproxy.Watermark
}

type algoUnavailablePrefix struct {
	backups.DiskBackend
	healthy string
}

func (b algoUnavailablePrefix) Measure(_ context.Context, _ backups.Target, r backups.Repository) (int64, []backups.UnknownPath, error) {
	if r.ID != b.healthy {
		return 0, nil, errors.New("prefix unavailable")
	}
	return 11, nil, nil
}

func (g *algoGateway) Capture(context.Context, backups.Target) (gatewayproxy.Watermark, error) {
	return g.watermark, nil
}

func (b *algoBackend) Measure(context.Context, backups.Target, backups.Repository) (int64, []backups.UnknownPath, error) {
	b.repositories++
	return 11, nil, nil
}

func (b *algoBackend) MeasureTarget(context.Context, backups.Target) (int64, error) {
	b.targets++
	return int64(b.repositories)*11 + 7, nil
}

// TASK-0219 ALGO-03: completions and a sweep share one target-scoped job;
// processing that queue measures each sibling and target overhead only once.
func TestAlgoMeasurementJobsCoalesceByTarget(t *testing.T) {
	w := setup(t)
	repositories := algoRepositories(t, w, 16)
	backend := &algoBackend{}
	w.s.Backend = backend
	g := &algoGateway{watermark: gatewayproxy.Watermark{TotalUploaded: 901, Uploaded: map[string]int64{repositories[0]: 123}}}
	w.s.Gateway = g
	for _, id := range repositories {
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			return w.s.AfterBackupTx(t.Context(), tx, id)
		}); err != nil {
			t.Fatal(err)
		}
		// Jobs persisted before the upgrade must join the same queue.
		if err := w.s.Work(t.Context(), backups.JobArgs{Operation: "measure", RepositoryID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := w.p.Pool.Query(t.Context(), `SELECT args FROM river_job WHERE kind='backups.infrastructure' AND args->>'operation' IN ('measure','measure_target') ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var jobs []backups.JobArgs
	for rows.Next() {
		var raw []byte
		var job backups.JobArgs
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &job); err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, job)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].TargetID != w.target || jobs[0].RepositoryID != "" {
		t.Fatalf("measurement queue did not coalesce: %d jobs", len(jobs))
	}
	for _, job := range jobs {
		if err := w.s.Work(t.Context(), job); err != nil {
			t.Fatal(err)
		}
	}
	if backend.repositories != len(repositories)+1 || backend.targets != 1 {
		t.Fatalf("repository passes=%d target passes=%d", backend.repositories, backend.targets)
	}
	var used, uploaded, repositoryUploaded int64
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT used_bytes,uploaded_at_measure_start FROM backups.targets WHERE id=$1`, w.target).Scan(&used, &uploaded); err != nil {
		t.Fatal(err)
	}
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT uploaded_at_measure_start FROM backups.repositories WHERE id=$1`, repositories[0]).Scan(&repositoryUploaded); err != nil {
		t.Fatal(err)
	}
	if used != int64(len(repositories)+1)*11+7 || uploaded != 901 || repositoryUploaded != 123 {
		t.Fatal("target overhead or upload watermarks lost")
	}
	beforeVerification := backend.repositories
	for _, id := range repositories {
		if err := w.s.Work(t.Context(), backups.JobArgs{Operation: "check", RepositoryID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if backend.repositories != beforeVerification+len(repositories) || backend.targets != 1 {
		t.Fatal("verification rescanned siblings or target overhead")
	}
	for range 3 {
		if err := w.s.Work(t.Context(), jobs[0]); err != nil {
			t.Fatal(err)
		}
	}
	if backend.targets != 1 || g.syncs != 1 {
		t.Fatal("fresh target repeatedly rescanned or gateway rewritten")
	}
	w.p.Clock.Advance(time.Minute)
	g.fail = true
	if err := w.s.Work(t.Context(), jobs[0]); err == nil {
		t.Fatal("failed gateway publication reported success")
	}
	if backend.targets != 2 {
		t.Fatal("target not measured at its due boundary")
	}
	g.fail = false
	if err := w.s.Work(t.Context(), jobs[0]); err != nil || backend.targets != 2 {
		t.Fatal("publication retry rescanned a fresh target", err)
	}
	var syncPending bool
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM river_job WHERE args->>'operation'='gateway_sync' AND args->>'target_id'=$1)`, w.target).Scan(&syncPending); err != nil || !syncPending {
		t.Fatal("committed measurement has no durable publication retry", err)
	}
	if err := w.s.Work(t.Context(), backups.JobArgs{Operation: "gateway_sync", TargetID: w.target}); err != nil {
		t.Fatal(err)
	}
	// A newly initialized repository must not wait for the target interval.
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.repositories SET used_measured_at=NULL WHERE id=$1`, repositories[0]); err != nil {
		t.Fatal(err)
	}
	if err := w.s.Work(t.Context(), jobs[0]); err != nil || backend.targets != 3 {
		t.Fatal("unmeasured sibling skipped under a fresh target", err)
	}
}

// TASK-0219 ALGO-04: unsuccessful/offline candidates cannot pin the first
// page, across service reconstruction and without advancing wall time.
func TestAlgoMaintenanceVisitsUnavailablePrefixFairly(t *testing.T) {
	w := setup(t)
	repositories := algoRepositories(t, w, 1001)
	tail := repositories[len(repositories)-1]
	w.s.Backend = algoUnavailablePrefix{healthy: tail}
	_, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.repositories SET used_measured_at=$2 WHERE id=$1`, tail, w.p.Clock.Now().Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.p.Pool.Exec(t.Context(), `INSERT INTO backups.maintenance_results(repository_id,operation,checked_at,ok) VALUES($1,'forget/algo',$2,true)`, tail, w.p.Clock.Now().Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := w.s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := w.s.Work(t.Context(), backups.JobArgs{Operation: "measure_target", TargetID: w.target}); err == nil {
			t.Fatal("unavailable prefix unexpectedly measured")
		}
		// No verification jobs succeed between sweeps. A new service must
		// still continue past the failed measurement's original prefix.
		w.s, err = backups.NewService(w.s.Deps)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, operation := range []string{"prune", "check", "sample"} {
		var scheduled bool
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM river_job WHERE args->>'repository_id'=$1 AND args->>'operation'=$2)`, tail, operation).Scan(&scheduled); err != nil {
			t.Fatal(err)
		}
		if !scheduled {
			t.Errorf("healthy tail never scheduled for %s", operation)
		}
	}
}

func TestAlgoTargetRefusalVisitsFairly(t *testing.T) {
	w := setup(t)
	repositories := algoRepositories(t, w, 1001)
	for _, repository := range repositories {
		target := "bkt_" + repository[4:]
		if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO backups.targets(id,name,kind,root,gateway_url,created_at) VALUES($1,'fairness','gateway_disk',$2,'https://gateway.example.test',$3)`, target, w.root, w.p.Clock.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.repositories SET target_id=$2 WHERE id=$1`, repository, target); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := w.s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var scheduled int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(DISTINCT args->>'target_id') FROM river_job WHERE args->>'operation'='gateway_refusals'`).Scan(&scheduled); err != nil {
		t.Fatal(err)
	}
	if scheduled != len(repositories)+1 {
		t.Fatalf("only %d/%d targets visited", scheduled, len(repositories)+1)
	}
}

func TestAlgoNodeMeasurementsRemainRepositoryScoped(t *testing.T) {
	w := setup(t)
	repositories := algoRepositories(t, w, 2)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.targets SET kind='node_local' WHERE id=$1`, w.target); err != nil {
		t.Fatal(err)
	}
	for _, id := range repositories {
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
			return w.s.AfterBackupTx(t.Context(), tx, id)
		}); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM river_job WHERE args->>'operation'='measure' AND args->>'repository_id'=ANY($1::text[]) AND NOT(args ? 'target_id')`, repositories).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != len(repositories) {
		t.Fatalf("node-local measurement jobs=%d", count)
	}
}
