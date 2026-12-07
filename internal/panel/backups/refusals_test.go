package backups_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

type refusalTransport struct{}

func (refusalTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
}

func TestGatewayRefusalClassifiesOnlyMatchingAttemptAndPersistsBeforeAck(t *testing.T) {
	w := setup(t)
	ctx := t.Context()
	r := w.repository(t)
	dir := t.TempDir()
	now := w.p.Clock.Now()
	budgetFile := filepath.Join(dir, "budgets.json")
	stateFile := filepath.Join(dir, w.target+".json")
	budgets := gatewayproxy.Budgets{Revision: 1, Repositories: map[string]gatewayproxy.Budget{r.ID: {Bound: 1}}}
	data, err := json.Marshal(budgets)
	if err != nil {
		t.Fatal(err)
	}
	if writePanelFile(budgetFile, data) != nil {
		t.Fatal("budgets")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("fixture"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePanelFile(filepath.Join(dir, "htpasswd"), append(append([]byte(r.ID+":"), hash...), '\n')); err != nil {
		t.Fatal(err)
	}
	proxy, err := gatewayproxy.New(gatewayproxy.Config{BudgetsFile: budgetFile, StateFile: stateFile, Transport: refusalTransport{}, Now: w.p.Clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/"+r.ID+"/data/"+strings.Repeat("a", 64), strings.NewReader("xx"))
	request.SetBasicAuth(r.ID, "fixture")
	proxy.ServeHTTP(response, request)
	if response.Code != 507 {
		t.Fatal("fixture did not refuse")
	}
	journal, err := gatewayproxy.ReadRefusals(stateFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		repo     string
		from, to time.Time
		want     apierrors.Code
	}{
		{r.ID, now, now, apierrors.BackupStorageLimit},
		{r.ID, now.Add(time.Nanosecond), now.Add(time.Second), apierrors.BackupFailed},
		{r.ID, now.Add(-time.Second), now.Add(-time.Nanosecond), apierrors.BackupFailed},
		{ids.New(ids.BackupRepository), now.Add(-time.Second), now.Add(time.Second), apierrors.BackupFailed},
	} {
		if got := backups.ClassifyGatewayFailure(journal.Events, tt.repo, tt.from, tt.to, apierrors.BackupFailed); got != tt.want {
			t.Fatal("wrong repository/window matched")
		}
	}
	files := &backups.GatewayFiles{StateDirectory: dir}
	w.s.Gateway = files
	var classified apierrors.Code
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		var e error
		classified, e = w.s.ClassifyFailedAttemptTx(ctx, tx, r.ID, now.Add(-time.Second), now.Add(time.Second), apierrors.BackupFailed)
		return e
	}); err != nil || classified != apierrors.BackupStorageLimit {
		t.Fatal("failed receipt was not classified")
	}
	backup := ids.New(ids.Backup)
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,error_code,created_at,started_at,finished_at) VALUES($1,$2,$3,'failed','failed','backup_failed',$4,$4,$5)`, backup, r.ID, w.server, now.Add(-time.Second), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ImportGatewayRefusals(ctx, w.target); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ImportGatewayRefusals(ctx, w.target); err != nil {
		t.Fatal(err)
	}
	late := ids.New(ids.Backup)
	if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,created_at,started_at) VALUES($1,$2,$3,'partitioned','uncertain',$4,$4)`, late, r.ID, w.server, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	var count int
	var code string
	if w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM backups.gateway_refusals`).Scan(&count) != nil || count != 1 {
		t.Fatal("refusal import not idempotent")
	}
	if w.p.Pool.QueryRow(ctx, `SELECT error_code FROM backups.backups WHERE id=$1`, backup).Scan(&code) != nil || code != "backup_storage_limit" {
		t.Fatal("late refusal import did not classify failed backup")
	}
	target, err := w.s.Target(ctx, nil, w.target)
	if err != nil {
		t.Fatal(err)
	}
	budgets.RefusalAckJournalID = target.RefusalJournalID
	budgets.RefusalAckSequence = target.RefusalAckSequence
	data, err = json.Marshal(budgets)
	if err != nil {
		t.Fatal(err)
	}
	if writePanelFile(budgetFile, data) != nil || proxy.Reload() != nil {
		t.Fatal("acknowledge imported journal")
	}
	after, err := gatewayproxy.ReadRefusals(stateFile)
	if err != nil || len(after.Events) != 0 {
		t.Fatal("ack did not drain gateway")
	}
	if err := db.InTx(context.Background(), w.p.Pool, func(tx pgx.Tx) error {
		var e error
		classified, e = w.s.ClassifyFailedAttemptTx(ctx, tx, r.ID, now.Add(-time.Second), now.Add(time.Second), apierrors.BackupFailed)
		return e
	}); err != nil || classified != apierrors.BackupStorageLimit {
		t.Fatal("replayed receipt lost imported evidence")
	}
	w.p.Clock.Advance(48 * time.Hour)
	if err := w.s.ImportGatewayRefusals(ctx, w.target); err != nil {
		t.Fatal(err)
	}
	if w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM backups.gateway_refusals`).Scan(&count) != nil || count != 1 {
		t.Fatal("partitioned attempt lost aged proof")
	}
	if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.backups SET state='failed',error_code='backup_failed',finished_at=$2 WHERE id=$1`, late, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := w.s.ImportGatewayRefusals(ctx, w.target); err != nil {
		t.Fatal(err)
	}
	if w.p.Pool.QueryRow(ctx, `SELECT error_code FROM backups.backups WHERE id=$1`, late).Scan(&code) != nil || code != "backup_storage_limit" {
		t.Fatal("delayed failed receipt lost classification")
	}
	if w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM backups.gateway_refusals`).Scan(&count) != nil || count != 0 {
		t.Fatal("completed aged evidence was not pruned")
	}
	if err := db.InTx(ctx, w.p.Pool, func(tx pgx.Tx) error {
		var e error
		classified, e = w.s.ClassifyFailedAttemptTx(ctx, tx, r.ID, now.Add(-time.Second), now.Add(time.Second), apierrors.BackupFailed)
		return e
	}); err != nil || classified != apierrors.BackupStorageLimit {
		t.Fatal("terminal replay downgraded after evidence cleanup")
	}

}

func TestRefusalImportRacesFailedReceiptWithoutLockInversion(t *testing.T) {
	w := setup(t)
	r := w.repository(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	at := w.p.Clock.Now()
	state := map[string]any{"refusal_journal_id": ids.New(ids.Command), "refusal_sequence": 1, "refusals": []gatewayproxy.Refusal{{Sequence: 1, RepositoryID: r.ID, At: at}}}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if writePanelFile(filepath.Join(dir, w.target+".json"), data) != nil {
		t.Fatal("journal")
	}
	w.s.Gateway = &backups.GatewayFiles{StateDirectory: dir}
	cfg := w.p.Pool.Config().Copy()
	cfg.ConnConfig.RuntimeParams["application_name"] = "task0056-refusal-import"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	importer := *w.s
	importer.Pool = pool
	result, err := w.p.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = result.Rollback(context.WithoutCancel(ctx)) }()
	var id string
	if result.QueryRow(ctx, `SELECT id FROM backups.repositories WHERE id=$1 FOR UPDATE`, r.ID).Scan(&id) != nil {
		t.Fatal("result repository lock")
	}
	done := make(chan error, 1)
	go func() { done <- importer.ImportGatewayRefusals(ctx, w.target) }()
	for {
		var waiting bool
		if err := w.p.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE application_name='task0056-refusal-import' AND wait_event_type='Lock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("import did not reach repository lock")
		}
		runtime.Gosched()
	}
	code, err := w.s.ClassifyFailedAttemptTx(ctx, result, r.ID, at.Add(-time.Second), at.Add(time.Second), apierrors.BackupFailed)
	if err != nil {
		var database *pgconn.PgError
		if errors.As(err, &database) {
			t.Fatalf("result/import lock inversion: SQLSTATE %s", database.Code)
		}
		t.Fatal("result/import lock inversion")
	}
	if code != apierrors.BackupStorageLimit {
		t.Fatal("wrong classification")
	}
	if result.Commit(ctx) != nil {
		t.Fatal("result commit")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
