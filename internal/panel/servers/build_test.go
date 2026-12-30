package servers_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// buildWorld has two servers with one allocation each and two free ones.
type buildWorld struct {
	*aw
	server, other string
	a1, a2, a3    string // a1 is the primary one of server, the others are free
	taken         string // of other
}

func newBW(t *testing.T, o paneltest.Options) *buildWorld {
	t.Helper()
	w := &buildWorld{aw: &aw{rw: newRW(t, system(8192, 8, 1), o)}}
	w.mustAllocs("10.0.0.1", "25565-25568")
	w.a1, w.a2, w.a3, w.taken = w.alloc("10.0.0.1", 25565), w.alloc("10.0.0.1", 25566), w.alloc("10.0.0.1", 25567), w.alloc("10.0.0.1", 25568)
	w.server, w.other = w.mustCreateWith(explicit(w.a1), nil), w.mustCreateWith(explicit(w.taken), nil)
	return w
}

func (w *buildWorld) change(in servers.BuildChange) error {
	return w.p.App.Servers.UpdateBuild(context.Background(), paneltest.Subject(w.root), w.server, in)
}

// everything changes a value of each part.
func (w *buildWorld) everything() servers.BuildChange {
	return servers.BuildChange{
		MemoryMiB: ptr[int32](1024), CPUPercent: ptr[int32](200), DiskMiB: ptr[int32](2048), IOWeight: ptr[int32](300), OOMKiller: ptr(false),
		AddAllocations: []string{w.a2, w.a3}, RemoveAllocations: []string{w.a1}, PrimaryAllocation: &w.a2,
		AllocationLimit: servers.Override[int32]{Set: true, Value: ptr[int32](4)}, BackupLimit: ptr(3), DatabaseLimit: ptr(2),
	}
}

// state is everything that a build can change.
func (w *buildWorld) state() string {
	w.t.Helper()
	out := w.p.Snapshot()
	for _, table := range []string{"infra.allocations", "servers.resource_updates", "activity.events"} {
		var rows string
		if err := w.p.Pool.QueryRow(w.t.Context(), `SELECT coalesce(string_agg(r::text, '|' ORDER BY r::text), '') FROM `+table+` r`).Scan(&rows); err != nil {
			w.t.Fatal(err)
		}
		out += table + ": " + rows + "\n"
	}
	return out
}

func (w *buildWorld) unchanged(what string, before string) {
	w.t.Helper()
	if after := w.state(); after != before {
		w.t.Errorf("%s left something behind:\n%s\nbefore:\n%s", what, after, before)
	}
}

// openUpdate is the command of the open resource update of the server.
func (w *buildWorld) openUpdate() string {
	w.t.Helper()
	var id string
	if err := w.p.Pool.QueryRow(w.t.Context(), `SELECT command_id FROM servers.resource_updates WHERE server_id = $1 AND state = 'pending'`, w.server).Scan(&id); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// answer lets the node carry out the resource update cmd.
func (w *buildWorld) answer(cmd string) {
	w.t.Helper()
	if err := w.process(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Minute))); err != nil {
		w.t.Fatal(err)
	}
	if err := w.process(outcome(cmd, "", &daemonv1.ResourceUpdateOutcome{})); err != nil {
		w.t.Fatal(err)
	}
}

func pointers(err error) string {
	var p *problem.Error
	if !errors.As(err, &p) {
		return ""
	}
	out := make([]string, len(p.Fields))
	for i, f := range p.Fields {
		out[i] = f.Pointer
	}
	return strings.Join(out, " ")
}

// One change reaches every part, each with its own event, and the node gets one
// resource update that fits the generation after the other parts.
//
// Task: TASK-0528 AC-02
func TestBuildChangesEveryPart(t *testing.T) {
	t.Parallel()
	w := newBW(t, paneltest.Options{})
	if err := w.change(w.everything()); err != nil {
		t.Fatal(err)
	}
	var free, primary, oom, limits, backups, databases string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT (SELECT string_agg(port::text, ' ' ORDER BY port) FROM infra.allocations WHERE server_id = s.id), primary_allocation_id,
oom_killer::text, allocation_limit::text, backup_limit::text, database_limit::text FROM servers.servers s WHERE id = $1`, w.server).
		Scan(&free, &primary, &oom, &limits, &backups, &databases); err != nil {
		t.Fatal(err)
	}
	if got, want := []string{free, primary, oom, limits, backups, databases}, []string{"25566 25567", w.a2, "false", "4", "3", "2"}; !slices.Equal(got, want) {
		t.Errorf("stored %q, want %q", got, want)
	}
	cmd := w.openUpdate()
	for name, changed := range map[genactivity.Name][]string{
		genactivity.AdminServerAllocations:   {"allocations", "primary_allocation_id", "allocation_limit"},
		genactivity.AdminServerDetails:       {"oom_killer"},
		genactivity.AdminServerResources:     {"memory_mib", "cpu_percent", "disk_mib", "io_weight"},
		genactivity.AdminServerFeatureLimits: {"backup_limit", "database_limit"},
	} {
		props := map[string]any{"changed": changed}
		if name == genactivity.AdminServerResources {
			props["command_id"] = cmd
		}
		activitytest.AssertOne(t, w.p.Pool, name, activitytest.Server(w.server), activitytest.Actor(genactivity.UserActor, w.root.ID), activitytest.Props(props))
	}

	// The same change again is none while the node has not answered; another is
	// refused.
	again := w.everything()
	again.AddAllocations, again.RemoveAllocations = nil, nil
	before := w.state()
	if err := w.change(again); err != nil {
		t.Errorf("the same change: %v", err)
	}
	w.unchanged("the same change", before)
	again.MemoryMiB = ptr[int32](2048)
	if err := w.change(again); problem.CodeOf(err) != apierrors.ServerBusy {
		t.Errorf("another change during the update: %v", err)
	}
	w.unchanged("a change during the update", before)

	if err := w.process(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	if err := w.process(outcome(cmd, "", &daemonv1.ResourceUpdateOutcome{})); err != nil {
		t.Fatal(err)
	}
	srv := w.rw.server(w.server)
	if got, want := srv["limits"], limitsOf(1024, 200, 2048); !maps.Equal(subset(got, want), want) || srv["pending_resource_update"] != nil {
		t.Errorf("after the answer of the node: %v", srv)
	}
	var weight int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT io_weight FROM servers.servers WHERE id = $1`, w.server).Scan(&weight); err != nil || weight != 300 {
		t.Errorf("io weight %d: %v", weight, err)
	}
	before = w.state()
	if err := w.change(again); err != nil {
		t.Fatal(err)
	}
	if w.state() == before {
		t.Error("the memory did not change after the update")
	}
}

func limitsOf(mem, cpu, disk float64) map[string]any {
	return map[string]any{"memory_mib": mem, "cpu_percent": cpu, "disk_mib": disk}
}

// subset is v without the keys that want does not have.
func subset(v any, want map[string]any) map[string]any {
	out, _ := v.(map[string]any)
	out = maps.Clone(out)
	maps.DeleteFunc(out, func(k string, _ any) bool { _, ok := want[k]; return !ok })
	return out
}

// Whatever part is refused, the parts before it leave nothing behind.
//
// Task: TASK-0528 AC-02
func TestBuildRefusedPartLeavesNothing(t *testing.T) {
	t.Parallel()
	w := newBW(t, paneltest.Options{})
	for _, tt := range []struct {
		name   string
		change func(*servers.BuildChange)
		code   apierrors.Code
		fields string
	}{
		{"memory that the node does not have", func(c *servers.BuildChange) { c.MemoryMiB = ptr[int32](60000) }, apierrors.NodeCapacityExceeded, ""},
		{"allocation of another server", func(c *servers.BuildChange) { c.AddAllocations = append(c.AddAllocations, w.taken) }, apierrors.AllocationInUse, ""},
		{"the primary one goes and none comes", func(c *servers.BuildChange) { c.PrimaryAllocation = nil }, apierrors.ValidationFailed, "/primary_id"},
		{"cores and a limit that is not theirs", func(c *servers.BuildChange) { c.DedicatedCores = ptr[int32](3) }, apierrors.ValidationFailed, "/limits/cpu_percent"},
		{"cores that the node does not have", func(c *servers.BuildChange) { c.CPUPercent, c.DedicatedCores = nil, ptr[int32](60) }, apierrors.CpuCoresUnavailable, ""},
		{"databases", func(c *servers.BuildChange) { c.DatabaseLimit = ptr(101) }, apierrors.ValidationFailed, "/database_limit"},
		{"backups", func(c *servers.BuildChange) { c.BackupLimit = ptr(1001) }, apierrors.ValidationFailed, "/backup_limit"},
		{"values out of bounds", func(c *servers.BuildChange) {
			c.MemoryMiB, c.CPUPercent, c.DiskMiB, c.IOWeight = ptr[int32](0), ptr[int32](9), ptr[int32](255), ptr[int32](9)
			c.DedicatedCores, c.AllocationLimit.Value = ptr[int32](65), ptr[int32](infra.MaxAllocationsPerServer+1)
		}, apierrors.ValidationFailed, "/limits/memory_mib /limits/cpu_percent /limits/disk_mib /cpu/dedicated_cores /io_weight /allocation_limit"},
	} {
		in, before := w.everything(), w.state()
		tt.change(&in)
		if err := w.change(in); problem.CodeOf(err) != tt.code || pointers(err) != tt.fields {
			t.Errorf("%s: %v (%s), want %s %s", tt.name, err, pointers(err), tt.code, tt.fields)
		}
		w.unchanged(tt.name, before)
	}

	w.p.Clock.Advance(time.Hour)
	before := w.state()
	if err := w.change(w.everything()); problem.CodeOf(err) != apierrors.NodeOffline {
		t.Errorf("node offline: %v", err)
	}
	w.unchanged("an update of an offline node", before)
	// Only the resources need the node.
	in := w.everything()
	in.MemoryMiB, in.CPUPercent, in.DiskMiB, in.IOWeight = nil, nil, nil, nil
	if err := w.change(in); err != nil {
		t.Errorf("the other parts with the node offline: %v", err)
	}

	w.exec(`UPDATE servers.servers SET deletion_state = 'pending' WHERE id = $1`, w.server)
	if err := w.change(servers.BuildChange{BackupLimit: ptr(9)}); problem.CodeOf(err) != apierrors.ServerDeleting {
		t.Errorf("server in deletion: %v", err)
	}
}

// 0 is no limit, and dedicated cores bring the limit that belongs to them.
//
// Task: TASK-0528 AC-02
func TestBuildLimits(t *testing.T) {
	t.Parallel()
	w := newBW(t, paneltest.Options{})
	for _, tt := range []struct {
		name                         string
		in                           servers.BuildChange
		cpu, disk                    int32
		unlimitedCPU, unlimitedDisks bool
		mode                         string
	}{
		{"no limits", servers.BuildChange{CPUPercent: ptr[int32](0), DiskMiB: ptr[int32](0)}, 50, 1024, true, true, "shared"},
		{"cores of its own", servers.BuildChange{DedicatedCores: ptr[int32](2)}, 200, 1024, false, true, "dedicated"},
		{"shared cores again", servers.BuildChange{DedicatedCores: ptr[int32](0), DiskMiB: ptr[int32](512)}, 200, 512, false, false, "shared"},
		{"cores with their limit", servers.BuildChange{DedicatedCores: ptr[int32](3), CPUPercent: ptr[int32](300)}, 300, 512, false, false, "dedicated"},
	} {
		if err := w.change(tt.in); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		var cpu, disk int32
		var unlimitedCPU, unlimitedDisk bool
		var mode string
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT cpu_percent, disk_mib, unlimited_cpu, unlimited_disk, cpu_mode FROM servers.resource_updates WHERE command_id = $1`, w.openUpdate()).
			Scan(&cpu, &disk, &unlimitedCPU, &unlimitedDisk, &mode); err != nil {
			t.Fatal(err)
		}
		if cpu != tt.cpu || disk != tt.disk || unlimitedCPU != tt.unlimitedCPU || unlimitedDisk != tt.unlimitedDisks || mode != tt.mode {
			t.Errorf("%s: cpu %d %v %s, disk %d %v", tt.name, cpu, unlimitedCPU, mode, disk, unlimitedDisk)
		}
		before := w.state()
		if err := w.change(tt.in); err != nil {
			t.Errorf("%s again: %v", tt.name, err)
		}
		w.unchanged(tt.name+" again", before)
		cmd := w.openUpdate()
		if err := w.process(paneltest.Accepted(cmd, w.p.Clock.Now().Add(time.Minute))); err != nil {
			t.Fatal(err)
		}
		if err := w.process(outcome(cmd, "", nil)); err != nil {
			t.Fatal(err)
		}
	}
	before, many := w.state(), make([]string, infra.MaxAllocationsPerServer+1)
	for _, in := range []servers.BuildChange{{AddAllocations: many}, {RemoveAllocations: many}} {
		if err := w.change(in); problem.CodeOf(err) != apierrors.ValidationFailed {
			t.Errorf("too many allocations: %v", err)
		}
	}
	w.unchanged("too many allocations", before)
}

// Each part needs its own permission, but only for a value that changes.
//
// Task: TASK-0528 AC-02, negative case 1
func TestAttackBuildPermissionOfEachPart(t *testing.T) {
	t.Parallel()
	g := &without{}
	w := newBW(t, paneltest.Options{Grants: g})
	for _, tt := range []struct {
		permission permissions.Permission
		change     servers.BuildChange
		want       error
	}{
		{permissions.AdminServersResources, servers.BuildChange{MemoryMiB: ptr[int32](1024)}, nil},
		{permissions.AdminServersResources, servers.BuildChange{BackupLimit: ptr(5)}, nil},
		{permissions.AdminServersResources, servers.BuildChange{}, nil},
		{permissions.AdminServersAllocations, servers.BuildChange{AddAllocations: []string{w.a2}}, nil},
		{permissions.AdminServersAllocations, servers.BuildChange{AllocationLimit: servers.Override[int32]{Set: true, Value: ptr[int32](1)}}, nil},
		{permissions.AdminServersDetails, servers.BuildChange{OOMKiller: ptr(false)}, nil},
		{permissions.AdminServersUnlimited, servers.BuildChange{CPUPercent: ptr[int32](0)}, servers.ErrUnlimitedNotHeld},
		{permissions.AdminServersUnlimited, servers.BuildChange{DiskMiB: ptr[int32](0)}, servers.ErrUnlimitedNotHeld},
	} {
		g.set("")
		all := w.everything()
		all.CPUPercent, all.DiskMiB = tt.change.CPUPercent, tt.change.DiskMiB
		before := w.state()
		g.set(tt.permission)
		for _, in := range []servers.BuildChange{tt.change, all} {
			err := w.change(in)
			if problem.CodeOf(err) != apierrors.Forbidden || tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("without %s: %v", tt.permission, err)
			}
			w.unchanged("a change without "+string(tt.permission), before)
		}
	}
	for _, permission := range []permissions.Permission{permissions.AdminServersAllocations, permissions.AdminServersDetails, permissions.AdminServersUnlimited} {
		g.set(permission)
		before := w.state()
		if err := w.change(servers.BuildChange{MemoryMiB: ptr[int32](512), CPUPercent: ptr[int32](50), DiskMiB: ptr[int32](1024), OOMKiller: ptr(true),
			PrimaryAllocation: &w.a1, AllocationLimit: servers.Override[int32]{Set: true}}); err != nil {
			t.Errorf("the values that the server has, without %s: %v", permission, err)
		}
		w.unchanged("the values that the server has", before)
	}
	// A server without a limit: also another value needs the permission.
	w.exec(`UPDATE servers.servers SET unlimited_disk = true WHERE id = $1`, w.server)
	g.set(permissions.AdminServersUnlimited)
	for _, in := range []servers.BuildChange{{MemoryMiB: ptr[int32](1024)}, {DiskMiB: ptr[int32](2048)}, {IOWeight: ptr[int32](77)}} {
		if err := w.change(in); !errors.Is(err, servers.ErrUnlimitedNotHeld) {
			t.Errorf("a server without a disk limit: %v", err)
		}
	}
	if err := w.change(servers.BuildChange{DiskMiB: ptr[int32](0), BackupLimit: ptr(4)}); err != nil {
		t.Errorf("no change of its limits: %v", err)
	}
	if err := w.p.App.Servers.UpdateBuild(t.Context(), paneltest.Subject(w.p.CreateUser("nobody", false)), w.server, servers.BuildChange{}); problem.CodeOf(err) != apierrors.Forbidden {
		t.Errorf("a user without a role: %v", err)
	}
}

// The limits of a build are open until the node has answered. The next build can
// change the ports meanwhile, with the same limits in its request or without
// them, and both are there afterwards. Only other limits wait.
//
// Task: TASK-0528 AC-02, TASK-0719 AC-01
func TestBuildKeepsTheLimitsOfAnOpenUpdate(t *testing.T) {
	t.Parallel()
	w := newBW(t, paneltest.Options{})
	if err := w.change(servers.BuildChange{MemoryMiB: ptr[int32](2048), AddAllocations: []string{w.a2}}); err != nil {
		t.Fatal(err)
	}
	cmd, before := w.openUpdate(), w.state()
	if err := w.change(servers.BuildChange{MemoryMiB: ptr[int32](1024), AddAllocations: []string{w.a3}}); problem.CodeOf(err) != apierrors.ServerBusy {
		t.Errorf("other limits: %v", err)
	}
	w.unchanged("other limits", before)
	for _, tt := range []struct {
		what string
		in   servers.BuildChange
	}{
		{"one port more, the same limits", servers.BuildChange{MemoryMiB: ptr[int32](2048), AddAllocations: []string{w.a3}}},
		{"one port less", servers.BuildChange{RemoveAllocations: []string{w.a3}}},
		{"another primary port", servers.BuildChange{PrimaryAllocation: &w.a2}},
		{"the other parts", servers.BuildChange{MemoryMiB: ptr[int32](2048), OOMKiller: ptr(false),
			AllocationLimit: servers.Override[int32]{Set: true, Value: ptr[int32](4)}, BackupLimit: ptr(3)}},
	} {
		if err := w.change(tt.in); err != nil {
			t.Errorf("%s: %v", tt.what, err)
		}
	}
	w.answer(cmd)
	if n := w.count(`SELECT count(*) FROM servers.servers s WHERE id = $1 AND memory_mib = 2048 AND primary_allocation_id = $2 AND allocation_limit = 4 AND backup_limit = 3
AND NOT oom_killer AND (SELECT count(*) FROM infra.allocations a WHERE a.server_id = s.id) = 2`, w.server, w.a2); n != 1 {
		t.Errorf("a change is lost: %v", w.rw.server(w.server))
	}

	// An update that only brings the node up to date has no values to lose.
	if err := w.change(servers.BuildChange{MemoryMiB: ptr[int32](1024)}); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE servers.resource_updates SET spec_sync = true WHERE command_id = $1`, w.openUpdate())
	if err := w.change(servers.BuildChange{AddAllocations: []string{w.a3}}); err != nil {
		t.Errorf("during a spec sync: %v", err)
	}
}

// A request that comes twice is no error: what the server has already is no
// addition, and what it does not have is no removal. That is decided under the
// lock, also for two at the same time.
//
// Task: TASK-0528 AC-02
func TestBuildAllocationsTwice(t *testing.T) {
	t.Parallel()
	w := newBW(t, paneltest.Options{})
	in := servers.BuildChange{AddAllocations: []string{w.a1, w.a2}, RemoveAllocations: []string{w.a3}}
	s, ready, release := pausedService(t, w.p, "-- name: LockServer ")
	first, second := raceNodeLock(t, w.p, ready, release, func() error {
		return s.UpdateBuild(context.Background(), paneltest.Subject(w.root), w.server, in)
	}, func() error { return w.change(in) })
	if first != nil || second != nil {
		t.Fatalf("the same request twice at the same time: %v, %v", first, second)
	}
	if n := activitytest.Count(t, w.p.Pool, genactivity.AdminServerAllocations); n != 1 {
		t.Errorf("%d events, want one", n)
	}
	before := w.state()
	if err := w.change(in); err != nil {
		t.Errorf("again: %v", err)
	}
	w.unchanged("the same request again", before)

	// A refusal names the positions of the request.
	other := w.p.EnrollNode("node-2").NodeID
	w.exec(`UPDATE infra.allocations SET node_id = $2 WHERE id = $1`, w.a3, other)
	before = w.state()
	for _, tt := range []struct {
		in     servers.BuildChange
		fields string
	}{
		{servers.BuildChange{AddAllocations: []string{w.a1, w.a3}}, "/add_ids/1"},
		{servers.BuildChange{RemoveAllocations: []string{w.a3, w.a2, w.taken, w.a2}}, "/remove_ids/3"},
		{servers.BuildChange{AddAllocations: []string{w.a3}, RemoveAllocations: []string{w.a1}}, "/add_ids/0"},
	} {
		if err := w.change(tt.in); problem.CodeOf(err) != apierrors.ValidationFailed || pointers(err) != tt.fields {
			t.Errorf("%v (%s), want %s", err, pointers(err), tt.fields)
		}
	}
	w.unchanged("allocations of another node", before)
}

// Dedicated cores beside a server without a CPU limit need an explicit yes
// (SPEC-0004 D46, D51), which counts for every core of the node. A change gives
// it only with a CPU value that needs it.
//
// Task: TASK-0528 AC-02
func TestBuildAcknowledgesCoresOnlyForTheCPU(t *testing.T) {
	t.Parallel()
	w := newBW(t, paneltest.Options{})
	own := w.mustCreate(map[string]any{"name": "own cores", "limits": limits(512, 200, 1024), "cpu": dedicated(2)})
	acked := func() int {
		return w.count(`SELECT count(*) FROM servers.dedicated_cores WHERE server_id = $1 AND contention_acknowledged`, own)
	}
	for _, tt := range []struct {
		name string
		in   servers.BuildChange
	}{
		{"the memory", servers.BuildChange{MemoryMiB: ptr[int32](1024)}},
		{"the disk", servers.BuildChange{DiskMiB: ptr[int32](2048)}},
		{"the IO weight", servers.BuildChange{IOWeight: ptr[int32](300)}},
		{"a CPU limit", servers.BuildChange{CPUPercent: ptr[int32](150)}},
		{"the memory with the CPU as it is", servers.BuildChange{MemoryMiB: ptr[int32](768), CPUPercent: ptr[int32](150), DedicatedCores: ptr[int32](0)}},
	} {
		if err := w.change(tt.in); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if n := acked(); n != 0 {
			t.Fatalf("%s acknowledged %d cores of another server", tt.name, n)
		}
		w.answer(w.openUpdate())
	}
	if err := w.change(servers.BuildChange{CPUPercent: ptr[int32](0)}); err != nil {
		t.Fatalf("no CPU limit: %v", err)
	}
	if n := acked(); n != 2 {
		t.Errorf("no CPU limit acknowledged %d cores, want 2", n)
	}
	w.answer(w.openUpdate())
	if err := w.p.App.Servers.UpdateBuild(t.Context(), paneltest.Subject(w.root), w.other, servers.BuildChange{DedicatedCores: ptr[int32](1)}); err != nil {
		t.Fatalf("cores beside a server without a CPU limit: %v", err)
	}
	if n := w.count(`SELECT count(*) FROM servers.dedicated_cores WHERE NOT contention_acknowledged`); n != 0 {
		t.Errorf("%d cores beside a server without a CPU limit are not acknowledged", n)
	}
}

// The checks under the lock hold also for a change of which no part checks
// again: only the OOM setting, or only the limit of the backups.
//
// Task: TASK-0528 AC-02
func TestAttackBuildChecksUnderTheLock(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]servers.BuildChange{"OOM setting": {OOMKiller: ptr(false)}, "backup limit": {BackupLimit: ptr(9)}, "nothing": {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := &without{}
			w := newBW(t, paneltest.Options{Grants: g})
			target := w.p.EnrollNode("node-2").NodeID
			// change runs in up to the lock of the node, then meanwhile.
			change := func(meanwhile func()) error {
				s, ready, release := pausedService(t, w.p, lockNode)
				out := make(chan error, 1)
				go func() {
					out <- s.UpdateBuild(context.Background(), paneltest.Subject(w.root), w.server, in)
				}()
				paneltest.Wait(t, ready)
				meanwhile()
				close(release)
				return paneltest.Outcome(t, out)
			}
			for what, tt := range map[string]struct {
				meanwhile, undo func()
				code            apierrors.Code
			}{
				"permission": {func() { g.set(permissions.AdminServersResources) }, func() { g.set("") }, apierrors.Forbidden},
				"transfer": {func() {
					w.exec(`INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, state, take_node_local_repository, start_on_completion, created_at)
VALUES ($1, $2, $3, $4, 'pending', false, false, now())`, ids.New(ids.Transfer), w.server, w.d.NodeID, target)
				}, func() { w.exec(`DELETE FROM servers.transfers`) }, apierrors.ServerTransferring},
				"move": {func() { w.exec(`UPDATE servers.servers SET node_id = $2 WHERE id = $1`, w.server, target) },
					func() { w.exec(`UPDATE servers.servers SET node_id = $2 WHERE id = $1`, w.server, w.d.NodeID) }, apierrors.Conflict},
				"deletion": {func() { w.exec(`UPDATE servers.servers SET deletion_state = 'pending' WHERE id = $1`, w.server) },
					func() { w.exec(`UPDATE servers.servers SET deletion_state = NULL WHERE id = $1`, w.server) }, apierrors.ServerDeleting},
			} {
				var before string
				err := change(func() { tt.meanwhile(); before = w.state() })
				if problem.CodeOf(err) != tt.code {
					t.Errorf("%s: %v, want %s", what, err, tt.code)
				}
				w.unchanged(what, before)
				tt.undo()
			}
			if err := change(func() {}); err != nil {
				t.Errorf("without any of it: %v", err)
			}
		})
	}
}

// Who may change the resources of a server knows it: a permission that they
// hold on other nodes only is a refusal, not a server that does not exist.
//
// Task: TASK-0528 AC-02, negative case 1
func TestAttackBuildPermissionOnAnotherNode(t *testing.T) {
	t.Parallel()
	w := newBW(t, paneltest.Options{})
	l, there := &lw{aw: w.aw}, authz.OnNodes(w.p.EnrollNode("node-2").NodeID)
	here := l.adminWith("here", authz.OnNodes(w.d.NodeID), permissions.AdminServersResources)
	mixed := l.adminWith("mixed", there, permissions.AdminServersAllocations, permissions.AdminServersDetails, permissions.AdminServersUnlimited)
	w.exec(`INSERT INTO authz.user_roles (user_id, role_id, created_at) SELECT $1, role_id, now() FROM authz.user_roles WHERE user_id = $2`, mixed.UserID, here.UserID)
	elsewhere := l.adminWith("elsewhere", there, permissions.AdminServersResources)
	before := w.state()
	for name, in := range map[string]servers.BuildChange{
		"allocations": {AddAllocations: []string{w.a2}, MemoryMiB: ptr[int32](1024)}, "OOM setting": {OOMKiller: ptr(false), BackupLimit: ptr(9)},
		"no CPU limit": {CPUPercent: ptr[int32](0)}, "no disk limit": {DiskMiB: ptr[int32](0)},
	} {
		for who, tt := range map[string]struct {
			subject authz.Subject
			code    apierrors.Code
		}{"only resources": {here, apierrors.Forbidden}, "the rest elsewhere": {mixed, apierrors.Forbidden}, "all elsewhere": {elsewhere, apierrors.NotFound}} {
			err := w.p.App.Servers.UpdateBuild(t.Context(), tt.subject, w.server, in)
			if problem.CodeOf(err) != tt.code || strings.HasPrefix(name, "no ") && tt.code == apierrors.Forbidden && !errors.Is(err, servers.ErrUnlimitedNotHeld) {
				t.Errorf("%s, %s: %v, want %s", name, who, err, tt.code)
			}
			w.unchanged(name+", "+who, before)
		}
	}
	if err := w.p.App.Servers.UpdateBuild(t.Context(), mixed, w.server, servers.BuildChange{MemoryMiB: ptr[int32](1024)}); err != nil {
		t.Errorf("the memory: %v", err)
	}
}

// Parallel changes count memory and allocations under the same locks, and the
// loser keeps everything it had (S-11).
//
// Task: TASK-0528 AC-02
func TestAttackBuildConcurrency(t *testing.T) {
	t.Parallel()
	t.Run("two servers for the last memory", func(t *testing.T) {
		t.Parallel()
		w := newBW(t, paneltest.Options{}) // 7168 MiB allowed, two servers with 512
		errs := w.race(
			func() error {
				return w.change(servers.BuildChange{MemoryMiB: ptr[int32](4096), AddAllocations: []string{w.a2}, BackupLimit: ptr(1)})
			},
			func() error {
				return w.p.App.Servers.UpdateBuild(context.Background(), paneltest.Subject(w.root), w.other,
					servers.BuildChange{MemoryMiB: ptr[int32](4096), AddAllocations: []string{w.a3}, BackupLimit: ptr(1)})
			})
		w.oneWins(errs, apierrors.NodeCapacityExceeded)
	})
	t.Run("two servers for one allocation", func(t *testing.T) {
		t.Parallel()
		w := newBW(t, paneltest.Options{})
		errs := w.race(
			func() error {
				return w.change(servers.BuildChange{MemoryMiB: ptr[int32](1024), AddAllocations: []string{w.a2}, BackupLimit: ptr(1)})
			},
			func() error {
				return w.p.App.Servers.UpdateBuild(context.Background(), paneltest.Subject(w.root), w.other,
					servers.BuildChange{MemoryMiB: ptr[int32](1024), AddAllocations: []string{w.a2}, BackupLimit: ptr(1)})
			})
		w.oneWins(errs, apierrors.AllocationInUse)
	})
	t.Run("one server twice", func(t *testing.T) {
		t.Parallel()
		w := newBW(t, paneltest.Options{})
		errs := w.race(
			func() error {
				return w.change(servers.BuildChange{MemoryMiB: ptr[int32](1024), AddAllocations: []string{w.a2}, BackupLimit: ptr(1)})
			},
			func() error {
				return w.change(servers.BuildChange{MemoryMiB: ptr[int32](2048), AddAllocations: []string{w.a3}, BackupLimit: ptr(1)})
			})
		w.oneWins(errs, apierrors.ServerBusy)
	})
	t.Run("an egg update", func(t *testing.T) {
		t.Parallel()
		w := newBW(t, paneltest.Options{})
		s, ready, release := pausedService(t, w.p, "-- name: LockServer ")
		first, second := raceNodeLock(t, w.p, ready, release, func() error {
			return s.UpdateBuild(context.Background(), paneltest.Subject(w.root), w.server, w.everything())
		}, func() error { return updateServersEgg(w.p, w.root) })
		// The egg waits for the build and finds its open resource update.
		if first != nil || problem.CodeOf(second) != apierrors.ServerBusy {
			t.Errorf("build %v, egg update %v", first, second)
		}
	})
}

func (w *buildWorld) race(calls ...func() error) []error {
	errs := make([]error, len(calls))
	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Go(func() { errs[i] = call() })
	}
	wg.Wait()
	return errs
}

// oneWins checks that one of two changes went through, with one of its
// allocations, one update and one limit, and that the other left nothing.
func (w *buildWorld) oneWins(errs []error, code apierrors.Code) {
	w.t.Helper()
	if (errs[0] == nil) == (errs[1] == nil) || problem.CodeOf(errors.Join(errs...)) != code {
		w.t.Fatalf("%v, want one %s", errs, code)
	}
	var added, updates, limits, commands int
	if err := w.p.Pool.QueryRow(w.t.Context(), `SELECT (SELECT count(*) FROM infra.allocations WHERE server_id IS NOT NULL AND port IN (25566, 25567)),
(SELECT count(*) FROM servers.resource_updates), (SELECT count(*) FROM servers.servers WHERE backup_limit = 1),
(SELECT count(*) FROM servers.commands WHERE action = 'update_resources')`).Scan(&added, &updates, &limits, &commands); err != nil {
		w.t.Fatal(err)
	}
	if added != 1 || updates != 1 || limits != 1 || commands != 1 {
		w.t.Errorf("allocations %d, updates %d, limits %d, commands %d; want one each", added, updates, limits, commands)
	}
	for _, name := range []genactivity.Name{genactivity.AdminServerAllocations, genactivity.AdminServerResources, genactivity.AdminServerFeatureLimits} {
		if n := activitytest.Count(w.t, w.p.Pool, name); n != 1 {
			w.t.Errorf("%d events %s", n, name)
		}
	}
	if res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/servers/" + w.server, Cookie: w.admin}); res.Status != http.StatusOK {
		w.t.Errorf("the server after it: %d", res.Status)
	}
}
