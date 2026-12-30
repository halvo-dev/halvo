package backups_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// adminPage is one page of the list of the administration.
func (w *world) adminPage(ctx context.Context, sub authz.Subject, f openapi.ListAdminBackupsParams) (openapi.AdminBackupList, error) {
	out := openapi.AdminBackupList{Data: []openapi.AdminBackup{}}
	next, err := w.s.ListAdminBackups(ctx, sub, f, func(b openapi.AdminBackup) error {
		out.Data = append(out.Data, b)
		return nil
	})
	out.NextCursor = next
	return out, err
}

// The largest page of the administration needs little memory.
//
// Task: TASK-0746 AC-01 (S-07)
func TestLargestAdminListNeedsLittleMemory(t *testing.T) {
	w := opsWorld(t, 1000)
	w.createBackup(t, false)
	w.copies(t, 100)
	// As much as one request can store.
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET ignored=(SELECT array_agg(repeat('<',512)) FROM generate_series(1,126))`); err != nil {
		t.Fatal(err)
	}
	status, size, grown := w.p.HeapOf(paneltest.Request{Method: http.MethodGet, Path: "/api/application/backups?limit=100", Cookie: w.cookie})
	t.Logf("%d MiB answered with %d MiB", size>>20, grown>>20)
	if status != http.StatusOK || size < 36<<20 || grown > 32<<20 {
		t.Errorf("%d with %d bytes needed %d MiB", status, size, grown>>20)
	}
}

// The pages have every backup once, newest first, as its own answer has it,
// and the bytes are the ones of the whole answer encoded at once.
//
// Task: TASK-0746 AC-03
func TestAdminListIsWholeAndInOrder(t *testing.T) {
	w := opsWorld(t, 100)
	get := func(suffix string) []byte {
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/backups" + suffix, Cookie: w.cookie})
		if res.Status != http.StatusOK || res.Header.Get("Content-Type") != "application/json" || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %v", suffix, res.Status, res.Header)
		}
		return res.Body
	}
	if got := string(get("")); got != `{"data":[],"next_cursor":null}`+"\n" {
		t.Errorf("no backup: %q", got)
	}
	w.createBackup(t, false)
	w.copies(t, 24)
	for n := range 24 { // a cursor takes only a real ID
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET id=$1 WHERE name=$2`, ids.New(ids.Backup), "Copy "+strconv.Itoa(n+1)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET ignored='{"<a>","b & c","ü"}'`); err != nil {
		t.Fatal(err)
	}
	var want, got []string
	for _, b := range mustList(t, w) {
		want = append(want, b.Id)
	}
	slices.Sort(want)
	slices.Reverse(want)
	var sizes []int
	for query := "?limit=12"; query != ""; {
		raw := get(query)
		var page openapi.AdminBackupList
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		var again bytes.Buffer
		if err := json.NewEncoder(&again).Encode(page); err != nil || again.String() != string(raw) {
			t.Errorf("%s: %v\n%s\nis not\n%s", query, err, raw, again.String())
		}
		for _, b := range page.Data {
			one, err := w.s.AdminBackup(t.Context(), w.subj, b.Id)
			if a, c := inUTC(t, one), inUTC(t, b); err != nil || a != c {
				t.Errorf("%v %s in the list is %s", err, a, c)
			}
			got = append(got, b.Id)
		}
		sizes = append(sizes, len(page.Data))
		query = ""
		if page.NextCursor != nil {
			query = "?limit=12&cursor=" + *page.NextCursor
		}
	}
	if !slices.Equal(got, want) || !slices.Equal(sizes, []int{12, 12, 1}) {
		t.Errorf("%v %v, want %v", sizes, got, want)
	}
	if n := bytes.Count(get("?limit="+strconv.Itoa(len(want))), []byte(`"next_cursor":null`)); n != 1 {
		t.Error("a full last page has a next one")
	}
}

// inUTC is b as JSON. The zone of its times is the one of the connection in the
// list, and another one alone.
func inUTC(t *testing.T, b openapi.AdminBackup) string {
	t.Helper()
	b.CreatedAt = b.CreatedAt.UTC()
	for _, at := range []**time.Time{&b.StartedAt, &b.FinishedAt} {
		if *at != nil {
			*at = new((*at).UTC())
		}
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// The list holds no connection while its caller works, leaves out what no
// longer fits the filters and stops with the error of the caller.
//
// Task: TASK-0746 AC-01
func TestAdminListWaitsWithoutAConnection(t *testing.T) {
	w := opsWorld(t, 100)
	w.createBackup(t, false)
	w.copies(t, 14)
	if _, err := w.p.Pool.Exec(t.Context(), `UPDATE backups.backups SET state='succeeded'`); err != nil {
		t.Fatal(err)
	}
	succeeded := openapi.BackupState("succeeded")
	f := openapi.ListAdminBackupsParams{State: &succeeded}
	page, err := w.adminPage(t.Context(), w.subj, f)
	if err != nil || len(page.Data) != 15 {
		t.Fatalf("%d %v", len(page.Data), err)
	}
	var all []string
	for _, b := range page.Data {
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
	if _, err = w.s.ListAdminBackups(t.Context(), w.subj, f, func(b openapi.AdminBackup) error {
		got = append(got, b.Id)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_, err := pool.Exec(ctx, `UPDATE backups.backups SET deleted_at=CASE WHEN id=$1 THEN now() END,state=CASE WHEN id=$2 THEN 'failed' ELSE state END WHERE id IN ($1,$2)`, all[14], all[13])
		return err
	}); err != nil || !slices.Equal(got, all[:13]) {
		t.Errorf("%v %v, want %v", got, err, all[:13])
	}
	stop, calls := errors.New("stop"), 0
	if _, err := w.s.ListAdminBackups(t.Context(), w.subj, f, func(openapi.AdminBackup) error { calls++; return stop }); !errors.Is(err, stop) || calls != 1 {
		t.Errorf("%v after %d backups", err, calls)
	}
}
