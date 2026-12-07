package servers

import (
	"context"
	"net/netip"
	"net/url"
	"slices"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
)

// Network modes (SPEC-0013 D1, D3, D25(19), D28, D31(1), D32; TASK-0123).
//
// A macvlan server has exactly one allocation, a kind=macvlan pool address
// of its node, as its primary; it publishes no host port and has no
// forced egress. Only the network-mode switch (updateAdminServerStartup)
// and a transfer admission take a pool address; the switch back, the
// transfer commit and the server's deletion release it, and a released
// address is deleted once its D59 hold clears (infra.Release, SetHold).
// Every change of a node's macvlan addresses holds the node row FOR UPDATE
// (S-11), so two servers never take the same address.

// Network modes of servers.servers.network_mode.
const (
	NetworkBridge  = "bridge"
	NetworkMacvlan = "macvlan"
)

var (
	errMacvlanUnavailable = problem.New(apierrors.MacvlanUnavailable, "The node has no macvlan pool, or its daemon is outdated.")
	errForceMacvlan       = problem.New(apierrors.ForceOutgoingIpMacvlan, "A macvlan server has no forced outgoing address.")
	errPoolFull           = problem.New(apierrors.AllocationUnavailable, "The node's macvlan pool has no free address.")
	errMacvlanAllocations = problem.New(apierrors.AllocationInUse, "A macvlan server has all ports on its own address; its allocation belongs to its network mode.")
	errPoolInUse          = problem.New(apierrors.AllocationInUse, "A macvlan address in use would leave the pool, or a macvlan server of the node is not offline.")
	errPoolConflict       = problem.New(apierrors.AllocationConflict, "The pool's ip_range contains an address of a port allocation, the node or the panel.")
	errPortInPool         = problem.New(apierrors.AllocationConflict, "The address lies inside the node's macvlan ip_range.")
	// errMacvlanPreviousMinor refuses the start of a macvlan server on a
	// node whose daemon runs the previous NodeLink minor (review F2).
	errMacvlanPreviousMinor = problem.New(apierrors.ServerNotReady,
		"The server uses macvlan, but its node's daemon runs an older NodeLink contract without macvlan; update the daemon or switch the server to bridge.")
)

// featureIDs maps the egg format's feature ids to ServerSpec.features
// (SPEC-0013 D10, D11).
var featureIDs = map[string]daemonv1.EggFeature{
	"eula":             daemonv1.EggFeature_EGG_FEATURE_EULA,
	"java_version":     daemonv1.EggFeature_EGG_FEATURE_JAVA_VERSION,
	"gsl_token":        daemonv1.EggFeature_EGG_FEATURE_GSL_TOKEN,
	"pid_limit":        daemonv1.EggFeature_EGG_FEATURE_PID_LIMIT,
	"steam_disk_space": daemonv1.EggFeature_EGG_FEATURE_STEAM_DISK_SPACE,
}

// specFeatures is ServerSpec.features: the egg's known feature ids, unique,
// in enum order (the egg format allows at most 5).
func specFeatures(names []string) []daemonv1.EggFeature {
	out := []daemonv1.EggFeature{}
	for _, n := range names {
		if f, ok := featureIDs[n]; ok && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// addServerNetwork sets ServerSpec.network (SPEC-0013 D1, D3): unset for a
// bridge server (unset reads as BRIDGE); for a macvlan server MACVLAN with
// its pool address among allocs and the gateway of nodeID's pool, and
// empty ports and egress_ip. nodeID is the node the spec is for (a
// transfer's target).
func (s *Service) addServerNetwork(ctx context.Context, dbtx db.DBTX, spec *daemonv1.ServerSpec, srv Server, nodeID string, allocs []infra.Allocation) error {
	if srv.NetworkMode != NetworkMacvlan {
		spec.Network = nil
		return nil
	}
	spec.Ports, spec.EgressIp = []*daemonv1.PortBinding{}, ""
	n := &daemonv1.ServerNetwork{Mode: daemonv1.NetworkMode_NETWORK_MODE_MACVLAN}
	for _, a := range allocs {
		if a.Macvlan() {
			n.AddressV4 = a.IP
		}
	}
	pool, err := s.Infra.MacvlanPoolOf(ctx, dbtx, nodeID)
	if err != nil {
		return err
	}
	if pool != nil {
		n.Gateway = pool.Gateway
	}
	spec.Network = n
	return nil
}

// MacvlanChange is NodeSettingsUpdate.macvlan (MacvlanPoolChange): Pool
// sets or replaces the node's pool, nil removes it.
type MacvlanChange struct {
	Pool *infra.MacvlanPool
}

func samePool(a, b *infra.MacvlanPool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// applyMacvlanChange stores a pool change of nodeID in tx, which holds the
// node row FOR UPDATE (D32(3)): 409 allocation_in_use when an assigned or
// held macvlan address (incl. a transfer's pending target address) would
// fall outside the new pool or when subnet or gateway change while a
// macvlan server of the node is not offline; 409 allocation_conflict when
// ip_range would contain a port allocation's address, the node's public
// address or a protected panel address. A change bumps settings_revision
// (SPEC-0007 D67, D28); the caller pushes ApplyNodeSettings after commit.
func (s *Service) applyMacvlanChange(ctx context.Context, tx pgx.Tx, nodeID string, ch MacvlanChange) (bool, error) {
	old, err := s.Infra.MacvlanPoolOf(ctx, tx, nodeID)
	if err != nil {
		return false, err
	}
	if samePool(old, ch.Pool) {
		return false, nil
	}
	used, err := s.Infra.MacvlanAddresses(ctx, tx, nodeID)
	if err != nil {
		return false, err
	}
	if p := ch.Pool; p == nil {
		if len(used) > 0 {
			return false, errPoolInUse
		}
	} else {
		for _, u := range used {
			if pick, ok := infra.PickMacvlanAddress(*p, nil, &u); !ok || pick != u {
				return false, errPoolInUse
			}
		}
		if old != nil && (old.Subnet != p.Subnet || old.Gateway != p.Gateway) {
			busy, err := macvlanServerNotOffline(ctx, tx, nodeID)
			if err != nil {
				return false, err
			}
			if busy {
				return false, errPoolInUse
			}
		}
		ports, err := s.Infra.PortAddresses(ctx, tx, nodeID)
		if err != nil {
			return false, err
		}
		reserved, err := s.reservedAddresses(ctx, tx, nodeID)
		if err != nil {
			return false, err
		}
		for _, a := range slices.Concat(ports, reserved) {
			if p.Contains(a) {
				return false, errPoolConflict
			}
		}
	}
	if err := s.Infra.SetMacvlanPool(ctx, tx, nodeID, ch.Pool); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE infra.nodes SET settings_revision=settings_revision+1 WHERE id=$1`, nodeID); err != nil {
		return false, dbErr("bump settings revision", err)
	}
	return true, nil
}

// macvlanServerNotOffline reports whether a macvlan server of the node may
// run (its stored state is not offline; a server whose node never
// reported it counts as possibly running).
func macvlanServerNotOffline(ctx context.Context, tx pgx.Tx, nodeID string) (bool, error) {
	var busy bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM servers.servers WHERE node_id=$1 AND network_mode='macvlan'
 AND runtime_state <> 'offline' AND provisioning = 'ready')`, nodeID).Scan(&busy)
	return busy, err
}

// reservedAddresses are the addresses a pool must never contain besides the
// port allocations (MacvlanPool): the node's public address when its URL
// names an IPv4 literal, and the panel's protected addresses (the stored
// protection view of SPEC-0007 D67, read without a network call).
func (s *Service) reservedAddresses(ctx context.Context, tx pgx.Tx, nodeID string) ([]string, error) {
	var out []string
	n, err := s.Infra.GetNode(ctx, tx, nodeID)
	if err != nil {
		return nil, err
	}
	if host := hostOf(n.PublicURL); host != "" {
		if a, err := netip.ParseAddr(host); err == nil && a.Unmap().Is4() {
			out = append(out, a.Unmap().String())
		}
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT e->>'address' FROM infra.panel_protection p CROSS JOIN LATERAL jsonb_array_elements(p.tuples) e WHERE p.singleton`)
	if err != nil {
		return nil, dbErr("panel protection", err)
	}
	defer rows.Close()
	for rows.Next() {
		var a *string
		if err := rows.Scan(&a); err != nil {
			return nil, dbErr("panel protection", err)
		}
		if a != nil {
			out = append(out, *a)
		}
	}
	return out, rows.Err()
}

// RefusePoolAddresses refuses port allocations on an address inside the
// node's macvlan ip_range (D32(3), cross-kind collision; createNodeAllocations
// 409 allocation_conflict). The caller holds the node row FOR UPDATE.
func (s *Service) RefusePoolAddresses(ctx context.Context, tx pgx.Tx, nodeID string, addrs []string) error {
	pool, err := s.Infra.MacvlanPoolOf(ctx, tx, nodeID)
	if err != nil || pool == nil {
		return err
	}
	for _, a := range addrs {
		if pool.Contains(a) {
			return errPortInPool
		}
	}
	return nil
}

// switchNetworkMode applies a network_mode change of cur in tx (D1, D3,
// D32(3)). The caller holds the node row FOR UPDATE, locked the server's
// allocations and then the server row, and checked that the server is
// offline. It returns the server with its new primary.
func (s *Service) switchNetworkMode(ctx context.Context, tx pgx.Tx, cur Server, mode string) (Server, error) {
	q := store.New(tx)
	allocs, err := s.Infra.ServerAllocations(ctx, tx, cur.ID)
	if err != nil {
		return Server{}, err
	}
	release := func() error {
		if err := q.SetPrimaryAllocation(ctx, store.SetPrimaryAllocationParams{ID: cur.ID, PrimaryAllocationID: nil}); err != nil {
			return dbErr("clear primary", err)
		}
		for _, a := range allocs {
			if err := s.Infra.Release(ctx, tx, a.ID, cur.ID); err != nil {
				return dbErr("release allocation", err)
			}
		}
		return nil
	}
	var primary infra.Allocation
	switch mode {
	case NetworkMacvlan:
		node, err := s.Infra.GetNode(ctx, tx, cur.NodeID)
		if err != nil {
			return Server{}, err
		}
		pool, err := s.Infra.MacvlanPoolOf(ctx, tx, cur.NodeID)
		if err != nil {
			return Server{}, err
		}
		// A daemon before v1.9 does not know ServerSpec.network.
		if pool == nil || !node.Supported() {
			return Server{}, errMacvlanUnavailable
		}
		if cur.ForceOutgoingIP {
			return Server{}, errForceMacvlan
		}
		used, err := s.Infra.MacvlanAddresses(ctx, tx, cur.NodeID)
		if err != nil {
			return Server{}, err
		}
		ip, ok := infra.PickMacvlanAddress(*pool, used, nil)
		if !ok {
			return Server{}, errPoolFull
		}
		if err := release(); err != nil {
			return Server{}, err
		}
		if primary, err = s.Infra.InsertMacvlan(ctx, tx, cur.NodeID, ip, cur.ContainerPort, s.Clock.Now()); err != nil {
			return Server{}, err
		}
	default:
		if err := release(); err != nil {
			return Server{}, err
		}
		r, err := s.Infra.NodeResources(ctx, tx, cur.NodeID)
		if err != nil {
			return Server{}, err
		}
		picked, err := s.pickAuto(ctx, tx, cur.NodeID, r, AutoSelection{Count: 1})
		if err != nil {
			return Server{}, err
		}
		if err := s.Infra.CheckCapacity(ctx, tx, cur.NodeID, 1); err != nil {
			return Server{}, err
		}
		locked, err := s.Infra.LockAllocations(ctx, tx, []string{picked[0].ID})
		if err != nil {
			return Server{}, err
		}
		a, ok := locked[picked[0].ID]
		if !ok || !a.FreeFor(cur.ID) || a.Hold != nil || a.Macvlan() {
			return Server{}, errAutoUnavailable
		}
		primary = a
	}
	if err := s.Infra.Assign(ctx, tx, primary.ID, cur.ID); err != nil {
		return Server{}, errAllocInUse
	}
	if err := q.SetPrimaryAllocation(ctx, store.SetPrimaryAllocationParams{ID: cur.ID, PrimaryAllocationID: &primary.ID}); err != nil {
		return Server{}, dbErr("set primary", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE servers.servers SET network_mode=$2 WHERE id=$1`, cur.ID, mode); err != nil {
		return Server{}, dbErr("set network mode", err)
	}
	cur.NetworkMode, cur.PrimaryAllocationID = mode, &primary.ID
	return cur, nil
}

// hostOf is the host of a node's public URL ("" when unparsable).
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
