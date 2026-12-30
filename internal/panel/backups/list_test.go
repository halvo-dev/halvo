package backups_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// copies adds n copies of the only backup, each a minute older than the one before.
func (w *world) copies(t *testing.T, n int) {
	t.Helper()
	if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO backups.backups SELECT (jsonb_populate_record(b, jsonb_build_object('id', 'bkp_' || lpad(n::text, 26, '0'), 'attempt_id', NULL, 'name', 'Copy ' || n, 'created_at', b.created_at - n * interval '1 minute'))).* FROM backups.backups b, generate_series(1, $1::int) n`, n); err != nil {
		t.Fatal(err)
	}
}

// A long list needs little memory.
//
// Task: TASK-0733 AC-01 (S-07)
func TestLargestListNeedsLittleMemory(t *testing.T) {
	w := opsWorld(t, 1000)
	// Half of what a request may hold: the patterns of all backups have twice
	// the limit below and their answer more than ten times, and a busy machine
	// still sends it before its deadline of 30 s.
	patterns := make([]string, 63)
	for i := range patterns {
		patterns[i] = strings.Repeat("<", 512)
	}
	var body bytes.Buffer
	e := json.NewEncoder(&body)
	e.SetEscapeHTML(false)
	if err := e.Encode(map[string]any{"ignored": patterns}); err != nil {
		t.Fatal(err)
	}
	path := "/api/client/servers/" + w.server + "/backups"
	if res := w.p.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: w.cookie, Body: body.String()}); res.Status != http.StatusAccepted {
		t.Fatalf("%d %.300s", res.Status, res.Body)
	}
	w.copies(t, 999)
	status, size, grown := w.p.HeapOf(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: w.cookie})
	t.Logf("%d MiB answered with %d MiB", size>>20, grown>>20)
	if status != http.StatusOK || size < 180<<20 || grown > 16<<20 {
		t.Errorf("%d with %d bytes needed %d MiB", status, size, grown>>20)
	}
}

// The answer is the one of every backup by itself, newest first and at most
// 1000 of them.
//
// Task: TASK-0733 AC-02 AC-03
func TestListIsWholeAndInOrder(t *testing.T) {
	w := opsWorld(t, 5)
	get := func(suffix string) string {
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + w.server + "/backups" + suffix, Cookie: w.cookie})
		if res.Status != http.StatusOK || res.Header.Get("Content-Type") != "application/json" || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %v", suffix, res.Status, res.Header)
		}
		return strings.TrimSpace(string(res.Body))
	}
	if got := get(""); got != `{"data":[]}` {
		t.Errorf("no backup: %q", got)
	}
	newest := w.createBackup(t, false)
	w.copies(t, 24)
	want := []string{get("/" + newest.Id)}
	for _, b := range mustList(t, w)[1:] {
		want = append(want, get("/"+b.Id))
	}
	if len(want) != 25 || !strings.Contains(want[24], `"Copy 24"`) {
		t.Fatalf("%d backups, the last is %s", len(want), want[len(want)-1])
	}
	if got := get(""); got != `{"data":[`+strings.Join(want, ",")+"]}" {
		t.Errorf("got %s", got)
	}
	if _, err := w.p.Pool.Exec(t.Context(), `DELETE FROM backups.backups WHERE id<>$1`, newest.Id); err != nil {
		t.Fatal(err)
	}
	w.copies(t, 1000)
	if list := mustList(t, w); len(list) != 1000 || list[0].Id != newest.Id || list[999].Name != "Copy 999" {
		t.Errorf("%d backups of 1001", len(list))
	}
}

// List holds no connection while its caller works, leaves out what is deleted
// meanwhile and stops with the error of the caller.
//
// Task: TASK-0733 AC-01 AC-02
func TestListWaitsWithoutAConnection(t *testing.T) {
	w := opsWorld(t, 5)
	w.createBackup(t, false)
	w.copies(t, 14)
	var all []string
	for _, b := range mustList(t, w) {
		all = append(all, b.Id)
	}
	cfg := w.p.Pool.Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	before := w.s.Pool
	w.s.Pool = pool
	defer func() { w.s.Pool = before }()
	var got []string
	err = w.s.List(t.Context(), w.subj, w.server, func(b openapi.Backup) error {
		got = append(got, b.Id)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_, err := pool.Exec(ctx, `UPDATE backups.backups SET deleted_at = now() WHERE id = $1`, all[14])
		return err
	})
	if err != nil || !slices.Equal(got, all[:14]) {
		t.Errorf("%v %v, want %v", got, err, all[:14])
	}
	stop, calls := errors.New("stop"), 0
	if err := w.s.List(t.Context(), w.subj, w.server, func(openapi.Backup) error { calls++; return stop }); !errors.Is(err, stop) || calls != 1 {
		t.Errorf("%v after %d backups", err, calls)
	}
}
