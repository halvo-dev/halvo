package servers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/panel/servers/transferstate"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Allocations and network of servers (SPEC-0005 § Behavior 1, 2; D1–D10,
// D37, D40, D44–D46, D53, D59, D60, D67, D68, D70).
//
// Lock order (internal/panel/doc.go, D37): the node row first — LockNode
// for every change of a server's desired allocation set, its primary or
// the node's committed count (create, admin build, client add, set primary,
// remove, node allocation create and delete), FOR SHARE otherwise (notes,
// start holds, message processing, GetServer) — then the allocation rows in
// ID order, then the server row. Because every desired-set change holds the
// node row exclusively, a transaction holding it FOR SHARE sees a stable
// set. No daemon call happens inside a transaction.

// ClientAllocationCreateRate is the client allocation create limit per
// server (§ Limits: 2 per minute).
const ClientAllocationCreateRate = 2

// Errors of § Error cases.
var (
	errAllocInUse      = problem.New(apierrors.AllocationInUse, "The allocation is assigned to or still held by a server.")
	errAllocIPv6       = problem.New(apierrors.AllocationUnavailable, "The node has no IPv6 on its Halvo network.")
	errAutoUnavailable = problem.New(apierrors.AutoAllocationUnavailable, "No free allocation is available.")
	errAllocLimit      = problem.New(apierrors.AllocationLimitReached, "The server has reached its allocation limit.")
	errAllocLocked     = problem.New(apierrors.Forbidden, "The allocation is locked; only an admin can remove it from the server.")
	errAllocNotFound   = problem.New(apierrors.NotFound, "The allocation does not exist.")
)

// AllocationView is a ServerAllocation (D44: running = the server's
// running container binds it).
type AllocationView struct {
	infra.Allocation
	Primary bool
	Running bool
}

func viewOf(srv Server, a infra.Allocation) AllocationView {
	v := AllocationView{Allocation: a}
	v.Primary = srv.PrimaryAllocationID != nil && *srv.PrimaryAllocationID == a.ID
	v.Running = a.Hold != nil && a.Hold.ServerID == srv.ID && a.Hold.State == infra.HoldRunning
	return v
}

// primaryFirst orders a server's allocations: the primary, then by (ip,
// port) as stored (§ Behavior 2.5).
func primaryFirst(srv Server, allocs []infra.Allocation) []infra.Allocation {
	out := make([]infra.Allocation, 0, len(allocs))
	for _, a := range allocs {
		if srv.PrimaryAllocationID != nil && a.ID == *srv.PrimaryAllocationID {
			out = append(out, a)
		}
	}
	for _, a := range allocs {
		if srv.PrimaryAllocationID == nil || a.ID != *srv.PrimaryAllocationID {
			out = append(out, a)
		}
	}
	return out
}

// Bindings builds ServerSpec.ports (§ Behavior 2.5, D6): the primary first
// with the server's container_port, every other allocation 1:1.
//
// A server with its own address publishes no host port (SPEC-0013 D3, D31(1);
// SPEC-0017 D4): its bindings are the empty set, which is also what its
// port-set hash covers (D25(19)); an own address is never a binding. A host
// server publishes nothing either, but binds these ports itself.
func Bindings(srv Server, allocs []infra.Allocation) []*daemonv1.PortBinding {
	out := make([]*daemonv1.PortBinding, 0, len(allocs))
	if srv.NetworkMode == NetworkMacvlan {
		return out
	}
	for _, a := range primaryFirst(srv, allocs) {
		if a.Macvlan() {
			continue
		}
		b := &daemonv1.PortBinding{HostIp: a.IP, HostPort: uint32(a.Port), ContainerPort: uint32(a.Port)} //nolint:gosec // 1024–65535
		if srv.PrimaryAllocationID != nil && a.ID == *srv.PrimaryAllocationID {
			b.Primary = true
			b.ContainerPort = uint32(srv.ContainerPort) //nolint:gosec // 1024–65535
		}
		out = append(out, b)
	}
	return out
}

// PortSetHash is the D70 encoding of a binding set: sorted by (host_ip as
// bytes, host_port, container_port, primary), one line
// "<host_ip>|<host_port>|<container_port>|<0|1>\n" each, lowercase SHA-256
// hex of the concatenation.
func PortSetHash(bs []*daemonv1.PortBinding) string {
	sorted := slices.Clone(bs)
	slices.SortFunc(sorted, func(a, b *daemonv1.PortBinding) int {
		if c := strings.Compare(a.GetHostIp(), b.GetHostIp()); c != 0 {
			return c
		}
		if a.GetHostPort() != b.GetHostPort() {
			return cmpU(a.GetHostPort(), b.GetHostPort())
		}
		if a.GetContainerPort() != b.GetContainerPort() {
			return cmpU(a.GetContainerPort(), b.GetContainerPort())
		}
		return cmpBool(a.GetPrimary(), b.GetPrimary())
	})
	var sb strings.Builder
	for _, b := range sorted {
		p := "0"
		if b.GetPrimary() {
			p = "1"
		}
		sb.WriteString(b.GetHostIp() + "|" + strconv.FormatUint(uint64(b.GetHostPort()), 10) + "|" +
			strconv.FormatUint(uint64(b.GetContainerPort()), 10) + "|" + p + "\n")
	}
	sum := sha256.Sum256([]byte(sb.String()))
	return hex.EncodeToString(sum[:])
}

func cmpU(a, b uint32) int {
	if a < b {
		return -1
	}
	return 1
}

func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a:
		return -1
	default:
		return 1
	}
}

// addNetwork completes a spec with ports, suspended and egress_ip
// (§ Behavior 2.5, D10, D30) from the transaction's view.
func (s *Service) addNetwork(ctx context.Context, tx pgx.Tx, spec *daemonv1.ServerSpec, srv Server) error {
	allocs, err := s.Infra.ServerAllocations(ctx, tx, srv.ID)
	if err != nil {
		return err
	}
	spec.Ports = Bindings(srv, allocs)
	spec.Suspended = srv.SuspendedAt != nil
	if srv.ForceOutgoingIP && checkForcedEgress(srv.NetworkMode) == nil {
		for _, a := range allocs {
			if srv.PrimaryAllocationID != nil && a.ID == *srv.PrimaryAllocationID {
				spec.EgressIp = a.IP
			}
		}
	}
	// SPEC-0013 D1, D3 (TASK-0123): ServerSpec.network.
	return s.addServerNetwork(ctx, tx, spec, srv, srv.NodeID, allocs)
}

// AllocationSelection is ServerCreateRequest.allocations (D5): explicit
// free allocations of the node, or automatic selection.
type AllocationSelection struct {
	PrimaryID     string         `json:"primary_id,omitempty"`
	AdditionalIDs []string       `json:"additional_ids,omitempty"`
	Auto          *AutoSelection `json:"auto,omitempty"`
}

// AutoSelection is AutoAllocationRequest.
type AutoSelection struct {
	IP        *string `json:"ip"`
	PortStart *int32  `json:"port_start"`
	PortEnd   *int32  `json:"port_end"`
	Dedicated bool    `json:"dedicated_ip"`
	Count     int     `json:"count"`
	// Ranges are the merged port ranges of a deployment, which has neither an
	// IP nor PortStart and PortEnd then.
	Ranges []PortRange `json:"-"`
}

// selectForCreate locks and returns the allocations of a new server, the
// primary first (§ Behavior 2.1). The caller holds the node row (LockNode).
func (s *Service) selectForCreate(ctx context.Context, tx pgx.Tx, srvID, nodeID string, r infra.Resources, sel *AllocationSelection) ([]infra.Allocation, error) {
	if sel == nil {
		return nil, nil
	}
	var want []string
	if sel.Auto != nil {
		var err error
		if want, err = s.pickIDs(ctx, tx, nodeID, r, *sel.Auto); err != nil {
			return nil, err
		}
	} else {
		want = append([]string{sel.PrimaryID}, sel.AdditionalIDs...)
	}
	locked, err := s.Infra.LockAllocations(ctx, tx, want)
	if err != nil {
		return nil, err
	}
	out := make([]infra.Allocation, 0, len(want))
	var fields []problem.FieldError
	for i, id := range want {
		ptr := "/allocations/primary_id"
		if i > 0 {
			ptr = "/allocations/additional_ids/" + strconv.Itoa(i-1)
		}
		if sel.Auto != nil {
			ptr = "/allocations/auto"
		}
		a, ok := locked[id]
		if !ok || a.NodeID != nodeID {
			fields = append(fields, problem.Field(ptr, apierrors.ValidationFailed))
			continue
		}
		out = append(out, a)
	}
	if len(fields) > 0 {
		return nil, problem.Validation(fields...)
	}
	for _, a := range out {
		if !a.FreeFor(srvID) || a.Hold != nil {
			if sel.Auto != nil {
				return nil, errAutoUnavailable
			}
			return nil, errAllocInUse
		}
		if a.IPv6() && !r.IPv6() {
			return nil, errAllocIPv6
		}
	}
	return out, nil
}

// pickAuto chooses count free allocations (D5, D46): the lowest free ports
// on ip if given, on an address without any desired holder or hold if
// dedicated, inside the port range if given; IPv6 only on a node with IPv6
// (D40). Under the node row lock (LockNode) the choice cannot change before the
// rows are locked.
func (s *Service) pickAuto(ctx context.Context, tx pgx.Tx, nodeID string, r infra.Resources, a AutoSelection) ([]infra.Allocation, error) {
	lo, hi := int32(infra.MinAllocationPort), int32(infra.MaxAllocationPort)
	if a.PortStart != nil {
		lo = *a.PortStart
	}
	if a.PortEnd != nil {
		hi = *a.PortEnd
	}
	count := max(a.Count, 1)
	if a.IP != nil && strings.Contains(*a.IP, ":") && !r.IPv6() {
		return nil, errAllocIPv6
	}
	if !a.Dedicated {
		rows, err := s.Infra.FreeAllocations(ctx, tx, nodeID, infra.FreeFilter{IP: a.IP, IPv6Allowed: r.IPv6(), PortStart: lo, PortEnd: hi, Limit: count})
		if err != nil {
			return nil, err
		}
		if len(rows) < count {
			return nil, errAutoUnavailable
		}
		return rows, nil
	}
	addrs, err := s.Infra.DedicatedAddresses(ctx, tx, nodeID, r.IPv6())
	if err != nil {
		return nil, err
	}
	for _, ip := range addrs {
		if a.IP != nil && *a.IP != ip {
			continue
		}
		rows, err := s.Infra.FreeAllocations(ctx, tx, nodeID, infra.FreeFilter{IP: &ip, IPv6Allowed: r.IPv6(), PortStart: lo, PortEnd: hi, Limit: count})
		if err != nil {
			return nil, err
		}
		if len(rows) >= count {
			return rows, nil
		}
	}
	return nil, errAutoUnavailable
}

// pickIDs is pickAuto for a new server, also from several port ranges
// (SPEC-0017 D8), and returns the IDs.
func (s *Service) pickIDs(ctx context.Context, tx pgx.Tx, nodeID string, r infra.Resources, a AutoSelection) ([]string, error) {
	if len(a.Ranges) == 0 {
		picked, err := s.pickAuto(ctx, tx, nodeID, r, a)
		out := make([]string, 0, len(picked))
		for _, p := range picked {
			out = append(out, p.ID)
		}
		return out, err
	}
	count := max(a.Count, 1)
	starts, ends := make([]int32, len(a.Ranges)), make([]int32, len(a.Ranges))
	for i, p := range a.Ranges {
		starts[i], ends[i] = p.Start, p.End
	}
	out, err := store.New(tx).FreeAllocationsInRanges(ctx, store.FreeAllocationsInRangesParams{NodeID: nodeID, Ipv6Allowed: r.IPv6(),
		PortStarts: starts, PortEnds: ends, Dedicated: a.Dedicated, Max: int32(count)}) //nolint:gosec // 1 for a deployment
	if err != nil {
		return nil, dbErr("free allocations in ranges", err)
	}
	if len(out) < count {
		return nil, errAutoUnavailable
	}
	return out, nil
}

// assignForCreate stores the allocations of a new server in the D45 order:
// the server row exists without a primary, the allocations are assigned,
// the primary is set last; then the network settings.
func (s *Service) assignForCreate(ctx context.Context, tx pgx.Tx, srv Server, allocs []infra.Allocation, limit *int32, force bool) error {
	if err := s.Infra.CheckCapacity(ctx, tx, srv.NodeID, portCount(allocs)); err != nil {
		return err
	}
	if force {
		if err := checkForcedEgress(srv.NetworkMode); err != nil {
			return err
		}
	}
	for _, a := range allocs {
		if err := s.Infra.Assign(ctx, tx, a.ID, srv.ID); err != nil {
			return errAllocInUse
		}
	}
	q := store.New(tx)
	if len(allocs) > 0 {
		if err := q.SetPrimaryAllocation(ctx, store.SetPrimaryAllocationParams{ID: srv.ID, PrimaryAllocationID: &allocs[0].ID}); err != nil {
			return dbErr("set primary", err)
		}
	}
	if force && !egressCapable(allocs) {
		return problem.Validation(problem.Field("/force_outgoing_ip", apierrors.ValidationFailed))
	}
	return dbErr2("set network", q.SetServerNetwork(ctx, store.SetServerNetworkParams{ID: srv.ID, AllocationLimit: limit, ForceOutgoingIp: force}))
}

// egressCapable reports whether the primary (the first allocation) is a
// concrete, non-loopback address (D10).
func egressCapable(primaryFirst []infra.Allocation) bool {
	return len(primaryFirst) > 0 && !primaryFirst[0].Wildcard() && !primaryFirst[0].Loopback()
}

// BuildInput is ServerAllocationsUpdate (D9).
type BuildInput struct {
	ExpectedGeneration int64
	AddIDs             []string
	RemoveIDs          []string
	PrimarySet         bool    // primary_id present
	PrimaryID          *string // nil with PrimarySet: null
	LimitSet           bool
	Limit              *int32
	Force              *bool
}

// AllocationsResult is ServerAllocationsResult (D53).
type AllocationsResult struct {
	Generation  int64
	Allocations []AllocationView
	Limit       *int32
	Force       bool
}

// UpdateAllocations is the admin build (§ Behavior 2.2, D9, D45, D68).
func (s *Service) UpdateAllocations(ctx context.Context, subj authz.Subject, serverID string, in BuildInput) (AllocationsResult, error) {
	if err := s.adminServerCheck(ctx, subj, permissions.AdminServersAllocations, serverID); err != nil {
		return AllocationsResult{}, err
	}
	first, err := s.load(ctx, s.Pool, serverID)
	if err != nil {
		return AllocationsResult{}, err
	}
	var out AllocationsResult
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockNode(ctx, tx, first.NodeID); err != nil {
			return err
		}
		if out, err = s.updateAllocationsTx(ctx, tx, subj, serverID, in); err != nil {
			return err
		}
		return s.runBeforeCommit(ctx, tx)
	})
	return out, err
}

// updateAllocationsTx is UpdateAllocations in tx, which holds the node of the
// server with LockNode.
func (s *Service) updateAllocationsTx(ctx context.Context, tx pgx.Tx, subj authz.Subject, serverID string, in BuildInput) (AllocationsResult, error) {
	current, err := s.Infra.ServerAllocations(ctx, tx, serverID)
	if err != nil {
		return AllocationsResult{}, err
	}
	lockIDs := slices.Concat(in.AddIDs, in.RemoveIDs)
	for _, a := range current {
		lockIDs = append(lockIDs, a.ID)
	}
	locked, err := s.Infra.LockAllocations(ctx, tx, lockIDs)
	if err != nil {
		return AllocationsResult{}, err
	}
	srv, err := s.lockAndLoad(ctx, tx, serverID)
	if err != nil {
		return AllocationsResult{}, err
	}
	if err := s.recheckAdmin(ctx, tx, subj, srv, permissions.AdminServersAllocations); err != nil {
		return AllocationsResult{}, err
	}
	// SPEC-0011 D29: 409 server_transferring before any change.
	if err := transferstate.Conflict(ctx, tx, srv.ID); err != nil {
		return AllocationsResult{}, err
	}
	if srv.DeletionState != nil {
		return AllocationsResult{}, problem.New(apierrors.ServerDeleting, "The server is being deleted.")
	}
	if srv.ConfigGeneration != in.ExpectedGeneration {
		return AllocationsResult{}, problem.New(apierrors.Conflict, "The server changed; reload it and retry.")
	}
	// SPEC-0013 D3, D31(1), D32(3), SPEC-0017 D3, D4: a server keeps its
	// one own address, and only a bridge server has forced egress; an own
	// address is never selectable for another server.
	if in.Force != nil && *in.Force {
		if err := checkForcedEgress(srv.NetworkMode); err != nil {
			return AllocationsResult{}, err
		}
		// A server that has it from before the node's Docker ran rootless
		// keeps it until it is switched off, so its other settings can change.
		if !srv.ForceOutgoingIP {
			node, err := s.Infra.GetNode(ctx, tx, srv.NodeID)
			if err != nil {
				return AllocationsResult{}, err
			}
			if !hasForcedEgress(node) {
				return AllocationsResult{}, errForceRootless("The Docker of the server's node runs without root rights, so the node has no outgoing IP per server.")
			}
		}
	}
	if (srv.NetworkMode == NetworkMacvlan || ownAddress(current)) &&
		(len(in.AddIDs) > 0 || len(in.RemoveIDs) > 0 || (in.PrimarySet && !eqPtr(in.PrimaryID, srv.PrimaryAllocationID))) {
		return AllocationsResult{}, errOwnAddress
	}
	for _, id := range in.AddIDs {
		if a, ok := locked[id]; ok && a.Macvlan() {
			return AllocationsResult{}, errAllocInUse
		}
	}
	r, err := s.Infra.NodeResources(ctx, tx, srv.NodeID)
	if err != nil {
		return AllocationsResult{}, err
	}
	primary, err := planBuild(srv, current, locked, in, r)
	if err != nil {
		return AllocationsResult{}, err
	}
	// D68: the node's final desired-or-held union. An added allocation
	// without a hold joins it (a held one is counted already); a
	// removed one without a hold leaves it, a removed but held one
	// stays counted (releasing) until absence is confirmed.
	delta := 0
	for _, id := range in.AddIDs {
		if a := locked[id]; a.Hold == nil {
			delta++
		}
	}
	for _, id := range in.RemoveIDs {
		if a := locked[id]; a.Hold == nil {
			delta--
		}
	}
	if err := s.Infra.CheckCapacity(ctx, tx, srv.NodeID, delta); err != nil {
		return AllocationsResult{}, err
	}
	force := srv.ForceOutgoingIP
	if in.Force != nil {
		force = *in.Force
	}
	limit := srv.AllocationLimit
	if in.LimitSet {
		limit = in.Limit
	}
	if force {
		var p []infra.Allocation
		if primary != nil {
			p = []infra.Allocation{locked[*primary]}
		}
		if !egressCapable(p) {
			return AllocationsResult{}, problem.Validation(problem.Field("/force_outgoing_ip", apierrors.ValidationFailed))
		}
	}
	portsChanged := len(in.AddIDs) > 0 || len(in.RemoveIDs) > 0 || !eqPtr(primary, srv.PrimaryAllocationID)
	if err := s.applySet(ctx, tx, srv, in.AddIDs, in.RemoveIDs, primary); err != nil {
		return AllocationsResult{}, err
	}
	q := store.New(tx)
	if err := q.SetServerNetwork(ctx, store.SetServerNetworkParams{ID: srv.ID, AllocationLimit: limit, ForceOutgoingIp: force}); err != nil {
		return AllocationsResult{}, dbErr("set network", err)
	}
	if portsChanged || force != srv.ForceOutgoingIP {
		gen, err := q.BumpGeneration(ctx, srv.ID)
		if err != nil {
			return AllocationsResult{}, dbErr("bump generation", err)
		}
		srv.Generation, srv.ConfigGeneration = gen.Generation, gen.ConfigGeneration
	}
	changed := activity.Changed(activity.Field("allocations", len(in.AddIDs) > 0 || len(in.RemoveIDs) > 0),
		activity.Field("primary_allocation_id", !eqPtr(primary, srv.PrimaryAllocationID)),
		activity.Field("allocation_limit", !eqPtr32(limit, srv.AllocationLimit)), activity.Field("force_outgoing_ip", force != srv.ForceOutgoingIP))
	if len(changed) > 0 {
		p, err := activity.Properties(genactivity.AdminServerAllocationsProperties{Changed: changed})
		if err != nil {
			return AllocationsResult{}, err
		}
		if err := s.recordAdmin(ctx, tx, subj, srv.ID, genactivity.AdminServerAllocations, p, serverSubject(srv.ID)); err != nil {
			return AllocationsResult{}, err
		}
	}
	srv.PrimaryAllocationID, srv.AllocationLimit, srv.ForceOutgoingIP = primary, limit, force
	now, err := s.Infra.ServerAllocations(ctx, tx, srv.ID)
	if err != nil {
		return AllocationsResult{}, err
	}
	return AllocationsResult{Generation: srv.ConfigGeneration, Limit: limit, Force: force, Allocations: views(srv, now)}, nil
}

func views(srv Server, allocs []infra.Allocation) []AllocationView {
	out := make([]AllocationView, 0, len(allocs))
	for _, a := range primaryFirst(srv, allocs) {
		out = append(out, viewOf(srv, a))
	}
	return out
}

// planBuild validates an admin build against the locked rows and returns the
// final primary (D9, D40, D44).
func planBuild(srv Server, current []infra.Allocation, locked map[string]infra.Allocation, in BuildInput, r infra.Resources) (*string, error) {
	var fields []problem.FieldError
	seen := map[string]bool{}
	mine := map[string]bool{}
	for _, a := range current {
		mine[a.ID] = true
	}
	for i, id := range in.AddIDs {
		ptr := "/add_ids/" + strconv.Itoa(i)
		a, ok := locked[id]
		switch {
		case seen[id], !ok, a.NodeID != srv.NodeID, mine[id]:
			fields = append(fields, problem.Field(ptr, apierrors.ValidationFailed))
		}
		seen[id] = true
	}
	for i, id := range in.RemoveIDs {
		ptr := "/remove_ids/" + strconv.Itoa(i)
		if seen[id] || !mine[id] {
			fields = append(fields, problem.Field(ptr, apierrors.ValidationFailed))
		}
		seen[id] = true
	}
	if len(fields) > 0 {
		return nil, problem.Validation(fields...)
	}
	final := []string{}
	removed := map[string]bool{}
	for _, id := range in.RemoveIDs {
		removed[id] = true
	}
	for _, a := range current {
		if !removed[a.ID] {
			final = append(final, a.ID)
		}
	}
	final = append(final, in.AddIDs...)
	if len(final) > infra.MaxAllocationsPerServer {
		return nil, problem.Validation(problem.Field("/add_ids", apierrors.ValidationFailed))
	}
	primary := srv.PrimaryAllocationID
	if in.PrimarySet {
		primary = in.PrimaryID
	}
	switch {
	case len(final) == 0:
		if primary != nil && in.PrimarySet {
			return nil, problem.Validation(problem.Field("/primary_id", apierrors.ValidationFailed))
		}
		primary = nil
	case primary == nil || !slices.Contains(final, *primary):
		// D9: removing the primary needs a new one in the same request
		// unless every allocation is removed.
		return nil, problem.Validation(problem.Field("/primary_id", apierrors.ValidationFailed))
	}
	for _, id := range in.AddIDs {
		a := locked[id]
		if !a.FreeFor(srv.ID) {
			return nil, errAllocInUse
		}
		if a.IPv6() && !r.IPv6() {
			return nil, errAllocIPv6
		}
	}
	return primary, nil
}

// applySet changes a server's desired set in the D45 order: assign the
// additions, move the primary (to a remaining or added allocation, or
// NULL), then release the removals (desired holder and notes cleared, a
// hold becomes releasing).
func (s *Service) applySet(ctx context.Context, tx pgx.Tx, srv Server, add, remove []string, primary *string) error {
	for _, id := range add {
		if err := s.Infra.Assign(ctx, tx, id, srv.ID); err != nil {
			return errAllocInUse
		}
	}
	if !eqPtr(primary, srv.PrimaryAllocationID) {
		if err := store.New(tx).SetPrimaryAllocation(ctx, store.SetPrimaryAllocationParams{ID: srv.ID, PrimaryAllocationID: primary}); err != nil {
			return dbErr("set primary", err)
		}
	}
	for _, id := range remove {
		if err := s.Infra.Release(ctx, tx, id, srv.ID); err != nil {
			return dbErr("release allocation", err)
		}
	}
	return nil
}

func (s *Service) runBeforeCommit(ctx context.Context, tx pgx.Tx) error {
	if fn := s.beforeCommit.Load(); fn != nil && *fn != nil {
		return (*fn)(ctx, tx)
	}
	return nil
}

// ListAllocations returns a server's allocations (server.allocations.read).
func (s *Service) ListAllocations(ctx context.Context, subj authz.Subject, serverID string) ([]AllocationView, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return nil, err
	}
	if err := s.Authz.Check(ctx, subj, permissions.ServerAllocationsRead, srv.resource()); err != nil {
		return nil, denied(err)
	}
	allocs, err := s.Infra.ServerAllocations(ctx, nil, srv.ID)
	if err != nil {
		return nil, err
	}
	return views(srv, allocs), nil
}

// AddAllocation is the client self-service addition (§ Behavior 2.3, D8,
// D46, D68): the lowest free allocation on the primary's address inside the
// node's range, else a new one at the lowest unused port there; the limit
// and the node count are checked under the node row lock (LockNode, S-11).
func (s *Service) AddAllocation(ctx context.Context, subj authz.Subject, serverID string, idemKey *string, encode func(AllocationView) ([]byte, error)) (CreateResult, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return CreateResult{}, err
	}
	if err := s.Authz.Check(ctx, subj, permissions.ServerAllocationsCreate, srv.resource()); err != nil {
		return CreateResult{}, denied(err)
	}
	if ok, retry, err := s.allocLimiter().Allow(ctx, srv.ID); err != nil {
		return CreateResult{}, err
	} else if !ok {
		return CreateResult{}, problem.RateLimited(retry)
	}
	reqHash := sha256.Sum256([]byte("createServerAllocation\x00" + srv.ID))
	var res CreateResult
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// The server is locked before its allocations: only transactions that
		// hold the node row lock those (doc.go).
		var cur Server
		replay, err := s.withIdempotencyKey(ctx, tx, subj, idemKey, reqHash, func() (err error) {
			if err = s.Infra.LockNode(ctx, tx, srv.NodeID); err != nil {
				return err
			}
			cur, err = s.lockAndLoad(ctx, tx, srv.ID)
			return err
		})
		if err != nil {
			return err
		}
		if replay != nil {
			res = *replay
			return errReplay
		}
		if cur.NodeID != srv.NodeID {
			return transferstate.ErrTransferring // it moved; the locked node is the old one
		}
		r, err := s.Infra.NodeResources(ctx, tx, cur.NodeID)
		if err != nil {
			return err
		}
		allocs, err := s.Infra.ServerAllocations(ctx, tx, cur.ID)
		if err != nil {
			return err
		}
		var primary *infra.Allocation
		for i := range allocs {
			if cur.PrimaryAllocationID != nil && allocs[i].ID == *cur.PrimaryAllocationID {
				primary = &allocs[i]
			}
		}
		// D8, D44: the limit counts every allocation of the server, also a
		// removed one its container may still bind (a hold without the
		// desired holder), so remove-and-add cannot exceed it while running.
		held, err := s.Infra.HeldBy(ctx, tx, cur.ID)
		if err != nil {
			return err
		}
		count := len(allocs)
		for _, a := range held {
			if a.ServerID == nil {
				count++
			}
		}
		switch {
		case cur.NetworkMode == NetworkMacvlan, ownAddress(allocs):
			// SPEC-0013 D32(3): every port is on its own address.
			return errOwnAddress
		case primary == nil, r.AutoAllocation == nil, !r.AutoAllocation.Enabled:
			return errAutoUnavailable
		case cur.AllocationLimit == nil, count >= int(*cur.AllocationLimit):
			return errAllocLimit
		case primary.IPv6() && !r.IPv6():
			return errAllocIPv6
		}
		ip := primary.IP
		free, err := s.Infra.FreeAllocations(ctx, tx, cur.NodeID, infra.FreeFilter{IP: &ip, IPv6Allowed: r.IPv6(),
			PortStart: r.AutoAllocation.PortStart, PortEnd: r.AutoAllocation.PortEnd, Limit: 1})
		if err != nil {
			return err
		}
		var pick infra.Allocation
		if len(free) == 1 {
			locked, err := s.Infra.LockAllocations(ctx, tx, []string{free[0].ID})
			if err != nil {
				return err
			}
			pick = locked[free[0].ID]
		} else {
			created, ok, err := s.Infra.CreateAt(ctx, tx, cur.NodeID, ip, r.AutoAllocation.PortStart, r.AutoAllocation.PortEnd, r.DaemonPorts())
			if err != nil {
				return err
			}
			if !ok {
				return errAutoUnavailable
			}
			pick = created
		}
		if err := s.Infra.CheckCapacity(ctx, tx, cur.NodeID, 1); err != nil {
			return err
		}
		// SPEC-0011 D29: 409 server_transferring before any change.
		if err := transferstate.Conflict(ctx, tx, cur.ID); err != nil {
			return err
		}
		// S-01, D15, D30: decide again on the locked row with fresh grants.
		if err := s.recheckClient(ctx, tx, subj, cur, permissions.ServerAllocationsCreate); err != nil {
			return err
		}
		if err := s.Infra.Assign(ctx, tx, pick.ID, cur.ID); err != nil {
			return errAutoUnavailable
		}
		if _, err := store.New(tx).BumpGeneration(ctx, cur.ID); err != nil {
			return dbErr("bump generation", err)
		}
		a, err := s.Infra.GetAllocation(ctx, tx, pick.ID)
		if err != nil {
			return err
		}
		if err := s.recordAllocation(ctx, tx, subj, cur, genactivity.ServerAllocationCreate, a, nil); err != nil {
			return err
		}
		body, err := encode(viewOf(cur, a))
		if err != nil {
			return err
		}
		if err := s.storeIdempotency(ctx, tx, subj, idemKey, body); err != nil {
			return err
		}
		res = CreateResult{Body: body}
		return s.runBeforeCommit(ctx, tx)
	})
	if errors.Is(err, errReplay) {
		return res, nil
	}
	return res, err
}

func (s *Service) allocLimiter() *ratelimit.Limiter {
	l, _ := ratelimit.New(s.Pool, s.Clock, "client_allocation_create", ClientAllocationCreateRate, time.Minute)
	return l
}

// ownAllocation loads an allocation of the server for a client operation;
// another server's allocation is the same 404 as a missing one (D21).
func ownAllocation(a infra.Allocation, err error, serverID string) (infra.Allocation, error) {
	if err != nil {
		if errors.Is(err, infra.ErrAllocationNotFound) {
			return infra.Allocation{}, errAllocNotFound
		}
		return infra.Allocation{}, err
	}
	if a.ServerID == nil || *a.ServerID != serverID {
		return infra.Allocation{}, errAllocNotFound
	}
	return a, nil
}

// UpdateAllocationNotes sets the notes of one of the server's allocations
// (server.allocations.update); notes are not daemon-relevant (D7).
func (s *Service) UpdateAllocationNotes(ctx context.Context, subj authz.Subject, serverID, allocID string, notes *string) (AllocationView, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return AllocationView{}, err
	}
	if err := s.Authz.Check(ctx, subj, permissions.ServerAllocationsUpdate, srv.resource()); err != nil {
		return AllocationView{}, denied(err)
	}
	var out AllocationView
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockNodeShare(ctx, tx, srv.NodeID); err != nil {
			return err
		}
		locked, err := s.Infra.LockAllocations(ctx, tx, []string{allocID})
		if err != nil {
			return err
		}
		a, ok := locked[allocID]
		if !ok {
			return errAllocNotFound
		}
		if _, err := ownAllocation(a, nil, srv.ID); err != nil {
			return err
		}
		cur, err := s.lockAndLoad(ctx, tx, srv.ID)
		if err != nil {
			return err
		}
		// SPEC-0011 D29: 409 server_transferring before any change.
		if err := transferstate.Conflict(ctx, tx, cur.ID); err != nil {
			return err
		}
		if err := s.recheckClient(ctx, tx, subj, cur, permissions.ServerAllocationsUpdate); err != nil {
			return err
		}
		if ok, err := s.Infra.SetNotes(ctx, tx, allocID, srv.ID, notes); err != nil {
			return err
		} else if !ok {
			return errAllocNotFound
		}
		if !eqPtr(a.Notes, notes) {
			if err := s.recordAllocation(ctx, tx, subj, cur, genactivity.ServerAllocationUpdate, a, []string{"notes"}); err != nil {
				return err
			}
		}
		a.Notes = notes
		out = viewOf(cur, a)
		return nil
	})
	return out, err
}

// SetPrimary makes one of the server's allocations its primary
// (server.allocations.update); it bumps the generation (D7: applies at the
// next start).
func (s *Service) SetPrimary(ctx context.Context, subj authz.Subject, serverID, allocID string) (AllocationView, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return AllocationView{}, err
	}
	if err := s.Authz.Check(ctx, subj, permissions.ServerAllocationsUpdate, srv.resource()); err != nil {
		return AllocationView{}, denied(err)
	}
	var out AllocationView
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockNode(ctx, tx, srv.NodeID); err != nil {
			return err
		}
		lockIDs := []string{allocID}
		if srv.PrimaryAllocationID != nil {
			lockIDs = append(lockIDs, *srv.PrimaryAllocationID)
		}
		locked, err := s.Infra.LockAllocations(ctx, tx, lockIDs)
		if err != nil {
			return err
		}
		cur, err := s.lockAndLoad(ctx, tx, srv.ID)
		if err != nil {
			return err
		}
		// SPEC-0011 D29: 409 server_transferring before any change.
		if err := transferstate.Conflict(ctx, tx, cur.ID); err != nil {
			return err
		}
		if err := s.recheckClient(ctx, tx, subj, cur, permissions.ServerAllocationsUpdate); err != nil {
			return err
		}
		a, ok := locked[allocID]
		if !ok {
			return errAllocNotFound
		}
		if _, err := ownAllocation(a, nil, cur.ID); err != nil {
			return err
		}
		if cur.ForceOutgoingIP && !egressCapable([]infra.Allocation{a}) {
			// D10: forced egress needs a concrete, non-loopback primary;
			// only an admin build can turn it off.
			return problem.New(apierrors.ValidationFailed, "Forced outgoing IP needs a concrete, non-loopback primary allocation.")
		}
		if cur.PrimaryAllocationID == nil || *cur.PrimaryAllocationID != allocID {
			q := store.New(tx)
			if err := q.SetPrimaryAllocation(ctx, store.SetPrimaryAllocationParams{ID: cur.ID, PrimaryAllocationID: &allocID}); err != nil {
				return dbErr("set primary", err)
			}
			if _, err := q.BumpGeneration(ctx, cur.ID); err != nil {
				return dbErr("bump generation", err)
			}
			cur.PrimaryAllocationID = &allocID
			if err := s.recordAllocation(ctx, tx, subj, cur, genactivity.ServerAllocationPrimary, a, nil); err != nil {
				return err
			}
		}
		out = viewOf(cur, a)
		return s.runBeforeCommit(ctx, tx)
	})
	return out, err
}

// RemoveAllocation removes a non-primary allocation from the server
// (server.allocations.delete): its notes are cleared and a hold becomes
// releasing (D44, D59); the primary is 409 conflict.
func (s *Service) RemoveAllocation(ctx context.Context, subj authz.Subject, serverID, allocID string) error {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return err
	}
	if err := s.Authz.Check(ctx, subj, permissions.ServerAllocationsDelete, srv.resource()); err != nil {
		return denied(err)
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockNode(ctx, tx, srv.NodeID); err != nil {
			return err
		}
		locked, err := s.Infra.LockAllocations(ctx, tx, []string{allocID})
		if err != nil {
			return err
		}
		cur, err := s.lockAndLoad(ctx, tx, srv.ID)
		if err != nil {
			return err
		}
		// SPEC-0011 D29: 409 server_transferring before any change.
		if err := transferstate.Conflict(ctx, tx, cur.ID); err != nil {
			return err
		}
		if err := s.recheckClient(ctx, tx, subj, cur, permissions.ServerAllocationsDelete); err != nil {
			return err
		}
		a, ok := locked[allocID]
		if !ok {
			return errAllocNotFound
		}
		if _, err := ownAllocation(a, nil, cur.ID); err != nil {
			return err
		}
		if a.Macvlan() || cur.NetworkMode == NetworkMacvlan {
			return errOwnAddress // SPEC-0013 D32(3)
		}
		if cur.PrimaryAllocationID != nil && *cur.PrimaryAllocationID == allocID {
			return problem.New(apierrors.Conflict, "The primary allocation cannot be removed; set another primary first.")
		}
		// TASK-0537: only who may change the server's allocations as an admin
		// removes a locked one.
		if a.Locked {
			if err := s.recheckAdmin(ctx, tx, subj, cur, permissions.AdminServersAllocations); errors.Is(err, errNotFound) || problem.CodeOf(err) == apierrors.Forbidden {
				return errAllocLocked
			} else if err != nil {
				return err
			}
		}
		if err := s.applySet(ctx, tx, cur, nil, []string{allocID}, cur.PrimaryAllocationID); err != nil {
			return err
		}
		if _, err := store.New(tx).BumpGeneration(ctx, cur.ID); err != nil {
			return dbErr("bump generation", err)
		}
		if err := s.recordAllocation(ctx, tx, subj, cur, genactivity.ServerAllocationDelete, a, nil); err != nil {
			return err
		}
		return s.runBeforeCommit(ctx, tx)
	})
}

// withIdempotencyKey takes the locks of a request and then claims its
// Idempotency-Key. The new key refers to the caller, so it locks the caller's
// user row, which comes after the nodes, the eggs and the servers (doc.go).
// lock takes every such row the request needs, and may refuse the request; the
// caller decides on the locked state after the claim. A request that reaches
// another user later locks it at the end of lock, together with the caller
// (lockUsers).
//
// The answer of the key comes first. A stored key answers without a lock and
// whatever became of the server since. A parallel request that got the locks
// first may have changed the state that lock refuses, or have deleted the
// server, so the key is claimed, i.e. looked at again, after a refusal, too.
// Without a key it only takes the locks.
func (s *Service) withIdempotencyKey(ctx context.Context, tx pgx.Tx, subj authz.Subject, key *string, reqHash [32]byte, lock func() error) (*CreateResult, error) {
	if key == nil {
		return nil, lock()
	}
	replay, err := storedAnswer(ctx, tx, subj, *key, reqHash)
	if replay != nil || (err != nil && !db.IsNoRows(err)) {
		return replay, err
	}
	refused := lock()
	if p := (*problem.Error)(nil); refused != nil && !errors.As(refused, &p) {
		return nil, refused // the transaction may be aborted
	}
	if replay, err = s.claimIdempotency(ctx, tx, subj, key, reqHash); err != nil || replay != nil {
		return replay, err
	}
	return nil, refused
}

// lockUsers locks the users that a request names or reaches through a foreign
// key, in the mode of that key and in ID order (doc.go). A change of a role
// locks all of its holders in this order.
func lockUsers(ctx context.Context, tx pgx.Tx, userIDs ...string) error {
	_, err := tx.Exec(ctx, `SELECT id FROM auth.users WHERE id = ANY($1) ORDER BY id FOR KEY SHARE`, userIDs)
	return dbErr2("lock users", err)
}

// claimIdempotency inserts the Idempotency-Key row of a request (SPEC-0001);
// a repeated key with the same request returns the stored response, a
// different request idempotency_key_reused. It waits for a parallel request
// with the same key and locks the caller's user row, so the transaction holds
// its nodes, eggs and servers already (withIdempotencyKey).
func (s *Service) claimIdempotency(ctx context.Context, tx pgx.Tx, subj authz.Subject, key *string, reqHash [32]byte) (*CreateResult, error) {
	if key == nil {
		return nil, nil //nolint:nilnil // no key: nothing to claim
	}
	n, err := store.New(tx).InsertIdempotencyKey(ctx, store.InsertIdempotencyKeyParams{
		CallerID: subj.UserID, Key: *key, RequestSha256: reqHash[:], CreatedAt: s.Clock.Now(),
	})
	if pg := (*pgconn.PgError)(nil); errors.As(err, &pg) && pg.Code == "23503" {
		return nil, errCallerGone
	}
	if err != nil {
		return nil, err
	}
	if n == 1 {
		return nil, nil //nolint:nilnil // claimed
	}
	return storedAnswer(ctx, tx, subj, *key, reqHash)
}

// errCallerGone: the account of the caller was deleted while its request
// waited for the locks.
var errCallerGone = problem.New(apierrors.Unauthorized, "The account no longer exists.")

// storedAnswer is the stored response of a committed key.
func storedAnswer(ctx context.Context, tx pgx.Tx, subj authz.Subject, key string, reqHash [32]byte) (*CreateResult, error) {
	row, err := store.New(tx).GetIdempotencyKey(ctx, store.GetIdempotencyKeyParams{CallerID: subj.UserID, Key: key})
	if err != nil {
		return nil, err
	}
	if string(row.RequestSha256) != string(reqHash[:]) || row.Response == nil {
		return nil, problem.New(apierrors.IdempotencyKeyReused, "The Idempotency-Key was used with a different request.")
	}
	return &CreateResult{Body: row.Response, Replayed: true}, nil
}

// IdempotencyRetention is how long a repeated request replays its first
// response. Afterwards the same key starts a new request.
const IdempotencyRetention = 7 * 24 * time.Hour

// PruneIdempotencyKeys deletes the keys older than IdempotencyRetention.
func (s *Service) PruneIdempotencyKeys(ctx context.Context) error {
	n, err := store.New(s.Pool).PruneIdempotencyKeys(ctx, s.Clock.Now().Add(-IdempotencyRetention))
	if err != nil {
		return dbErr("prune idempotency keys", err)
	}
	if n > 0 {
		s.Logger.InfoContext(ctx, "expired idempotency keys deleted", "count", n)
	}
	return nil
}

func (s *Service) storeIdempotency(ctx context.Context, tx pgx.Tx, subj authz.Subject, key *string, body []byte) error {
	if key == nil {
		return nil
	}
	return store.New(tx).SetIdempotencyResponse(ctx, store.SetIdempotencyResponseParams{
		CallerID: subj.UserID, Key: *key, Status: ptr(int32(201)), Response: body,
	})
}

// NodeAllocationInput is a validated AllocationCreateRequest.
type NodeAllocationInput struct {
	IP    string   `json:"ip"`
	Ports []string `json:"ports"`
	Alias *string  `json:"alias"`
}

// NodeAllocationResult is AllocationCreateResult.
type NodeAllocationResult struct {
	Created int `json:"created"`
	Skipped int `json:"skipped"`
}

// CreateNodeAllocations creates a node's allocations (§ Behavior 1.2,
// admin.nodes.manage): the hostname is resolved before the transaction (no
// network call inside it), then everything happens under the node row.
func (s *Service) CreateNodeAllocations(ctx context.Context, subj authz.Subject, nodeID string, in NodeAllocationInput, idemKey *string) (CreateResult, error) {
	if err := s.adminNodeCheck(ctx, subj, permissions.AdminNodesManage, nodeID); err != nil {
		return CreateResult{}, err
	}
	if _, err := s.Infra.GetNode(ctx, nil, nodeID); err != nil {
		return CreateResult{}, err
	}
	ports, perr := infra.ExpandPorts(in.Ports)
	addrs, host, aerr := infra.ExpandAddresses(ctx, s.Resolver, in.IP)
	if err := joinValidation(aerr, perr); err != nil {
		return CreateResult{}, err
	}
	alias := in.Alias
	if alias == nil && host != "" {
		h := host
		alias = &h
	}
	b, _ := json.Marshal(in) //nolint:errchkjson // plain struct
	reqHash := sha256.Sum256(append([]byte("createNodeAllocations\x00"+nodeID+"\x00"), b...))
	var res CreateResult
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if replay, err := s.withIdempotencyKey(ctx, tx, subj, idemKey, reqHash, func() error {
			return s.Infra.LockNode(ctx, tx, nodeID)
		}); err != nil || replay != nil {
			if replay != nil {
				res = *replay
				return errReplay
			}
			return err
		}
		// SPEC-0013 D32(3): no port allocation inside the node's macvlan
		// ip_range (cross-kind collision), checked under the node row.
		if err := s.RefusePoolAddresses(ctx, tx, nodeID, addrs); err != nil {
			return err
		}
		created, skipped, err := s.Infra.CreateAllocations(ctx, tx, nodeID, addrs, ports, in.Ports, alias)
		if err != nil {
			return err
		}
		if created > 0 {
			// ip: the requested address (an IP, a CIDR or a hostname) when
			// it fits the catalog bound, else the first expanded address.
			ip := in.IP
			if len(ip) > 45 && len(addrs) > 0 {
				ip = addrs[0]
			}
			p, err := activity.Properties(genactivity.AdminAllocationCreateProperties{Ip: ip, PortCount: int64(created)})
			if err != nil {
				return err
			}
			if err := s.recordAdmin(ctx, tx, subj, "", genactivity.AdminAllocationCreate, p, subject("node", nodeID)); err != nil {
				return err
			}
		}
		body, _ := json.Marshal(NodeAllocationResult{Created: created, Skipped: skipped}) //nolint:errchkjson // plain struct
		if err := s.storeIdempotency(ctx, tx, subj, idemKey, body); err != nil {
			return err
		}
		res = CreateResult{Body: body}
		return s.runBeforeCommit(ctx, tx)
	})
	if errors.Is(err, errReplay) {
		return res, nil
	}
	return res, err
}

// joinValidation merges the field errors of several validation problems.
func joinValidation(errs ...error) error {
	var fields []problem.FieldError
	for _, err := range errs {
		if err == nil {
			continue
		}
		var p *problem.Error
		if !errors.As(err, &p) || p.Code != apierrors.ValidationFailed {
			return err
		}
		fields = append(fields, p.Fields...)
	}
	if len(fields) > 0 {
		return problem.Validation(fields...)
	}
	return nil
}

// NodeAllocationView is an Allocation of the admin list.
type NodeAllocationView struct {
	infra.Allocation
	ServerName *string
	Primary    bool
}

// ListNodeAllocations returns a page of a node's allocations with their
// desired holders' names (admin.nodes.read, SPEC-0010 D2).
func (s *Service) ListNodeAllocations(ctx context.Context, subj authz.Subject, nodeID string, f infra.AllocationFilter) ([]NodeAllocationView, error) {
	if err := s.adminNodeCheck(ctx, subj, permissions.AdminNodesRead, nodeID); err != nil {
		return nil, err
	}
	if _, err := s.Infra.GetNode(ctx, nil, nodeID); err != nil {
		return nil, err
	}
	allocs, err := s.Infra.ListAllocations(ctx, nil, nodeID, f)
	if err != nil {
		return nil, err
	}
	var srvIDs []string
	for _, a := range allocs {
		if a.ServerID != nil {
			srvIDs = append(srvIDs, *a.ServerID)
		}
	}
	names := map[string]string{}
	primaries := map[string]bool{}
	if len(srvIDs) > 0 {
		rows, err := store.New(s.Pool).ServerNames(ctx, srvIDs)
		if err != nil {
			return nil, dbErr("server names", err)
		}
		for _, r := range rows {
			names[r.ID] = r.Name
			if r.PrimaryAllocationID != nil {
				primaries[*r.PrimaryAllocationID] = true
			}
		}
	}
	out := make([]NodeAllocationView, 0, len(allocs))
	for _, a := range allocs {
		v := NodeAllocationView{Allocation: a, Primary: primaries[a.ID]}
		if a.ServerID != nil {
			if n, ok := names[*a.ServerID]; ok {
				v.ServerName = &n
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// NodeAllocationUpdate is AllocationUpdateRequest; a nil flag keeps it.
type NodeAllocationUpdate struct {
	Alias    *string
	ShowPort *bool
	Locked   *bool
}

// UpdateNodeAllocation changes an allocation's alias and flags
// (admin.nodes.manage).
func (s *Service) UpdateNodeAllocation(ctx context.Context, subj authz.Subject, nodeID, allocID string, in NodeAllocationUpdate) (NodeAllocationView, error) {
	if err := s.adminNodeCheck(ctx, subj, permissions.AdminNodesManage, nodeID); err != nil {
		return NodeAllocationView{}, err
	}
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockNodeShare(ctx, tx, nodeID); err != nil {
			return err
		}
		if !ids.Valid(ids.Alloc, allocID) {
			return errAllocNotFound
		}
		locked, err := s.Infra.LockAllocations(ctx, tx, []string{allocID})
		if err != nil {
			return err
		}
		cur, ok := locked[allocID]
		if !ok || cur.NodeID != nodeID {
			return errAllocNotFound
		}
		if cur.Macvlan() {
			return errOwnAddress // SPEC-0013 D31(1)
		}
		next := infra.AllocationDisplay{Alias: in.Alias, ShowPort: cur.ShowPort, Locked: cur.Locked}
		if in.ShowPort != nil {
			next.ShowPort = *in.ShowPort
		}
		if in.Locked != nil {
			next.Locked = *in.Locked
		}
		// D3 (review N1): an unchanged allocation records nothing.
		changed := activity.Changed(activity.Field("alias", !eqPtr(next.Alias, cur.Alias)),
			activity.Field("show_port", next.ShowPort != cur.ShowPort), activity.Field("is_locked", next.Locked != cur.Locked))
		if len(changed) == 0 {
			return nil
		}
		if ok, err := s.Infra.SetDisplay(ctx, tx, nodeID, allocID, next); err != nil {
			return dbErr("update allocation", err)
		} else if !ok {
			return errAllocNotFound
		}
		p, err := activity.Properties(genactivity.AdminAllocationUpdateProperties{Changed: changed})
		if err != nil {
			return err
		}
		return s.recordAdmin(ctx, tx, subj, "", genactivity.AdminAllocationUpdate, p, subject("node", nodeID), subject("allocation", allocID))
	})
	if err != nil {
		return NodeAllocationView{}, err
	}
	a, err := s.Infra.GetAllocation(ctx, nil, allocID)
	if err != nil {
		return NodeAllocationView{}, err
	}
	return s.nodeAllocationView(ctx, a)
}

// MoveNodeAllocations is bulkUpdateNodeAllocationIP (TASK-0537,
// admin.nodes.manage): every port allocation on oldIP moves to newIP, all or
// nothing. An allocation with a desired holder or a hold is
// allocation_in_use with the first conflicting IDs; a used or macvlan target
// is allocation_conflict.
func (s *Service) MoveNodeAllocations(ctx context.Context, subj authz.Subject, nodeID, oldIP, newIP string) (int, error) {
	if err := s.adminNodeCheck(ctx, subj, permissions.AdminNodesManage, nodeID); err != nil {
		return 0, err
	}
	var moved int
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockNode(ctx, tx, nodeID); err != nil {
			return err
		}
		rows, err := s.Infra.LockAllocationsOnIP(ctx, tx, nodeID, oldIP)
		if err != nil {
			return err
		}
		if len(rows) > infra.MaxAllocationsPerCreate {
			return problem.Validation(problem.Field("/old_ip", apierrors.ValidationFailed))
		}
		var conflicts []string
		for _, a := range rows {
			if a.ServerID != nil || a.Hold != nil || a.Macvlan() {
				conflicts = append(conflicts, a.ID)
			}
		}
		if len(conflicts) > 0 {
			return inUse(conflicts)
		}
		if len(rows) == 0 {
			return nil
		}
		// SPEC-0013 D32(3): no port allocation inside the macvlan ip_range.
		if err := s.RefusePoolAddresses(ctx, tx, nodeID, []string{newIP}); err != nil {
			return err
		}
		if moved, err = s.Infra.MoveFree(ctx, tx, nodeID, oldIP, newIP); err != nil {
			return err
		}
		p, err := activity.Properties(genactivity.AdminAllocationIpChangeProperties{Count: int64(moved)})
		if err != nil {
			return err
		}
		return s.recordAdmin(ctx, tx, subj, "", genactivity.AdminAllocationIpChange, p, subject("node", nodeID))
	})
	if err != nil {
		return 0, err
	}
	return moved, nil
}

func (s *Service) nodeAllocationView(ctx context.Context, a infra.Allocation) (NodeAllocationView, error) {
	v := NodeAllocationView{Allocation: a}
	if a.ServerID != nil {
		srv, err := s.load(ctx, s.Pool, *a.ServerID)
		if err != nil {
			return NodeAllocationView{}, err
		}
		v.ServerName = &srv.Name
		v.Primary = srv.PrimaryAllocationID != nil && *srv.PrimaryAllocationID == a.ID
	}
	return v, nil
}

// InUseError is 409 allocation_in_use with the first 20 conflicting IDs
// in the problem's conflicts extension (§ Behavior 1.4).
func inUse(conflicts []string) error {
	p := problem.New(apierrors.AllocationInUse, "An allocation is assigned to or still held by a server.")
	if len(conflicts) > 20 {
		conflicts = conflicts[:20]
	}
	p.Conflicts = conflicts
	return p
}

// DeleteNodeAllocations deletes allocations of a node all or nothing
// (§ Behavior 1.4, D44): by IDs or by address; any allocation with a desired
// holder or a hold fails the whole request with allocation_in_use.
func (s *Service) DeleteNodeAllocations(ctx context.Context, subj authz.Subject, nodeID string, allocIDs []string, ip *string, single bool) (int, error) {
	if err := s.adminNodeCheck(ctx, subj, permissions.AdminNodesManage, nodeID); err != nil {
		return 0, err
	}
	if _, err := s.Infra.GetNode(ctx, nil, nodeID); err != nil {
		return 0, err
	}
	var deleted int
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockNode(ctx, tx, nodeID); err != nil {
			return err
		}
		var rows []infra.Allocation
		if ip != nil {
			var err error
			if rows, err = s.Infra.LockAllocationsOnIP(ctx, tx, nodeID, *ip); err != nil {
				return err
			}
		} else {
			locked, err := s.Infra.LockAllocations(ctx, tx, allocIDs)
			if err != nil {
				return err
			}
			for _, id := range allocIDs {
				a, ok := locked[id]
				if !ok || a.NodeID != nodeID {
					if single {
						return errAllocNotFound
					}
					continue // an unknown ID deletes nothing
				}
				rows = append(rows, a)
			}
		}
		var conflicts, del []string
		for _, a := range rows {
			// SPEC-0013 D31(1): a macvlan address belongs to its server's
			// network mode and is never deleted here.
			if a.ServerID != nil || a.Hold != nil || a.Macvlan() {
				conflicts = append(conflicts, a.ID)
			}
			del = append(del, a.ID)
		}
		if len(conflicts) > 0 {
			return inUse(conflicts)
		}
		n, err := s.Infra.DeleteFree(ctx, tx, nodeID, del)
		if err != nil {
			return err
		}
		deleted = n
		if n == 0 {
			return nil
		}
		// D7: one event for the whole (bulk) delete.
		p, err := activity.Properties(genactivity.AdminAllocationDeleteProperties{Count: int64(n)})
		if err != nil {
			return err
		}
		return s.recordAdmin(ctx, tx, subj, "", genactivity.AdminAllocationDelete, p, subject("node", nodeID))
	})
	return deleted, err
}

// ConfigPendingRestart is Server.config_pending_restart (D7). A spec sync
// brings its change without a restart; one that was needed before it is in
// restart_required.
func ConfigPendingRestart(srv Server) bool {
	return runningState(srv.RuntimeState) && srv.ObservedGeneration < srv.Generation && !srv.specSyncOnly
}

// CanonicalIP parses and canonicalizes an address filter or body member.
func CanonicalIP(s string) (string, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return "", false
	}
	return a.String(), true
}
