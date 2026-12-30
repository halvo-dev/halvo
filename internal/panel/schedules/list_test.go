package schedules_test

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

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/schedules"
)

// largestTask is a backup task with many patterns.
func largestTask(t *testing.T, seq int) string {
	t.Helper()
	patterns := make([]string, 126)
	for i := range patterns {
		patterns[i] = strings.Repeat("<", 512)
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(task(seq, "backup", map[string]any{"backup": map[string]any{"ignored": patterns}}, 0, false)); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(b.String())
}

// A long list needs little memory.
//
// Task: TASK-0733 AC-01 (S-07)
func TestLargestListNeedsLittleMemory(t *testing.T) {
	w := setup(t)
	first := w.save("0 0 * * *", []any{})
	for seq := range 10 {
		if res := w.request(w.cookie, http.MethodPost, "/"+first.ID+"/tasks", largestTask(t, seq+1)); res.Status != http.StatusCreated {
			t.Fatalf("task %d: %d %.300s", seq+1, res.Status, res.Body)
		}
	}
	// The other 19 are copies.
	w.exec(`INSERT INTO schedules.schedules SELECT (jsonb_populate_record(s, jsonb_build_object('id', 'sch_' || lpad(n::text, 26, '0')))).* FROM schedules.schedules s, generate_series(1, 19) n`)
	w.exec(`INSERT INTO schedules.tasks SELECT (jsonb_populate_record(t, jsonb_build_object('id', 'tsk_' || lpad((n * 100 + t.sequence)::text, 26, '0'), 'schedule_id', 'sch_' || lpad(n::text, 26, '0')))).* FROM schedules.tasks t, generate_series(1, 19) n`)
	status, size, grown := w.p.HeapOf(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + w.server + "/schedules", Cookie: w.cookie})
	t.Logf("%d MiB answered with %d MiB", size>>20, grown>>20)
	if status != http.StatusOK || size < 70<<20 || grown > 40<<20 {
		t.Errorf("%d with %d bytes needed %d MiB", status, size, grown>>20)
	}
}

// The answer is the one of every schedule by itself, oldest first.
//
// Task: TASK-0733 AC-02 AC-03
func TestListIsWholeAndInOrder(t *testing.T) {
	w := setup(t)
	if res := w.request(w.cookie, http.MethodGet, "", nil); res.Status != http.StatusOK || string(res.Body) != "{\"data\":[]}\n" {
		t.Errorf("no schedule: %d %q", res.Status, res.Body)
	}
	var want []string
	for i := range 5 {
		tasks := []any{}
		for seq := range i {
			tasks = append(tasks, command(seq+1, "say <"+strings.Repeat("x", seq), seq, true))
		}
		one := w.request(w.cookie, http.MethodGet, "/"+w.save("0 0 * * *", tasks).ID, nil)
		want = append(want, strings.TrimSpace(string(one.Body)))
	}
	res := w.request(w.cookie, http.MethodGet, "", nil)
	if got := `{"data":[` + strings.Join(want, ",") + "]}\n"; res.Status != http.StatusOK || string(res.Body) != got || res.Header.Get("Content-Type") != "application/json" || res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("%d %v\n got %s\nwant %s", res.Status, res.Header, res.Body, got)
	}
}

// List holds no connection while its caller works, leaves out what is deleted
// meanwhile and stops with the error of the caller.
//
// Task: TASK-0733 AC-01 AC-02
func TestListWaitsWithoutAConnection(t *testing.T) {
	w := setup(t)
	var all []string
	for range 5 {
		all = append(all, w.save("0 0 * * *", []any{power(1, "start", 0, false)}).ID)
	}
	cfg := w.p.Pool.Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s := *w.s
	s.Pool = pool
	var got []string
	err = s.List(t.Context(), w.sub, w.server, func(v schedules.Schedule) error {
		got = append(got, v.ID)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_, err := pool.Exec(ctx, `DELETE FROM schedules.schedules WHERE id = $1`, all[4])
		return err
	})
	if err != nil || !slices.Equal(got, all[:4]) {
		t.Errorf("%v %v, want %v", got, err, all[:4])
	}
	stop, calls := errors.New("stop"), 0
	if err := s.List(t.Context(), w.sub, w.server, func(schedules.Schedule) error { calls++; return stop }); !errors.Is(err, stop) || calls != 1 {
		t.Errorf("%v after %d schedules", err, calls)
	}
}
