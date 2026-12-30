package servers

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/shared/jvm"
	"github.com/halvo/halvo/internal/shared/units"
)

// The SPEC-0004 resource model of a server (D14, D23, D40, D41, D46, D54).

// CPU modes and JVM modes as stored and sent.
const (
	CPUShared    = "shared"
	CPUDedicated = "dedicated"
	JVMAuto      = "auto"
	JVMProfile   = "profile"
	JVMOff       = "off"
	MaxDedicated = 64
	MaxCPU       = 6400
	MinCPU       = 10
	MinMemoryMiB = 128
	MaxMemoryMiB = 1048576
	MinDiskMiB   = 256
	MaxDiskMiB   = 1048576
)

// CPU is the CPU mode of a server.
type CPU struct {
	Mode string
	// DedicatedCores is N for mode dedicated, nil for shared.
	DedicatedCores *int32
}

// JVMSettings are the admin JVM overrides of a server (D23).
type JVMSettings struct {
	Mode       string
	Profile    *string
	ExtraFlags []string
}

// DefaultJVM is mode auto without overrides.
func DefaultJVM() JVMSettings { return JVMSettings{Mode: JVMAuto, ExtraFlags: []string{}} }

// IsDefault reports mode auto without profile and flags.
func (j JVMSettings) IsDefault() bool {
	return j.Mode == JVMAuto && j.Profile == nil && len(j.ExtraFlags) == 0
}

func flagsJSON(f []string) []byte {
	if f == nil {
		f = []string{}
	}
	b, _ := json.Marshal(f) //nolint:errchkjson // []string
	return b
}

func parseFlags(b []byte) []string {
	var out []string
	if json.Unmarshal(b, &out) != nil || out == nil {
		return []string{}
	}
	return out
}

// Applied is the daemon's AppliedResources of a server as stored (D54,
// D74): the values the current container runs with and the storage facts.
type Applied struct {
	Generation         uint64     `json:"generation"`
	MemoryBytes        uint64     `json:"memory_bytes"`
	CPUPercent         uint32     `json:"cpu_percent"`
	UnlimitedCPU       bool       `json:"unlimited_cpu"`
	Cpuset             []uint32   `json:"cpuset"`
	DiskBytes          uint64     `json:"disk_bytes"`
	UnlimitedDisk      bool       `json:"unlimited_disk"`
	ContainerRunning   bool       `json:"container_running"`
	UpdateOpen         bool       `json:"update_open"`
	CPUMode            string     `json:"cpu_mode"`
	ContainerID        string     `json:"container_id"`
	ContainerStartedAt *time.Time `json:"container_started_at"`
	QuotaGeneration    uint64     `json:"quota_generation"`
	CPUGeneration      uint64     `json:"cpu_generation"`
	MemoryGeneration   uint64     `json:"memory_generation"`
	ConfigHash         string     `json:"config_hash"`
	DiskQuotaMode      string     `json:"disk_quota_mode"`
	MigrationPhase     string     `json:"migration_phase"`
	ReportedAt         time.Time  `json:"reported_at"`
}

func parseApplied(b []byte) *Applied {
	if len(b) == 0 {
		return nil
	}
	var a Applied
	if json.Unmarshal(b, &a) != nil {
		return nil
	}
	return &a
}

// running reports the container part of a (nil: no container).
func (a *Applied) running() bool { return a != nil && a.ContainerRunning }

// claim is what one server holds on its node for admission: per dimension
// the maximum of its desired, running and pending values (D54).
type claim struct {
	id         string
	memoryMiB  int64
	diskMiB    int64 // limited disk only; unlimited counts 0 (D40)
	sharedCPU  int64 // the largest limited shared ceiling (percent)
	unlimitedC bool  // an unlimited-CPU shared value (D46)
	unlimitedD bool  // every value has unlimited disk
}

// values is one resource state of a server.
type values struct {
	memoryMiB     int64
	cpuPercent    int64
	diskMiB       int64
	unlimitedDisk bool
	unlimitedCPU  bool
	mode          string
}

// desiredValues are the values srv has in the panel.
func desiredValues(srv Server) values {
	return values{memoryMiB: int64(srv.Limits.MemoryMiB), cpuPercent: int64(srv.Limits.CPUPercent), diskMiB: int64(srv.Limits.DiskMiB),
		unlimitedDisk: srv.Limits.UnlimitedDisk, unlimitedCPU: srv.Limits.UnlimitedCPU, mode: srv.CPU.Mode}
}

func (c *claim) add(v values) {
	c.memoryMiB = max(c.memoryMiB, v.memoryMiB)
	if !v.unlimitedDisk {
		c.diskMiB = max(c.diskMiB, v.diskMiB)
		c.unlimitedD = false
	}
	if v.mode == CPUShared {
		if v.unlimitedCPU {
			c.unlimitedC = true
		} else {
			c.sharedCPU = max(c.sharedCPU, v.cpuPercent)
		}
	}
}

func appliedValues(a *Applied) (values, bool) {
	if a == nil {
		return values{}, false
	}
	v := values{diskMiB: int64(a.DiskBytes >> 20), unlimitedDisk: a.UnlimitedDisk, mode: a.CPUMode}
	if a.ContainerRunning {
		v.memoryMiB = int64(a.MemoryBytes >> 20)
		v.cpuPercent = int64(a.CPUPercent)
		v.unlimitedCPU = a.UnlimitedCPU
	} else {
		v.mode = "" // no container: no CPU claim
	}
	return v, true
}

// nodeClaims reads every server of the node as a claim; skip excludes one
// server (the one being updated, whose claim the caller builds).
func nodeClaims(ctx context.Context, tx db.DBTX, nodeID, skip string) ([]claim, error) {
	rows, err := store.New(tx).NodeClaims(ctx, nodeID)
	if err != nil {
		return nil, dbErr("node claims", err)
	}
	out := make([]claim, 0, len(rows))
	for _, r := range rows {
		if r.ID == skip {
			continue
		}
		c := claim{id: r.ID, unlimitedD: true}
		c.add(values{memoryMiB: int64(r.MemoryMib), cpuPercent: int64(r.CpuPercent), diskMiB: int64(r.DiskMib),
			unlimitedDisk: r.UnlimitedDisk, unlimitedCPU: r.UnlimitedCpu, mode: r.CpuMode})
		if v, ok := appliedValues(parseApplied(r.AppliedResources)); ok {
			c.add(v)
		}
		if r.UpdCommandID != nil {
			c.add(values{memoryMiB: int64(*r.UpdMemoryMib), cpuPercent: int64(*r.UpdCpuPercent), diskMiB: int64(*r.UpdDiskMib),
				unlimitedDisk: *r.UpdUnlimitedDisk, unlimitedCPU: *r.UpdUnlimitedCpu, mode: *r.UpdCpuMode})
		}
		out = append(out, c)
	}
	return out, nil
}

// allowedMemoryMiB is node RAM × (1 + p/100) − reserve (D42, D50): the
// percentage scales only the RAM, never the reserve. ok is false when the
// node RAM is unknown.
func allowedMemoryMiB(r infra.Resources) (int64, bool) {
	ram := r.MemoryMiB()
	if ram == 0 {
		return 0, false
	}
	return ram*(100+int64(r.Settings.MemoryOverallocationPercent))/100 - int64(r.Settings.MemoryReserveMiB), true
}

// allowedDiskBytes is C × (1 + p/100) − R (D42) from the last report.
func allowedDiskBytes(r infra.Resources, u *infra.Usage) (int64, bool) {
	if u == nil || u.DataCapacityBytes <= 0 {
		return 0, false
	}
	return u.DataCapacityBytes/100*(100+int64(r.Settings.DiskOverallocationPercent)) +
		u.DataCapacityBytes%100*(100+int64(r.Settings.DiskOverallocationPercent))/100 - infra.DefaultDiskReserveBytes, true
}

var (
	errCapacity = problem.New(apierrors.NodeCapacityExceeded, "The node's memory allocation would exceed its allowed memory.")
	errDisk     = problem.New(apierrors.DiskAllocationExceeded, "The node's disk allocation would exceed its allowed disk.")
	errCores    = problem.New(apierrors.CpuCoresUnavailable, "Not enough free CPU cores on the node.")
)

func sumMemory(cs []claim) (n int64) {
	for _, c := range cs {
		n += c.memoryMiB
	}
	return n
}

func sumDisk(cs []claim) (n int64) {
	for _, c := range cs {
		n += c.diskMiB
	}
	return n
}

// admitMemory is the memory admission (D42, D50, D69): Σ ≤ allowed. Node
// RAM unknown or below 2048 MiB refuses every admission.
func admitMemory(r infra.Resources, cs []claim) error {
	allowed, ok := allowedMemoryMiB(r)
	if !ok || r.MemoryMiB() < infra.MinNodeMemoryMiB {
		return problem.New(apierrors.NodeCapacityExceeded, "The node's memory is unknown or below "+units.FormatMiB(infra.MinNodeMemoryMiB, units.Binary, "en")+".")
	}
	if sumMemory(cs) > allowed {
		return errCapacity
	}
	return nil
}

// admitDisk is the panel's disk allocation pre-check (§ Behavior 2): with an
// unknown capacity it is skipped (the daemon decides).
func admitDisk(r infra.Resources, u *infra.Usage, cs []claim) error {
	allowed, ok := allowedDiskBytes(r, u)
	if !ok {
		return nil
	}
	if sumDisk(cs)<<20 > allowed {
		return errDisk
	}
	return nil
}

// coreRow is one dedicated core row, as planned in a transaction.
type coreRow struct {
	node    string
	index   int
	server  string
	desired bool
	running bool
	pending *string
	acked   bool
	added   bool // inserted by this transaction
	deleted bool
}

// lockCores locks every core row of the node for an admission, which counts
// them. The caller holds the node row. Everything else locks only the rows of
// its servers (lockServerCores).
func lockCores(ctx context.Context, tx pgx.Tx, nodeID string) ([]*coreRow, error) {
	rows, err := store.New(tx).LockNodeCores(ctx, nodeID)
	if err != nil {
		return nil, dbErr("lock cores", err)
	}
	out := make([]*coreRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, &coreRow{node: nodeID, index: int(r.CoreIndex), server: r.ServerID, desired: r.Desired, running: r.Running,
			pending: r.PendingCommandID, acked: r.ContentionAcknowledged})
	}
	return out, nil
}

// lockServerCores locks the core rows of the servers on every node, by node and
// core index (doc.go). The caller holds the servers, so nobody else adds or
// changes one of these rows meanwhile. A transaction that reaches several
// servers calls it for all of them before the first change.
func lockServerCores(ctx context.Context, tx pgx.Tx, serverIDs ...string) ([]*coreRow, error) {
	rows, err := store.New(tx).LockServerCores(ctx, serverIDs)
	if err != nil {
		return nil, dbErr("lock cores of servers", err)
	}
	out := make([]*coreRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, &coreRow{node: r.NodeID, index: int(r.CoreIndex), server: r.ServerID, desired: r.Desired, running: r.Running,
			pending: r.PendingCommandID, acked: r.ContentionAcknowledged})
	}
	return out, nil
}

// serverCoresOn locks the core rows of the server (lockServerCores) and returns
// those on the node.
func serverCoresOn(ctx context.Context, tx pgx.Tx, nodeID, serverID string) ([]*coreRow, error) {
	rows, err := lockServerCores(ctx, tx, serverID)
	return slices.DeleteFunc(rows, func(c *coreRow) bool { return c.node != nodeID }), err
}

// freeCores are the topology indexes without a row (any role, D54).
func freeCores(r infra.Resources, rows []*coreRow) []int {
	held := map[int]bool{}
	for _, c := range rows {
		if !c.deleted {
			held[c.index] = true
		}
	}
	var out []int
	for _, c := range r.Cores {
		if !held[c.Index] {
			out = append(out, c.Index)
		}
	}
	slices.Sort(out)
	return out
}

// checkSharedPool is the D46 rule (with D51): after the change the shared
// pool must keep max(reserved_shared_cores × threads per core, ⌈largest
// limited shared ceiling / 100⌉) logical CPUs. An unlimited-CPU shared
// server beside dedicated cores needs every dedicated allocation of the node
// acknowledged; then it counts as needing one core. Without a topology
// there is no dedicated core and nothing to check (the daemon keeps its
// pool non-empty).
func checkSharedPool(r infra.Resources, cs []claim, rows []*coreRow) error {
	if len(r.Cores) == 0 {
		return nil
	}
	dedicated := 0
	anyRow, allAcked := false, true
	for _, c := range rows {
		if c.deleted {
			continue
		}
		anyRow = true
		allAcked = allAcked && c.acked
		if core, ok := r.Core(c.index); ok {
			dedicated += len(core.LogicalCPUs)
		}
	}
	pool := r.LogicalCPUs() - dedicated
	need := int(r.Settings.ReservedSharedCores) * r.ThreadsPerCore()
	unlimited := false
	for _, c := range cs {
		need = max(need, int((c.sharedCPU+99)/100))
		unlimited = unlimited || c.unlimitedC
	}
	if unlimited && anyRow {
		if !allAcked {
			return problem.New(apierrors.CpuCoresUnavailable, "An unlimited-CPU server shares the node with dedicated cores; confirm_unlimited_cpu_contention is required.")
		}
		need = max(need, 1)
	}
	if pool < max(need, 1) {
		return errCores
	}
	return nil
}

// allocate plans N dedicated cores for serverID: the server's current
// desired cores are kept up to N (lowest first), then come those that only its
// container still uses, and the rest are the lowest free indexes. pending marks
// the rows of a resource update. It reports whether the core set changed.
func allocate(r infra.Resources, rows []*coreRow, serverID string, n int, pending *string) ([]*coreRow, bool, error) {
	if len(r.Cores) == 0 {
		return rows, false, problem.New(apierrors.CpuCoresUnavailable, "The node has not reported its CPU topology.")
	}
	var mine []*coreRow
	for _, c := range rows {
		if c.server == serverID && c.desired && !c.deleted {
			mine = append(mine, c)
		}
	}
	slices.SortFunc(mine, func(a, b *coreRow) int { return a.index - b.index })
	changed := len(mine) != n
	if len(mine) >= n {
		// Shrinking (or unchanged): every current core stays desired until
		// the update is applied, which keeps the lowest n (applyCores).
		return rows, changed, nil
	}
	var used []*coreRow
	for _, c := range rows {
		if c.server == serverID && !c.desired && !c.deleted {
			used = append(used, c)
		}
	}
	free := freeCores(r, rows)
	need := n - len(mine)
	if need > len(used)+len(free) {
		return rows, false, errCores
	}
	slices.SortFunc(used, func(a, b *coreRow) int { return a.index - b.index })
	used = used[:min(need, len(used))]
	for _, c := range used {
		c.desired, c.pending = true, pending
	}
	for _, idx := range free[:need-len(used)] {
		rows = append(rows, &coreRow{index: idx, server: serverID, desired: true, pending: pending, added: true})
	}
	return rows, changed, nil
}

// writeCores persists the planned rows: inserts, flag changes, deletions.
func writeCores(ctx context.Context, tx pgx.Tx, nodeID string, rows []*coreRow, before map[int]coreRow) error {
	q := store.New(tx)
	for _, c := range rows {
		switch {
		case c.added && !c.deleted:
			if err := q.InsertCore(ctx, store.InsertCoreParams{NodeID: nodeID, CoreIndex: int32(c.index), ServerID: c.server, PendingCommandID: c.pending}); err != nil { //nolint:gosec // ≤ 255
				return dbErr("insert core", err)
			}
		case c.added:
		case c.deleted || (!c.desired && !c.running):
			if err := q.DeleteCore(ctx, store.DeleteCoreParams{NodeID: nodeID, CoreIndex: int32(c.index)}); err != nil { //nolint:gosec // ≤ 255
				return dbErr("delete core", err)
			}
		default:
			if b, ok := before[c.index]; ok && b.desired == c.desired && b.running == c.running && eqPtr(b.pending, c.pending) {
				continue
			}
			if err := q.SetCoreFlags(ctx, store.SetCoreFlagsParams{NodeID: nodeID, CoreIndex: int32(c.index), Desired: c.desired, Running: c.running, PendingCommandID: c.pending}); err != nil { //nolint:gosec // ≤ 255
				return dbErr("set core flags", err)
			}
		}
	}
	return nil
}

func snapshot(rows []*coreRow) map[int]coreRow {
	out := make(map[int]coreRow, len(rows))
	for _, c := range rows {
		out[c.index] = *c
	}
	return out
}

func eqPtr(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// jvmMode maps a stored mode.
func jvmMode(m string) jvm.Mode {
	switch m {
	case JVMProfile:
		return jvm.ModeProfile
	case JVMOff:
		return jvm.ModeOff
	default:
		return jvm.ModeAuto
	}
}

// planInput builds the planner input of the panel (D22): PoolCPUs is the
// node's logical CPUs (0 = unknown, no cap), DedicatedCPUs the logical CPUs
// of N whole cores, THP is never assumed.
func planInput(def format.Definition, imageLabel string, l Limits, cpu CPU, j JVMSettings, r infra.Resources) jvm.Input {
	in := jvm.Input{
		LimitMiB: uint32(l.MemoryMiB), CPUPercent: uint32(l.CPUPercent), UnlimitedCPU: l.UnlimitedCPU, //nolint:gosec // range-checked
		PoolCPUs: uint32(r.LogicalCPUs()), Mode: jvmMode(j.Mode), ExtraFlags: j.ExtraFlags, //nolint:gosec // ≤ 2048
	}
	if j.Profile != nil {
		in.Profile = *j.Profile
	}
	if cpu.Mode == CPUDedicated && cpu.DedicatedCores != nil {
		in.DedicatedCPUs = uint32(int(*cpu.DedicatedCores) * r.ThreadsPerCore()) //nolint:gosec // ≤ 512
	}
	if def.JVM() {
		in.Runtime = true
		if jm := imageOf(def, imageLabel).JavaMajor; jm != nil {
			in.JavaMajor = uint32(*jm) //nolint:gosec // 8..99 (validated)
		}
	}
	return in
}

// planErr maps a planner error to its JSON Pointer (AC-29).
func planErr(err error, j JVMSettings) error {
	var fe *jvm.FlagError
	switch {
	case errors.As(err, &fe):
		return problem.Validation(problem.Field("/jvm/extra_flags/"+strconv.Itoa(fe.Index), apierrors.ValidationFailed))
	case errors.Is(err, jvm.ErrMemoryTooSmall):
		return problem.Validation(problem.Field("/limits/memory_mib", apierrors.ValidationFailed))
	case errors.Is(err, jvm.ErrProfileUnsupported):
		return problem.Validation(problem.Field("/jvm/profile", apierrors.ValidationFailed))
	case j.Mode != JVMProfile && j.Profile != nil, j.Mode == JVMProfile && j.Profile == nil:
		return problem.Validation(problem.Field("/jvm/profile", apierrors.ValidationFailed))
	default:
		return problem.Validation(problem.Field("/jvm", apierrors.ValidationFailed))
	}
}

// MaxRenderedArgv bounds the rendered startup argv (§ Limits, JVM).
const MaxRenderedArgv = 128

// checkRendered renders the startup argv with the server's values (a test
// reference of the daemon's single-pass render, never sent anywhere) and
// applies D59 and SPEC-0002 D57 to it: outside the splice no element is
// planner-owned; the splice output holds each planner-owned flag at most
// once; the program rule holds on the whole argv. A shell-mode egg has no
// argv: its line never contains a value (SPEC-0002 D63, D65).
func checkRendered(def format.Definition, startupLabel string, srv Server, vals map[string]string, plan jvm.Plan) error {
	if def.Shell() {
		return nil
	}
	argv := startupOf(def, startupLabel).Argv
	ctx := renderContext(srv, vals, plan)
	var out []string
	seen := map[string]bool{}
	for _, a := range argv {
		if format.IsSplice(a, format.StartupElement, def.JVM()) {
			for _, f := range plan.Flags {
				if key := ownedKey(f); key != "" {
					if seen[key] {
						return problem.Validation(problem.Field("/jvm/extra_flags", apierrors.ValidationFailed))
					}
					seen[key] = true
				}
			}
			out = append(out, plan.Flags...)
			continue
		}
		el := renderOnce(a, ctx)
		if def.JVM() && jvm.PlannerOwned(el) {
			return problem.Validation(problem.Field("/variables", apierrors.ValidationFailed))
		}
		out = append(out, el)
	}
	if len(out) > MaxRenderedArgv {
		return problem.Validation(problem.Field("/jvm/extra_flags", apierrors.ValidationFailed))
	}
	if format.CheckProgram(out) != format.ProgramOK {
		return problem.Validation(problem.Field("/variables", apierrors.ValidationFailed))
	}
	return nil
}

// renderContext is the panel's copy of the daemon's template context for the
// render check: the allowlisted server keys, the node gateway placeholder
// and the variable values.
func renderContext(srv Server, vals map[string]string, plan jvm.Plan) map[string]string {
	ctx := map[string]string{
		"server.id": srv.ID, "server.memory_mib": strconv.Itoa(int(srv.Limits.MemoryMiB)),
		"server.heap_mib":    strconv.FormatUint(uint64(plan.HeapMiB), 10),
		"server.cpu_percent": strconv.Itoa(int(srv.Limits.CPUPercent)), "server.disk_mib": strconv.Itoa(int(srv.Limits.DiskMiB)),
		"server.container_port": strconv.Itoa(int(srv.ContainerPort)), "server.ip": "0.0.0.0",
		"server.bridge_host": BridgeHost(srv.ID), "node.gateway_ipv4": "0.0.0.0",
		// SPEC-0005 D6: the primary as the daemon renders it from the
		// spec's primary binding ("" and 0 without one).
		"server.primary_ip": srv.renderPrimaryIP, "server.primary_port": strconv.Itoa(int(srv.renderPrimaryPort)),
	}
	// SPEC-0017 D3: a host server binds the port and address of its primary.
	if srv.NetworkMode == NetworkHost && srv.renderPrimaryPort != 0 {
		ctx["server.container_port"], ctx["server.ip"] = ctx["server.primary_port"], ctx["server.primary_ip"]
	}
	for k, v := range vals {
		ctx["var."+k] = v
	}
	return ctx
}

// ownedKey names the planner-owned setting a flag sets ("" if none), so a
// splice that sets one twice is detected (D59).
func ownedKey(f string) string {
	if !jvm.PlannerOwned(f) {
		return ""
	}
	switch {
	case strings.HasPrefix(f, "-Xms"):
		return "Xms"
	case strings.HasPrefix(f, "-Xmx"):
		return "Xmx"
	case strings.HasPrefix(f, "-XX:"):
		name := strings.TrimLeft(strings.TrimPrefix(f, "-XX:"), "+-")
		name, _, _ = strings.Cut(name, "=")
		if strings.HasPrefix(name, "Use") && strings.HasSuffix(name, "GC") {
			return "GC"
		}
		return name
	}
	return f
}

// renderOnce substitutes every placeholder of t in one pass (S-05).
func renderOnce(t string, ctx map[string]string) string {
	var b strings.Builder
	renderTo(&b, t, ctx, math.MaxInt)
	return b.String()
}

// renderTo is renderOnce into b. It stops at the first value or text after
// which b has more than limit bytes.
func renderTo(b *strings.Builder, t string, ctx map[string]string, limit int) {
	rest := t
	for b.Len() <= limit {
		open := strings.Index(rest, "{{")
		if open < 0 {
			b.WriteString(rest)
			return
		}
		end := strings.Index(rest[open+2:], "}}")
		if end < 0 {
			b.WriteString(rest)
			return
		}
		b.WriteString(rest[:open])
		b.WriteString(ctx[rest[open+2:open+2+end]])
		rest = rest[open+2+end+2:]
	}
}

// BridgeHost is the server container's DNS alias on the Halvo bridge (D12):
// the server ID with "_" replaced by "-".
func BridgeHost(serverID string) string { return strings.ReplaceAll(serverID, "_", "-") }

// BridgeAddress is <alias>:<container_port> (D12).
func BridgeAddress(srv Server) string {
	return BridgeHost(srv.ID) + ":" + strconv.Itoa(int(srv.ContainerPort))
}

// resourceInput is a validated resource set of a create or an update.
type resourceInput struct {
	Limits  Limits
	CPU     CPU
	JVM     JVMSettings
	Confirm bool
}

// validateCPU checks the CPU mode against the limits (§ Behavior 8.1, D40).
func validateCPU(in resourceInput) error {
	var f []problem.FieldError
	if in.CPU.Mode == CPUDedicated {
		if in.CPU.DedicatedCores == nil || *in.CPU.DedicatedCores < 1 || *in.CPU.DedicatedCores > MaxDedicated {
			f = append(f, problem.Field("/cpu/dedicated_cores", apierrors.ValidationFailed))
		} else if in.Limits.CPUPercent != *in.CPU.DedicatedCores*100 {
			f = append(f, problem.Field("/limits/cpu_percent", apierrors.ValidationFailed))
		}
		if in.Limits.UnlimitedCPU {
			f = append(f, problem.Field("/limits/unlimited/cpu", apierrors.ValidationFailed))
		}
	} else if in.CPU.DedicatedCores != nil {
		f = append(f, problem.Field("/cpu/dedicated_cores", apierrors.ValidationFailed))
	}
	if len(f) > 0 {
		return problem.Validation(f...)
	}
	return nil
}

// planServer validates the JVM settings with the planner and the rendered
// argv for a server with the given resources (AC-29, D59) and returns the
// plan. A non-JVM egg takes only the default JVM settings.
func planServer(def format.Definition, srv Server, vals map[string]string, r infra.Resources) (jvm.Plan, error) {
	if !def.JVM() && !srv.JVM.IsDefault() {
		return jvm.Plan{}, problem.Validation(problem.Field("/jvm", apierrors.ValidationFailed))
	}
	plan, err := jvm.Compute(planInput(def, srv.ImageLabel, srv.Limits, srv.CPU, srv.JVM, r))
	if err != nil {
		return jvm.Plan{}, planErr(err, srv.JVM)
	}
	if err := checkRendered(def, srv.StartupLabel, srv, vals, plan); err != nil {
		return jvm.Plan{}, err
	}
	return plan, nil
}

// HeapMiB is the planner's heap for a stored server (Server.heap_mib); a
// plan that no longer computes falls back to the G1 heap of the limit.
func HeapMiB(def format.Definition, srv Server, r infra.Resources) uint32 {
	plan, err := jvm.Compute(planInput(def, srv.ImageLabel, srv.Limits, srv.CPU, srv.JVM, r))
	if err != nil {
		plan, _ = jvm.Compute(jvm.Input{LimitMiB: uint32(srv.Limits.MemoryMiB), CPUPercent: uint32(srv.Limits.CPUPercent)}) //nolint:gosec // range-checked
	}
	return plan.HeapMiB
}
