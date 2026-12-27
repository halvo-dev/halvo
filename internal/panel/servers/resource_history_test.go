package servers_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

func historyResponse(t *testing.T, p *paneltest.Panel, cookie, path string) servers.ResourceHistory {
	t.Helper()
	res := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: cookie})
	if res.Status != http.StatusOK {
		t.Fatalf("history: %d %s", res.Status, res.Body)
	}
	var out servers.ResourceHistory
	res.JSON(t, &out)
	return out
}

// Task: TASK-0343 AC-01
// Task: TASK-0343 AC-04
func TestResourceHistoryIngestion(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	other := w.p.EnrollNode("foreign-history")
	other.MustHello(t)
	foreign := w.mustCreateOn(other.NodeID)
	start := w.p.Clock.Now()
	feed := func(after time.Duration, cpu uint32, rx, tx, memory uint64, disk *uint64) {
		t.Helper()
		w.p.Clock.Advance(after)
		smp := sample(id, cpu)
		smp.NetworkRxBytes, smp.NetworkTxBytes = rx, tx
		smp.MemoryCurrentBytes, smp.DiskUsedBytes = memory, disk
		if err := w.process(report(w.d.Epoch, w.p.Clock.Now(), smp, sample(foreign, 9999))); err != nil {
			t.Fatal(err)
		}
	}
	disk := uint64(100)
	feed(0, 100, 1000, 2000, 100, &disk)
	path := "/api/client/servers/" + id + "/resources/history?range=1h"
	initial := historyResponse(t, w.p, w.admin, path)
	if len(initial.Points) != 1 || initial.Points[0].RxBytesPerS != 0 || initial.Points[0].TxBytesPerS != 0 {
		t.Fatalf("first observation needs a baseline: %+v", initial.Points)
	}
	disk = 200
	feed(20*time.Second, 2000, 41000, 82000, 200, &disk)
	feed(20*time.Second, 200, 43000, 86000, 300, nil)
	feed(20*time.Second, 300, 10, 20, 400, nil) // reset: zero, never unsigned underflow
	afterReset := historyResponse(t, w.p, w.admin, path)
	if len(afterReset.Points) != 2 || afterReset.Points[1].RxBytesPerS != 0 || afterReset.Points[1].TxBytesPerS != 0 || afterReset.Points[1].DiskBytes != nil {
		t.Fatalf("counter reset: %+v", afterReset.Points)
	}
	feed(30*time.Second, 400, 310, 620, 500, &disk)
	feed(150*time.Second, 500, 300000, 600000, 600, &disk) // absent minutes 2 and 3
	out := historyResponse(t, w.p, w.admin, path)
	if len(out.Points) != 3 {
		t.Fatalf("points: %+v", out.Points)
	}
	first, reset, last := out.Points[0], out.Points[1], out.Points[2]
	if first.CPUPercent != 200 || first.MemoryBytes != 300 || first.DiskBytes == nil || *first.DiskBytes != 200 || first.RxBytesPerS != 2000 || first.TxBytesPerS != 4000 {
		t.Fatalf("minute max/last semantics: %+v", first)
	}
	if reset.RxBytesPerS != 10 || reset.TxBytesPerS != 20 || reset.MemoryBytes != 500 {
		t.Fatalf("rate after reset: %+v", reset)
	}
	if !last.T.Equal(start.Add(4*time.Minute)) || last.RxBytesPerS != 0 || last.TxBytesPerS != 0 {
		t.Fatalf("outage baseline or gap filled: %+v", last)
	}
	// An older sample and an old enrollment epoch must change neither the
	// latest baseline nor a historical peak.
	w.p.Clock.Advance(10 * time.Second)
	if err := w.process(report(w.d.Epoch, start.Add(3*time.Minute), sample(id, 90000))); err != nil {
		t.Fatal(err)
	}
	w.p.Clock.Advance(10 * time.Second)
	if err := w.process(report(w.d.Epoch+1, w.p.Clock.Now(), sample(id, 90000))); err != nil {
		t.Fatal(err)
	}
	out = historyResponse(t, w.p, w.admin, path)
	if len(out.Points) != 3 || out.Points[2].CPUPercent != 50 {
		t.Fatalf("stale report changed history: %+v", out.Points)
	}
	var count int
	if err := w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM servers.resource_history WHERE server_id = $1", foreign).Scan(&count); err != nil || count != 0 {
		t.Fatalf("foreign node history: %d %v", count, err)
	}
}

// One report stores the samples of all its servers at once: every value stays
// with its server, a server listed twice keeps its first entry, and one whose
// stored sample is newer keeps that sample, its history and its flag.
// Task: TASK-0641
func TestResourceReportOfSeveralServers(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	var list []string
	for range 3 {
		list = append(list, w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)}))
	}
	other := w.p.EnrollNode("foreign-samples")
	other.MustHello(t)
	foreign := w.mustCreateOn(other.NodeID)
	send := func(after time.Duration, cpu uint32, pending ...string) {
		t.Helper()
		w.p.Clock.Advance(after)
		var smps []*daemonv1.ServerResources
		for i, id := range []string{list[2], foreign, list[0], list[1], list[0]} {
			n := uint64(i + 1)
			smp := sample(id, cpu+uint32(i)*10)
			smp.MemoryCurrentBytes, smp.NetworkRxBytes, smp.NetworkTxBytes = n, n*1000*uint64(cpu), n*2000*uint64(cpu)
			smp.DiskUsedBytes, smp.QuotaRepairPending = &n, slices.Contains(pending, id)
			if id == list[1] {
				smp.DiskUsedBytes = nil
			}
			smps = append(smps, smp)
		}
		if err := w.process(report(w.d.Epoch, w.p.Clock.Now(), smps...)); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what string, rows map[string]string) {
		t.Helper()
		for id, want := range rows {
			var got string
			if err := w.p.Pool.QueryRow(t.Context(), `SELECT concat_ws(' ', m.sample->>'cpu_usage_percent', h.cpu_percent, h.memory_bytes, coalesce(h.disk_bytes::text, 'null'),
 h.rx_bytes_per_s, h.tx_bytes_per_s, s.quota_repair_pending) FROM servers.servers s JOIN servers.resource_samples m ON m.server_id = s.id
 JOIN servers.resource_history h ON h.server_id = s.id WHERE s.id = $1 ORDER BY h.minute DESC LIMIT 1`, id).Scan(&got); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if got != want {
				t.Errorf("%s: %s, want %s", what, got, want)
			}
		}
	}
	send(0, 100, list[0], list[2])
	want("first report", map[string]string{list[2]: "10 10 1 1 0 0 t", list[0]: "12 12 3 3 0 0 t", list[1]: "13 13 4 null 0 0 f"})
	w.exec(`UPDATE servers.resource_samples SET sampled_at = sampled_at + interval '1 hour' WHERE server_id = $1`, list[0])
	send(time.Minute, 200, list[1])
	want("second report", map[string]string{
		list[2]: "20 20 1 1 1666.6666666666667 3333.3333333333335 f",
		list[0]: "12 12 3 3 0 0 t",
		list[1]: "23 23 4 null 6666.666666666667 13333.333333333334 t",
	})
	var n int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM servers.resource_samples WHERE server_id = $1) + (SELECT count(*) FROM servers.resource_history WHERE server_id = $1)`, foreign).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows for a server of another node (%v), want 0", n, err)
	}
	if n := strings.Count(w.p.Logs.String(), "ServerResources for a server of another node dropped"); n != 2 {
		t.Errorf("%d log lines for a server of another node in two reports, want 2", n)
	}
}

// Task: TASK-0343 AC-03
// Task: TASK-0343 AC-04
func TestResourceHistoryWindows(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	base := "/api/client/servers/" + id + "/resources/history"
	empty := historyResponse(t, w.p, w.admin, base+"?range=24h")
	if empty.Points == nil || len(empty.Points) != 0 {
		t.Fatalf("empty observations: %+v", empty)
	}
	w.exec(`INSERT INTO servers.resource_history (server_id, minute, cpu_percent, memory_bytes, disk_bytes, rx_bytes_per_s, tx_bytes_per_s)
		SELECT $1, m, 25.5, 123, 456, 7.5, 8.5 FROM generate_series($2::timestamptz - interval '25 hours', $2::timestamptz + interval '1 minute', interval '1 minute') m`, id, w.p.Clock.Now())
	var rowBytes, relationBytes, storedRows int64
	if err := w.p.Pool.QueryRow(context.Background(), `SELECT max(pg_column_size(h)), pg_total_relation_size('servers.resource_history'), count(*) FROM servers.resource_history h`).Scan(&rowBytes, &relationBytes, &storedRows); err != nil {
		t.Fatal(err)
	}
	t.Logf("PostgreSQL storage: %d bytes/tuple, %d bytes table+indexes for %d rows", rowBytes, relationBytes, storedRows)
	for _, window := range []struct {
		name   string
		points int
	}{{"1h", 60}, {"6h", 360}, {"24h", 1440}} {
		out := historyResponse(t, w.p, w.admin, base+"?range="+window.name)
		if len(out.Points) != window.points || out.IntervalSeconds != 60 || !out.Points[0].T.Equal(out.From) || !out.Points[len(out.Points)-1].T.Equal(out.To.Add(-time.Minute)) {
			t.Fatalf("%s: %d points, [%s,%s)", window.name, len(out.Points), out.From, out.To)
		}
		if out.Limits.CPUPercent == nil || *out.Limits.CPUPercent != 100 || out.Limits.MemoryBytes == nil || *out.Limits.MemoryBytes != 1024<<20 || out.Limits.DiskBytes == nil || *out.Limits.DiskBytes != 1024<<20 {
			t.Fatalf("limits: %+v", out.Limits)
		}
	}
	w.exec(`UPDATE servers.servers SET unlimited_cpu = true, unlimited_disk = true WHERE id = $1`, id)
	out := historyResponse(t, w.p, w.admin, base+"?range=1h")
	if out.Limits.CPUPercent != nil || out.Limits.DiskBytes != nil || out.Limits.MemoryBytes == nil {
		t.Fatalf("unlimited limits: %+v", out.Limits)
	}
	for _, query := range []string{"?range=2h", "?range=1H", "?range=", ""} {
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: base + query, Cookie: w.admin})
		// The generated router rejects a missing required query as 400;
		// the service rejects an unknown enum as 422 with /range.
		if res.Status != http.StatusBadRequest && res.Status != http.StatusUnprocessableEntity {
			t.Fatalf("range %q: %d %s", query, res.Status, res.Body)
		}
	}
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO servers.resource_history VALUES ($1, $2, 0, 0, 0, 0, 0)`, id, w.p.Clock.Now().Add(time.Second)); err == nil {
		t.Fatal("accepted an unaligned minute")
	}
	if _, err := w.p.Pool.Exec(context.Background(), `INSERT INTO servers.resource_history VALUES ($1, $2, 0, 0, 0, 0, 0)`, ids.New(ids.Server), w.p.Clock.Now()); err == nil {
		t.Fatal("accepted an orphaned history row")
	}
}

// Task: TASK-0343 AC-03
// Task: TASK-0343 AC-04
func TestResourceHistoryPermissions(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	id := w.ownedServer(nil)
	reader, readerCookie := w.user("history-reader")
	denied, deniedCookie := w.user("history-no-console")
	_, strangerCookie := w.user("history-stranger")
	w.member(id, reader, "server.details.read", "server.console.read")
	w.member(id, denied, "server.details.read")
	path := w.clientPath(id, "/resources/history?range=1h")
	for _, check := range []struct {
		name, cookie string
		status       int
	}{{"owner", w.ownerSession, 200}, {"reader", readerCookie, 200}, {"without console", deniedCookie, 403}, {"stranger", strangerCookie, 404}, {"anonymous", "", 401}} {
		res := w.do(check.cookie, http.MethodGet, path, nil)
		if res.Status != check.status {
			t.Errorf("%s: %d %s", check.name, res.Status, res.Body)
		}
	}
	w.exec(`UPDATE infra.nodes SET maintenance_mode = true, last_seen_at = NULL WHERE id = $1`, w.d.NodeID)
	historyResponse(t, w.p, w.ownerSession, path)
	adminPath := w.adminPath(id, "/resources/history?range=1h")
	historyResponse(t, w.p, w.admin, adminPath)
	wantStatus(t, "owner application", w.do(w.ownerSession, http.MethodGet, adminPath, nil), http.StatusForbidden, "forbidden")
}

// Task: TASK-0343 AC-01
// Task: TASK-0343 AC-04
func TestResourceHistoryRollsBackWithSample(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	id := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	tx, err := w.p.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = w.p.App.Servers.ApplyReportServers(context.Background(), tx, w.d.NodeID, report(w.d.Epoch, w.p.Clock.Now(), sample(id, 100)).GetResourceReport())
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"servers.resource_history", "servers.resource_samples"} {
		var count int
		// The table names are fixed test constants, never user input.
		if err := w.p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table+" WHERE server_id = $1", id).Scan(&count); err != nil || count != 0 {
			t.Fatalf("rollback %s: %d %v", table, count, err)
		}
	}
}

// Task: TASK-0343 AC-01
// Task: TASK-0343 AC-04
func TestResourceHistorySampleBounds(t *testing.T) {
	for _, metric := range []string{"memory", "disk"} {
		t.Run(metric, func(t *testing.T) {
			smp := sample(ids.New(ids.Server), 100)
			overflow := uint64(1 << 63)
			if metric == "memory" {
				smp.MemoryCurrentBytes = overflow
			} else {
				smp.DiskUsedBytes = &overflow
			}
			if err := servers.ValidateReport(report(1, paneltest.Epoch, smp).GetResourceReport()); err == nil {
				t.Fatal("accepted an overflowing history byte count")
			}
		})
	}
	// Counters stay unsigned: even the largest counter can be persisted
	// as the next JSON baseline without converting it to PostgreSQL bigint.
	smp := sample(ids.New(ids.Server), 100)
	smp.NetworkRxBytes, smp.NetworkTxBytes = ^uint64(0), ^uint64(0)
	accepted := report(1, paneltest.Epoch, smp).GetResourceReport()
	if err := servers.ValidateReport(accepted); err != nil {
		t.Fatalf("unsigned counters: %v", err)
	}
}
