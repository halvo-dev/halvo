package main

import (
	"strings"
	"testing"
	"time"
)

// TASK-0284: the harness reports where a daemon update's time goes.
func TestParseDaemonTimeline(t *testing.T) {
	out := `=== update-state.json
{"schema":1,"run_id":"upd_1","phase":"UPDATE_PHASE_SUCCEEDED","started_at":"2026-11-30T22:20:30Z","updated_at":"2026-11-30T22:21:12Z","restarted_at":"2026-11-30T22:20:38Z","check_deadline":"2026-11-30T22:25:38Z"}
=== update-reconnect.json
{"run_id":"upd_1","version":"0.91.6","at":"2026-11-30T22:20:41Z","seen":"2026-11-30T22:21:11Z","pid":42}
`
	tl, err := parseDaemonTimeline(out, "upd_1")
	if err != nil {
		t.Fatal(err)
	}
	want := "daemon timeline (downloaded package): fetch -, verify+install -, restart +8s, reconnect +11s, ready (doctor) -, result +42s (UPDATE_PHASE_SUCCEEDED), reconnect deadline +5m8s; apply until ready -"
	if got := tl.String(); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	// A daemon that never reconnected has no marker of this run.
	tl, err = parseDaemonTimeline(strings.Replace(out, `"run_id":"upd_1","version"`, `"run_id":"upd_0","version"`, 1), "upd_1")
	if err != nil || !tl.Reconnected.IsZero() || !strings.Contains(tl.String(), "reconnect -,") {
		t.Fatalf("other run's marker: %v %v", tl, err)
	}
	// TASK-0291: a pre-staged run with its fetch, install and ready times.
	staged := strings.Replace(out, `"restarted_at"`, `"prestaged":true,"fetched_at":"2026-11-30T22:20:31Z","installed_at":"2026-11-30T22:20:34Z","ready_at":"2026-11-30T22:20:42Z","restarted_at"`, 1)
	tl, err = parseDaemonTimeline(staged, "upd_1")
	want = "daemon timeline (pre-staged package): fetch +1s, verify+install +4s, restart +8s, reconnect +11s, ready (doctor) +12s, result +42s (UPDATE_PHASE_SUCCEEDED), reconnect deadline +5m8s; apply until ready 12s"
	if err != nil || tl.String() != want {
		t.Fatalf("pre-staged: %v\ngot  %s\nwant %s", err, tl.String(), want)
	}
	if _, err := parseDaemonTimeline(out, "upd_2"); err == nil {
		t.Fatal("another run's state was accepted")
	}
	if _, err := parseDaemonTimeline("=== update-state.json\n\n=== update-reconnect.json\n\n", "upd_1"); err == nil {
		t.Fatal("a missing state was accepted")
	}
}

// TASK-0291: the panel helper's journal lines give the panel update's
// step timeline and the time until the panel answers again.
func TestParsePanelTimeline(t *testing.T) {
	out := `2026-12-01T10:00:00.000000+00:00 vm halvo[1]: halvo update: run upd_2 step preflight
2026-12-01T10:00:00.100000+00:00 vm halvo[1]: halvo update: run upd_1 step preflight
2026-12-01T10:00:00.400000+00:00 vm halvo[1]: halvo update: run upd_1 uses the pre-staged package 1.2.0
2026-12-01T10:00:00.500000+00:00 vm halvo[1]: halvo update: run upd_1 verified the package (signed manifest, size, SHA-256)
2026-12-01T10:00:00.600000+00:00 vm halvo[1]: halvo update: run upd_1 step maintenance_on
2026-12-01T10:00:03.100000+00:00 vm halvo[1]: halvo update: run upd_1 step install
2026-12-01T10:00:05.100000+00:00 vm halvo[1]: halvo update: run upd_1 step migrate
2026-12-01T10:00:06.100000+00:00 vm halvo[1]: halvo update: run upd_1 step restart
2026-12-01T10:00:06.600000+00:00 vm halvo[1]: halvo update: run upd_1 step health
2026-12-01T10:00:08.100000+00:00 vm halvo[1]: halvo update: run upd_1 ready: 1.2.0 answers
2026-12-01T10:00:08.200000+00:00 vm halvo[1]: halvo update: run upd_1 step check
`
	tl, err := parsePanelTimeline(out, "upd_1")
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 12, 1, 9, 59, 59, 0, time.UTC)
	got := tl.String(created)
	want := "panel timeline (pre-staged package): preflight +0s, pre-staged package +300ms, verified +400ms, maintenance_on +500ms, install +3s, migrate +5s, restart +6s, health +6.5s, ready +8s, check +8.1s; helper start until the panel answers 8s, request until the helper starts 1.1s, request until the panel answers 9.1s"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if _, err := parsePanelTimeline(out, "upd_3"); err == nil {
		t.Fatal("another run's lines were accepted")
	}
}

// TASK-0301: a run that joined the running pre-stage starts its timeline
// at the join, so the request's wait before the helper stays visible.
func TestParsePanelTimelineJoinedPrestage(t *testing.T) {
	out := `2026-12-01T10:00:01.000000+00:00 vm halvo[1]: halvo update: run upd_1 joins the pre-stage of 1.2.0
2026-12-01T10:00:01.000100+00:00 vm halvo[1]: halvo update: run upd_1 step preflight
2026-12-01T10:00:04.000000+00:00 vm halvo[1]: halvo update: run upd_1 uses the pre-staged package 1.2.0
2026-12-01T10:00:09.000000+00:00 vm halvo[1]: halvo update: run upd_1 ready: 1.2.0 answers
`
	tl, err := parsePanelTimeline(out, "upd_1")
	if err != nil {
		t.Fatal(err)
	}
	got := tl.String(time.Date(2026, 12, 1, 10, 0, 0, 750000000, time.UTC))
	want := "panel timeline (pre-staged package): joins the pre-stage +0s, preflight +0s, pre-staged package +3s, ready +8s; helper start until the panel answers 8s, request until the helper starts 300ms, request until the panel answers 8.3s"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
