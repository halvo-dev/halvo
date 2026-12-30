package webhooks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/webhooks"
)

// log adds n sent deliveries with the payload that the SQL expression gives
// for number n. Two at a time have the same time.
func (w *world) log(webhook string, n int, payload string) {
	w.t.Helper()
	w.exec(`INSERT INTO webhooks.deliveries (id, webhook_id, event, occurred_at, payload, state, attempts, status_code, secret_version, next_attempt_at, last_attempt_at, created_at)
		SELECT 'whd_' || lpad(n::text, 26, '0'), $1, 'server:backup.complete', at, convert_to(`+payload+`, 'UTF8'), 'sent', n % 3, 200 + n, 1, at, CASE WHEN n % 2 = 0 THEN at END, at
		FROM generate_series(1, $2::int) n, LATERAL (SELECT '2026-01-02T03:04:05.123456Z'::timestamptz + (n / 2) * interval '1 minute' AS at) a`, webhook, n)
}

// The largest page of a delivery log needs little memory.
//
// Task: TASK-0746 AC-01 (S-07)
func TestLargestDeliveryLogNeedsLittleMemory(t *testing.T) {
	w := newWorld(t)
	c := w.globalHook("server:backup.complete")
	w.log(c.ID, 101, `repeat('<', 65536)`)
	status, size, grown := w.p.HeapOf(paneltest.Request{Method: http.MethodGet, Path: adminPath(c.ID) + "/deliveries?limit=100", Cookie: w.rootC})
	t.Logf("%d MiB answered with %d MiB", size>>20, grown>>20)
	if status != http.StatusOK || size < 37<<20 || grown > 32<<20 {
		t.Errorf("%d with %d bytes needed %d MiB", status, size, grown>>20)
	}
}

// The pages have every delivery once, newest first, and the bytes are the ones
// of the whole answer encoded at once.
//
// Task: TASK-0746 AC-03
func TestDeliveryLogIsWholeAndInOrder(t *testing.T) {
	w := newWorld(t)
	c := w.globalHook("server:backup.complete")
	get := func(suffix string) []byte {
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: adminPath(c.ID) + "/deliveries" + suffix, Cookie: w.rootC})
		if res.Status != http.StatusOK || res.Header.Get("Content-Type") != "application/json" || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %v", suffix, res.Status, res.Header)
		}
		return res.Body
	}
	if got := string(get("")); got != `{"data":[],"next_cursor":null}`+"\n" {
		t.Errorf("no delivery: %q", got)
	}
	w.log(c.ID, 25, `'<ü & ' || n`)
	rows, err := w.p.Pool.Query(t.Context(), `SELECT id || ' ' || convert_from(payload, 'UTF8') FROM webhooks.deliveries ORDER BY created_at DESC, id DESC`)
	if err != nil {
		t.Fatal(err)
	}
	want, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(want) != 25 {
		t.Fatalf("%d %v", len(want), err)
	}
	var got []string
	var sizes []int
	for query := "?limit=12"; query != ""; {
		raw := get(query)
		var page struct {
			Data       []webhooks.Delivery `json:"data"`
			NextCursor *string             `json:"next_cursor"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		var again bytes.Buffer
		if err := json.NewEncoder(&again).Encode(page); err != nil || again.String() != string(raw) {
			t.Errorf("%s: %v\n%s\nis not\n%s", query, err, raw, again.String())
		}
		for _, d := range page.Data {
			got = append(got, d.ID+" "+d.Payload)
			if d.State != "sent" || d.StatusCode == nil || *d.SecretVersion != 1 || d.CreatedAt.Location() != time.UTC || d.LastAttemptAt != nil && !d.LastAttemptAt.Equal(d.CreatedAt) {
				t.Errorf("%+v", d)
			}
		}
		sizes = append(sizes, len(page.Data))
		query = ""
		if page.NextCursor != nil {
			query = "?limit=12&cursor=" + *page.NextCursor
		}
	}
	if !slices.Equal(got, want) || !slices.Equal(sizes, []int{12, 12, 1}) {
		t.Errorf("%v %q, want %q", sizes, got, want)
	}
	if !bytes.Contains(get("?limit=25"), []byte(`"next_cursor":null`)) {
		t.Error("a full last page has a next one")
	}
}

// The log holds no connection while its caller works, leaves out what is
// deleted meanwhile and stops with the error of the caller.
//
// Task: TASK-0746 AC-01
func TestDeliveryLogWaitsWithoutAConnection(t *testing.T) {
	w := newWorld(t)
	c := w.globalHook("server:backup.complete")
	w.log(c.ID, 15, `'x'`)
	cfg := w.p.Pool.Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := w.redeliveryService()
	s.Pool = pool
	root := paneltest.Subject(w.root)
	calls := 0
	if _, err := s.Deliveries(t.Context(), root, webhooks.Scope{}, c.ID, webhooks.Page{}, func(webhooks.Delivery) error {
		calls++
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_, err := pool.Exec(ctx, `DELETE FROM webhooks.deliveries WHERE id = 'whd_' || lpad('1', 26, '0')`) // the oldest
		return err
	}); err != nil || calls != 14 {
		t.Errorf("%d deliveries, %v", calls, err)
	}
	stop := errors.New("stop")
	calls = 0
	if _, err := s.Deliveries(t.Context(), root, webhooks.Scope{}, c.ID, webhooks.Page{}, func(webhooks.Delivery) error { calls++; return stop }); !errors.Is(err, stop) || calls != 1 {
		t.Errorf("%v after %d deliveries", err, calls)
	}
}
