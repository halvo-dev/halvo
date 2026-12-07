package servers_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0004 AC-26: Hello v1.3 facts are stored and served to admins; v1.2
// is a conflict; UNSPECIFIED enums, duplicate check IDs and malformed
// topologies are rejected; Enroll below 2048 MiB fails with
// host_requirement_failed; a later Hello below it marks the memory check
// failed and refuses memory admissions.
// AC: SPEC-0004 AC-26
func TestHelloFacts(t *testing.T) {
	t.Parallel()
	p := paneltest.New(t, paneltest.Options{})
	admin := p.Login(p.CreateUser("root", true))
	d := p.EnrollNode("facts")
	get := func() map[string]any {
		var n map[string]any
		p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + d.NodeID, Cookie: admin}).JSON(t, &n)
		return n
	}
	before := get()
	for _, k := range []string{"disk_quota_mode", "userland_proxy", "transparent_huge_pages", "checks"} {
		if v, ok := before[k]; ok && v != nil {
			t.Fatalf("%s before the first v1.3 Hello: %v", k, v)
		}
	}
	if st, _ := before["settings"].(map[string]any); st["memory_reserve_mib"] != float64(1024) || st["reserved_shared_cores"] != float64(1) {
		t.Fatalf("default settings: %v", before["settings"])
	}
	sys := paneltest.System()
	sys.LegacyVolumeCount = 2
	sep := true
	sys.DockerDataRootSeparate = &sep
	d.SystemInfo = sys
	d.MustHello(t)
	n := get()
	want := map[string]any{"disk_quota_mode": "project_quota", "userland_proxy": "disabled", "transparent_huge_pages": "madvise",
		"cpu_burst_supported": true, "legacy_volume_count": float64(2), "docker_data_root_separate": true}
	for k, v := range want {
		if n[k] != v {
			t.Fatalf("%s = %v, want %v", k, n[k], v)
		}
	}
	if cores, _ := n["cpu_cores"].([]any); len(cores) != 4 {
		t.Fatalf("cpu_cores: %v", n["cpu_cores"])
	}
	if checks, _ := n["checks"].([]any); len(checks) != 1 {
		t.Fatalf("checks: %v", n["checks"])
	}

	bad := map[string]func(s *daemonv1.SystemInfo){
		"unspecified quota mode": func(s *daemonv1.SystemInfo) { s.DiskQuotaMode = 0 },
		"unspecified proxy":      func(s *daemonv1.SystemInfo) { s.UserlandProxy = 0 },
		"unspecified THP":        func(s *daemonv1.SystemInfo) { s.TransparentHugePages = 0 },
		"duplicate check": func(s *daemonv1.SystemInfo) {
			s.Checks = append(s.Checks, &daemonv1.NodeCheck{Id: daemonv1.NodeCheckId_NODE_CHECK_ID_MEMORY, Status: daemonv1.CheckStatus_CHECK_STATUS_OK})
		},
		"unspecified check id": func(s *daemonv1.SystemInfo) {
			s.Checks = []*daemonv1.NodeCheck{{Status: daemonv1.CheckStatus_CHECK_STATUS_OK}}
		},
		"unspecified check status": func(s *daemonv1.SystemInfo) {
			s.Checks = []*daemonv1.NodeCheck{{Id: daemonv1.NodeCheckId_NODE_CHECK_ID_CGROUP}}
		},
		"core index gap":    func(s *daemonv1.SystemInfo) { s.CpuCores[1].Index = 5 },
		"core without cpus": func(s *daemonv1.SystemInfo) { s.CpuCores[0].LogicalCpus = nil },
		"cpu in two cores":  func(s *daemonv1.SystemInfo) { s.CpuCores[1].LogicalCpus = []uint32{0} },
		"33 checks": func(s *daemonv1.SystemInfo) {
			for range 33 {
				s.Checks = append(s.Checks, &daemonv1.NodeCheck{Id: daemonv1.NodeCheckId_NODE_CHECK_ID_CGROUP, Status: daemonv1.CheckStatus_CHECK_STATUS_OK})
			}
		},
		"257 cores": func(s *daemonv1.SystemInfo) {
			s.CpuCores = nil
			for i := range uint32(257) {
				s.CpuCores = append(s.CpuCores, &daemonv1.CpuCore{Index: i, LogicalCpus: []uint32{i}})
			}
		},
	}
	for name, mut := range bad {
		s := paneltest.System()
		mut(s)
		d.SystemInfo = s
		_, err := d.Hello(nil, nil)
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	d.SystemInfo = nil
	_, err := d.Client().Hello(context.Background(), &daemonv1.HelloRequest{Version: "t", ContractVersion: "v1.2", EnrollmentEpoch: d.Epoch, System: paneltest.System()})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || paneltest.ErrorCode(err) != "conflict" {
		t.Fatalf("v1.2 Hello: %v", err)
	}

	// D69: Enroll below 2048 MiB is refused and leaves the token usable.
	_, tok := p.CreateNode("small")
	_, err = p.EnrollClient().Enroll(context.Background(), &daemonv1.EnrollRequest{EnrollmentToken: tok.Reveal(),
		NodePublicKey: make([]byte, 32), Version: "t", ContractVersion: paneltest.ContractVersion,
		System: &daemonv1.SystemInfo{MemoryBytes: 2047 << 20}})
	if paneltest.ErrorCode(err) != "host_requirement_failed" {
		t.Fatalf("enroll with 2047 MiB: %v", err)
	}
	if _, _, err := p.EnrollWith(tok); err != nil {
		t.Fatalf("token consumed by the refused enrollment: %v", err)
	}
	// A later Hello below 2048 MiB: memory check failed, admissions refused.
	small := paneltest.System()
	small.MemoryBytes = 1024 << 20
	d.SystemInfo = small
	d.MustHello(t)
	n = get()
	found := false
	for _, c := range n["checks"].([]any) {
		m := c.(map[string]any)
		if m["id"] == "memory" {
			found = m["status"] == "failed"
		}
	}
	if !found {
		t.Fatalf("memory check not failed: %v", n["checks"])
	}
	res := p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/servers", Cookie: admin, Body: map[string]any{
		"name": "x", "node_id": d.NodeID, "egg": "halvo-test-server", "limits": limits(128, 10, 256)}})
	wantStatus(t, "create on a 1 GiB node", res, http.StatusConflict, "node_capacity_exceeded")
}

func report(epoch uint64, at time.Time, servers ...*daemonv1.ServerResources) *daemonv1.ConnectRequest {
	return &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_ResourceReport{ResourceReport: &daemonv1.ResourceReport{
		SampledAt: timestamppb.New(at), Epoch: epoch, Servers: servers,
		Node: &daemonv1.NodeResources{CpuPressureAvg10Permille: 125, CpuPressureAvg60Permille: 50, MemoryAvailableBytes: 1 << 30,
			DataCapacityBytes: 10 << 30, DataFreeBytes: 6 << 30, DataCommittedBytes: 1 << 30},
	}}}
}

func sample(serverID string, cpuPermille uint32) *daemonv1.ServerResources {
	used := uint64(100 << 20)
	return &daemonv1.ServerResources{ServerId: serverID, WindowSeconds: 30, CpuUsagePermille: cpuPermille, CpuThrottledPermille: 250,
		CpuThrottledUs: 4500, MemoryCurrentBytes: 512 << 20, MemoryMaxBytes: 1 << 30, OomKills: 1, DiskUsedBytes: &used,
		DiskQuotaBytes: 1 << 30, DiskState: daemonv1.DiskState_DISK_STATE_OK, DiskSource: daemonv1.DiskSource_DISK_SOURCE_QUOTA,
		CpuBurst: daemonv1.CpuBurstState_CPU_BURST_STATE_ENABLED}
}

// SPEC-0004 AC-27, S-04, S-07: the latest sample per server and node in one
// transaction; other nodes' servers and old epochs change nothing; more
// than one report per 10 s is dropped; oversized reports are rejected;
// Server.resources is visible to the owner, Node.usage only to admins.
// AC: SPEC-0004 AC-27
func TestResourceReports(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	owner := w.p.CreateUser("owner", false)
	id := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024), "owner_id": owner.ID})
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	foreign := w.mustCreateOn(other.NodeID)
	epoch := w.d.Epoch
	now := w.p.Clock.Now()

	if err := w.process(report(epoch, now, sample(id, 1500), sample(foreign, 900))); err != nil {
		t.Fatal(err)
	}
	srv := w.server(id)
	r, _ := srv["resources"].(map[string]any)
	if r == nil || r["cpu_usage_percent"] != float64(150) || r["cpu_throttled_percent"] != float64(25) || r["cpu_throttled_ms"] != float64(4) ||
		r["disk_state"] != "ok" || r["disk_source"] != "quota" || r["cpu_burst"] != "enabled" {
		t.Fatalf("resources: %v", srv["resources"])
	}
	var fs *string
	_ = w.p.Pool.QueryRow(context.Background(), "SELECT sample::text FROM servers.resource_samples WHERE server_id = $1", foreign).Scan(&fs)
	if fs != nil {
		t.Fatal("a sample of another node's server was stored")
	}
	if u, _ := w.node()["usage"].(map[string]any); u == nil || u["cpu_pressure_avg10"] != 12.5 || u["data_capacity_bytes"] != float64(10<<30) {
		t.Fatalf("usage: %v", w.node()["usage"])
	}
	// Within 10 s: dropped.
	w.p.Clock.Advance(5 * time.Second)
	if err := w.process(report(epoch, now.Add(5*time.Second), sample(id, 100))); err != nil {
		t.Fatal(err)
	}
	if got := w.server(id)["resources"].(map[string]any)["cpu_usage_percent"]; got != float64(150) {
		t.Fatalf("report within 10 s applied: %v", got)
	}
	// An old epoch: dropped, nothing changes.
	w.p.Clock.Advance(10 * time.Second)
	if err := w.process(report(epoch+7, now.Add(15*time.Second), sample(id, 100))); err != nil {
		t.Fatal(err)
	}
	if got := w.server(id)["resources"].(map[string]any)["cpu_usage_percent"]; got != float64(150) {
		t.Fatalf("report of another epoch applied: %v", got)
	}
	if err := w.process(report(epoch, now.Add(16*time.Second), sample(id, 100))); err != nil {
		t.Fatal(err)
	}
	if got := w.server(id)["resources"].(map[string]any)["cpu_usage_percent"]; got != float64(10) {
		t.Fatalf("later report not applied: %v", got)
	}
	// Visibility: the owner sees Server.resources, not Node.usage.
	oc := w.p.Login(owner)
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/servers/" + id, Cookie: oc})
	if res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"cpu_usage_percent"`) {
		t.Fatalf("owner: %d %s", res.Status, res.Body)
	}
	wantStatus(t, "owner reads the node", w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/nodes/" + w.d.NodeID, Cookie: oc}), http.StatusForbidden, "forbidden")

	// S-07: an invalid report (> 100 servers, > 64 KiB, UNSPECIFIED, a
	// zero-width window) is dropped: nothing changes and the link stays up;
	// the error is logged once per node and minute.
	stored := func() string { return w.server(id)["resources"].(map[string]any)["sampled_at"].(string) }
	before := stored()
	many := make([]*daemonv1.ServerResources, 101)
	for i := range many {
		many[i] = sample(id, 1)
	}
	big := sample(id, 1)
	big.ServerId = strings.Repeat("x", 70<<10)
	unspecified := sample(id, 1)
	unspecified.DiskState = 0
	zero := sample(id, 1)
	zero.WindowSeconds = 0
	// A minute after the old-epoch drop above, which used the log slot.
	w.p.Clock.Advance(70 * time.Second)
	at := w.p.Clock.Now()
	logs := strings.Count(w.p.Logs.String(), "invalid ResourceReport dropped")
	for name, r := range map[string]*daemonv1.ConnectRequest{
		"101 servers": report(epoch, at, many...), "over 64 KiB": report(epoch, at, big),
		"unspecified disk state": report(epoch, at, unspecified), "window_seconds 0": report(epoch, at, zero),
	} {
		if err := w.process(r); err != nil {
			t.Fatalf("%s closed the link: %v", name, err)
		}
	}
	if got := stored(); got != before {
		t.Fatalf("an invalid report was applied: %s → %s", before, got)
	}
	if n := strings.Count(w.p.Logs.String(), "invalid ResourceReport dropped") - logs; n != 1 {
		t.Fatalf("%d log lines for four invalid reports in one minute, want 1", n)
	}
	// The link still works: a valid report is applied, and a minute later the
	// next invalid one is logged again with the count.
	if err := w.process(report(epoch, at, sample(id, 300))); err != nil {
		t.Fatal(err)
	}
	if got := w.server(id)["resources"].(map[string]any)["cpu_usage_percent"]; got != float64(30) {
		t.Fatalf("valid report after invalid ones: %v", got)
	}
	w.p.Clock.Advance(time.Minute)
	if err := w.process(report(epoch, w.p.Clock.Now(), zero)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.p.Logs.String(), `"dropped":4`) {
		t.Fatalf("count of the throttled drops not logged:\n%s", w.p.Logs.String())
	}
	// Review minors 1 and 2: old-epoch and future reports are dropped through
	// the same throttled log, and a future sample never blocks later ones.
	w.p.Clock.Advance(time.Minute)
	before = stored()
	future := w.p.Clock.Now().Add(time.Hour)
	for range 5 {
		if err := w.process(report(epoch+1, w.p.Clock.Now(), sample(id, 1))); err != nil {
			t.Fatal(err)
		}
		if err := w.process(report(epoch, future, sample(id, 1))); err != nil {
			t.Fatal(err)
		}
	}
	if got := stored(); got != before {
		t.Fatalf("an old-epoch or future report was applied: %s", got)
	}
	if strings.Contains(w.p.Logs.String(), "ResourceReport of another enrollment epoch dropped") {
		t.Fatal("unthrottled old-epoch warning")
	}
	if err := w.process(report(epoch, w.p.Clock.Now(), sample(id, 500))); err != nil {
		t.Fatal(err)
	}
	if got := w.server(id)["resources"].(map[string]any)["cpu_usage_percent"]; got != float64(50) {
		t.Fatalf("report after the future one: %v", got)
	}
	// Other malformed messages still close the stream.
	if err := w.process(&daemonv1.ConnectRequest{}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("empty message: %v", err)
	}
}

// mustCreateOn creates a ready server on another node.
func (w *rw) mustCreateOn(nodeID string) string {
	w.t.Helper()
	id, _ := w.p.CreateServer(w.admin, nodeID, "")
	w.exec("UPDATE servers.servers SET provisioning = 'ready', runtime_state = 'offline' WHERE id = $1", id)
	return id
}

// SPEC-0004 AC-60 (panel part), D74: Hello's AppliedResources and
// MigrationStatus (one per server, other nodes' servers and duplicates
// dropped, at most 100) reach Server.applied_resources (always present),
// Server.storage_migration and Node.migrations; a report carries running
// migrations.
// AC: SPEC-0004 AC-60
func TestAppliedResourcesAndMigrations(t *testing.T) {
	t.Parallel()
	w := newRW(t, nil, paneltest.Options{})
	a := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	b := w.mustCreate(map[string]any{"limits": limits(1024, 100, 1024)})
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	foreign := w.mustCreateOn(other.NodeID)

	// Before any report: present with storage facts of the node, no container.
	ar := w.server(a)["applied_resources"].(map[string]any)
	if ar["container"] != nil || ar["disk_quota_mode"] != "project_quota" || len(ar["config_hash"].(string)) != 64 {
		t.Fatalf("unreported applied_resources: %v", ar)
	}
	run := running(a, 1024, 100, daemonv1.CpuMode_CPU_MODE_SHARED)
	dup := running(a, 4096, 400, daemonv1.CpuMode_CPU_MODE_SHARED)
	total := uint64(1000)
	w.mustHello(func(r *daemonv1.HelloRequest) {
		r.AppliedResources = []*daemonv1.AppliedResources{run, dup, applied(b), applied(foreign)}
		r.Migrations = []*daemonv1.MigrationStatus{
			{ServerId: b, Phase: daemonv1.MigrationPhase_MIGRATION_PHASE_COPYING, ProgressPermille: 400, BytesDone: 400, BytesTotal: &total, UpdatedAt: timestamppb.Now()},
			{ServerId: foreign, Phase: daemonv1.MigrationPhase_MIGRATION_PHASE_FAILED, ErrorCode: "disk_usage_above_limit", UpdatedAt: timestamppb.Now()},
		}
	})
	ar = w.server(a)["applied_resources"].(map[string]any)
	if c, _ := ar["container"].(map[string]any); c == nil || c["id"] != "c0ffee" || ar["memory_mib"] != float64(1024) || ar["cpu_percent"] != float64(100) {
		t.Fatalf("running applied_resources (the duplicate must be dropped): %v", ar)
	}
	br := w.server(b)
	if br["applied_resources"].(map[string]any)["container"] != nil || br["applied_resources"].(map[string]any)["disk_mib"] != float64(1024) {
		t.Fatalf("stopped applied_resources: %v", br["applied_resources"])
	}
	if m, _ := br["storage_migration"].(map[string]any); m == nil || m["phase"] != "copying" || m["bytes_total"] != float64(1000) {
		t.Fatalf("storage_migration: %v", br["storage_migration"])
	}
	var raw *string
	_ = w.p.Pool.QueryRow(context.Background(), "SELECT applied_resources::text FROM servers.servers WHERE id = $1", foreign).Scan(&raw)
	if raw != nil {
		t.Fatal("AppliedResources of another node's server stored")
	}
	if migs, _ := w.node()["migrations"].([]any); len(migs) != 1 {
		t.Fatalf("Node.migrations: %v", w.node()["migrations"])
	}
	// The next Hello without migrations clears them.
	w.mustHello(nil)
	if m := w.server(b)["storage_migration"]; m != nil {
		t.Fatalf("storage_migration after the migration ended: %v", m)
	}
	// A report carries running migrations.
	rep := report(w.d.Epoch, w.p.Clock.Now())
	rep.GetResourceReport().Migrations = []*daemonv1.MigrationStatus{{ServerId: a, Phase: daemonv1.MigrationPhase_MIGRATION_PHASE_SIZED, UpdatedAt: timestamppb.Now()}}
	if err := w.process(rep); err != nil {
		t.Fatal(err)
	}
	if m, _ := w.server(a)["storage_migration"].(map[string]any); m == nil || m["phase"] != "sized" {
		t.Fatalf("report migration: %v", w.server(a)["storage_migration"])
	}
	// Bounds and enums.
	for name, mut := range map[string]func(r *daemonv1.HelloRequest){
		"101 applied": func(r *daemonv1.HelloRequest) {
			for range 101 {
				r.AppliedResources = append(r.AppliedResources, applied(a))
			}
		},
		"unspecified cpu mode": func(r *daemonv1.HelloRequest) {
			x := applied(a)
			x.CpuMode = 0
			r.AppliedResources = []*daemonv1.AppliedResources{x}
		},
		"unspecified quota mode": func(r *daemonv1.HelloRequest) {
			x := applied(a)
			x.DiskQuotaMode = 0
			r.AppliedResources = []*daemonv1.AppliedResources{x}
		},
		"bad hash": func(r *daemonv1.HelloRequest) {
			x := applied(a)
			x.ConfigHash = "zz"
			r.AppliedResources = []*daemonv1.AppliedResources{x}
		},
		"unspecified phase": func(r *daemonv1.HelloRequest) {
			r.Migrations = []*daemonv1.MigrationStatus{{ServerId: a, UpdatedAt: timestamppb.Now()}}
		},
	} {
		if _, err := w.hello(mut); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
}
