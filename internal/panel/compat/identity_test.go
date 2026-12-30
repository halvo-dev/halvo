package compat_test

import (
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// What exists gets its numbers when the panel starts, and when the API is
// switched on; nothing gets one while it is switched off.
//
// Task: TASK-0527 AC-06 (SPEC-0016 D14)
func TestNumbersOfAPanel(t *testing.T) {
	p := newPanel(t, paneltest.Options{Workers: 1})
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := p.Pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	jobs := func(state string) int {
		return count("SELECT count(*) FROM river_job WHERE kind = 'compat.sync_ids' AND state::text = $1", state)
	}
	paneltest.Eventually(t, 30*time.Second, "the job of the start", func() bool { return jobs("completed") == 1 })

	p.set(map[string]any{"compat.enabled": false})
	paneltest.Eventually(t, 30*time.Second, "the job after the API was switched off", func() bool { return jobs("completed") == 2 })
	later := p.CreateUser("later", false)
	p.exec("INSERT INTO river_job (kind, args, max_attempts, queue, state) VALUES ('compat.sync_ids', '{}', 1, 'default', 'available')")
	paneltest.Eventually(t, 30*time.Second, "a job while the API is off", func() bool { return jobs("completed") == 3 })
	number := "SELECT coalesce((SELECT legacy_id FROM compat.legacy_ids WHERE kind = 'user' AND native_id = $1 AND retired_at IS NULL), 0)"
	if n := count(number, later.ID); n != 0 {
		t.Errorf("a user got the number %d while the API is off", n)
	}
	p.set(map[string]any{"compat.enabled": true})
	paneltest.Eventually(t, 30*time.Second, "the numbers after the API was switched on", func() bool { return count(number, later.ID) == 2 })
	if n := count(number, p.root.ID); n != 1 {
		t.Errorf("the first user has the number %d", n)
	}
	if n := jobs("completed"); n > 4 {
		t.Errorf("%d jobs ran", n)
	}
}
