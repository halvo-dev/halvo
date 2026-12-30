package servers

import (
	"context"
	"net/netip"
	"net/url"
	"slices"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
)

// Network modes (SPEC-0013 D1, D3, D25(19), D28, D31(1), D32; TASK-0123;
// SPEC-0017 D3 to D5; TASK-0535).
//
//	bridge   port allocations, published on the Halvo bridge
//	macvlan  one own address from the node's macvlan pool
//	host     port allocations, bound by the server itself
//	custom   the operator's Docker network network_name: port allocations with
//	         the driver bridge, one own address with macvlan and ipvlan
//
// A server with its own address has exactly one allocation, a kind=macvlan
// address of its node, as its primary; it publishes no host port. Only bridge
// has forced egress. A create, the network-mode switch
// (updateAdminServerStartup) and a transfer admission take an address; the
// switch back, the transfer commit and the server's deletion release it, and a
// released address is deleted once its D59 hold clears (infra.Release,
// SetHold). Every change of a node's own addresses holds the node row
// (LockNode, S-11), so two servers never take the same address.
//
// host and custom need two consents (S-15): admin.servers.allocations of the
// caller, for the mode that the server gets and however it gets it, and the
// one of the node's operator (infra.NodeConsent), which no permission and no
// setting of the panel replaces. The daemon checks its own again at each start.

// Network modes of servers.servers.network_mode.
const (
	NetworkBridge  = infra.NetworkBridge
	NetworkMacvlan = infra.NetworkMacvlan
	NetworkHost    = infra.NetworkHost
	NetworkCustom  = infra.NetworkCustom
)

var (
	errMacvlanUnavailable = problem.New(apierrors.MacvlanUnavailable, "The node has no macvlan pool, or its daemon is outdated.")
	errHostUnavailable    = problem.New(apierrors.NetworkModeUnavailable, "The operator of the node does not allow host networking, or its daemon did not report it.")
	errCustomUnavailable  = problem.New(apierrors.NetworkModeUnavailable, "The operator of the node does not allow this Docker network, or its daemon did not report it.")
	errCustomDriver       = problem.New(apierrors.NetworkModeUnavailable, "The Docker network does not have the same driver on both nodes, or the source node did not report it.")
	errForceMacvlan       = problem.New(apierrors.ForceOutgoingIpMacvlan, "A macvlan server has no forced outgoing address.")
	errPoolFull           = problem.New(apierrors.AllocationUnavailable, "The node's macvlan pool has no free address.")
	errNetworkFull        = problem.New(apierrors.AllocationUnavailable, "The Docker network has no free address.")
	errOwnAddress         = problem.New(apierrors.AllocationInUse, "The server has all ports on its own address; its allocation belongs to its network mode.")
	errPoolInUse          = problem.New(apierrors.AllocationInUse, "A macvlan address in use would leave the pool, or a macvlan server of the node is not offline.")
	errPoolConflict       = problem.New(apierrors.AllocationConflict, "The pool's ip_range contains an address of a port allocation, the node or the panel.")
	errPortInPool         = problem.New(apierrors.AllocationConflict, "The address lies inside the node's macvlan ip_range.")
	errPortInUse          = problem.New(apierrors.AllocationConflict, "The address is the own address of a server on the node.")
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
	"hytale_oauth":     daemonv1.EggFeature_EGG_FEATURE_HYTALE_OAUTH,
}

// specFeatures is ServerSpec.features: the egg's known feature ids, unique,
// in enum order (the egg format allows each of them once).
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

// networkChoice is a network mode that a node can run (resolveNetwork).
type networkChoice struct {
	Mode string
	Name string // the Docker network of custom, else ""
	// driver is the one of the Docker network.
	driver string
	// pool is where the server's own address comes from; nil for a mode with
	// port allocations.
	pool *infra.MacvlanPool
}

// stored is the choice's Server.NetworkName.
func (c networkChoice) stored() *string {
	if c.Mode != NetworkCustom {
		return nil
	}
	return &c.Name
}

// needsNetworkConsent reports whether mode needs admin.servers.allocations and
// the consent of the node's operator (S-01, S-15).
func needsNetworkConsent(mode string) bool { return mode == NetworkHost || mode == NetworkCustom }

// resolveNetwork checks that node can run mode, with the Docker network name
// for custom, for its operator and its settings. The caller holds the node row
// and checks the permission.
func (s *Service) resolveNetwork(ctx context.Context, dbtx db.DBTX, node infra.Node, mode, name string) (networkChoice, error) {
	c := networkChoice{Mode: mode, Name: name}
	switch mode {
	case NetworkMacvlan:
		pool, err := s.Infra.MacvlanPoolOf(ctx, dbtx, node.ID)
		if err != nil {
			return c, err
		}
		// A daemon before v1.9 does not know ServerSpec.network.
		if pool == nil || !node.Supported() {
			return c, errMacvlanUnavailable
		}
		c.pool = pool
	case NetworkHost, NetworkCustom:
		consent, err := s.Infra.Consent(ctx, dbtx, node)
		if err != nil {
			return c, err
		}
		if mode == NetworkHost {
			if !consent.HostNetwork {
				return c, errHostUnavailable
			}
			return c, nil
		}
		n, ok := consent.Network(name)
		if !ok {
			return c, errCustomUnavailable
		}
		c.pool, c.driver = n.Pool(), n.Driver
	}
	return c, nil
}

// errNetworkOutdated is the refusal of the modes host and custom on a node with
// an older daemon, which would start the server without them.
func errNetworkOutdated() error {
	p := problem.New(apierrors.FeatureUnavailable, "The network mode of the server requires NodeLink "+infra.DeleteFilesContractVersion+" or later.")
	p.Reason = "node_outdated"
	return p
}

// requestedNetwork is the network that a create asks for on nodeID: its own, or
// the default network of the node.
func (s *Service) requestedNetwork(ctx context.Context, tx pgx.Tx, in CreateInput, nodeID string) (infra.DefaultNetwork, error) {
	if in.NetworkMode != "" {
		return infra.DefaultNetwork{Mode: in.NetworkMode, Name: in.NetworkName}, nil
	}
	return s.Infra.DefaultNetworkOf(ctx, tx, nodeID)
}

// checkNetworkPermission is the caller's consent to a server in mode on nodeID
// (S-01), decided in tx.
func (s *Service) checkNetworkPermission(ctx context.Context, tx pgx.Tx, subj authz.Subject, nodeID, mode string) error {
	if !needsNetworkConsent(mode) {
		return nil
	}
	return denied(s.lockedCheck(ctx, tx).check(subj, permissions.AdminServersAllocations, authz.AdminNode(nodeID)))
}

// networkForCreate resolves the network of a new server on in.NodeID, whose row
// the caller holds. The permission counts for the mode that the server gets,
// also when it comes from the default network of the node.
func (s *Service) networkForCreate(ctx context.Context, tx pgx.Tx, subj authz.Subject, in CreateInput) (networkChoice, error) {
	d, err := s.requestedNetwork(ctx, tx, in, in.NodeID)
	if err != nil {
		return networkChoice{}, err
	}
	if err := s.checkNetworkPermission(ctx, tx, subj, in.NodeID, d.Mode); err != nil {
		return networkChoice{}, err
	}
	node, err := s.Infra.GetNode(ctx, tx, in.NodeID)
	if err != nil {
		return networkChoice{}, err
	}
	if in.ForceOutgoingIP && !hasForcedEgress(node) {
		return networkChoice{}, errForceRootless("The Docker of this node runs without root rights, so the node has no outgoing IP per server.")
	}
	return s.resolveNetwork(ctx, tx, node, d.Mode, d.Name)
}

// addressForCreate takes the own address of the new server srv. As for a
// transfer, only the automatic selection fits, and of it only the address: the
// server has no port allocations.
func (s *Service) addressForCreate(ctx context.Context, tx pgx.Tx, srv Server, c networkChoice, sel *AllocationSelection) (infra.Allocation, error) {
	want, err := wantedAddress(sel)
	if err != nil {
		return infra.Allocation{}, err
	}
	return s.takeAddress(ctx, tx, srv.NodeID, c, want, srv.ContainerPort)
}

// wantedAddress is the own address that the allocation selection of a create
// names, nil for any.
func wantedAddress(sel *AllocationSelection) (*string, error) {
	if sel == nil {
		return nil, nil
	}
	if a := sel.Auto; a == nil || a.Count > 1 || a.PortStart != nil || a.PortEnd != nil || len(a.Ranges) > 0 {
		return nil, problem.Validation(problem.Field("/allocations", apierrors.ValidationFailed))
	}
	return sel.Auto.IP, nil
}

// portCount is how many of allocs count as port bindings of the node
// (SPEC-0013 D31(1): an own address publishes no host port).
func portCount(allocs []infra.Allocation) int {
	n := 0
	for _, a := range allocs {
		if !a.Macvlan() {
			n++
		}
	}
	return n
}

// checkForcedEgress refuses forced egress in a mode that has none.
func checkForcedEgress(mode string) error {
	switch mode {
	case NetworkMacvlan:
		return errForceMacvlan
	case NetworkHost, NetworkCustom:
		return problem.Validation(problem.Field("/force_outgoing_ip", apierrors.ValidationFailed))
	}
	return nil
}

// hasForcedEgress reports whether servers on node can have forced egress. A
// rootless Docker has none, and its daemon starts no server that wants it
// (SPEC-0017 D15). A node that has not reported its mode counts as one whose
// Docker runs as root.
func hasForcedEgress(node infra.Node) bool {
	return deref(node.DockerMode) != infra.DockerModeRootless
}

// errForceRootless refuses forced egress on a node that has none.
func errForceRootless(detail string) error {
	p := problem.Validation(problem.Field("/force_outgoing_ip", apierrors.ValidationFailed))
	p.Detail = detail
	return p
}

// ownAddress reports whether allocs is the own address of a server.
func ownAddress(allocs []infra.Allocation) bool {
	return slices.ContainsFunc(allocs, infra.Allocation.Macvlan)
}

// takeAddress inserts a free address of c's network on nodeID for a server
// whose container port is port: want, or the lowest free one. The caller holds
// the node row (LockNode, S-11).
func (s *Service) takeAddress(ctx context.Context, tx pgx.Tx, nodeID string, c networkChoice, want *string, port int32) (infra.Allocation, error) {
	ip, err := s.freeAddress(ctx, tx, nodeID, c, want)
	if err != nil {
		return infra.Allocation{}, err
	}
	return s.Infra.InsertMacvlan(ctx, tx, nodeID, ip, port, s.Clock.Now())
}

// freeAddress is the address that takeAddress takes. A Docker network can
// overlap other networks of the node, so it also leaves out every address that
// is known to be in use there; a macvlan pool never contains one
// (applyMacvlanChange).
func (s *Service) freeAddress(ctx context.Context, tx pgx.Tx, nodeID string, c networkChoice, want *string) (string, error) {
	used, err := s.Infra.MacvlanAddresses(ctx, tx, nodeID)
	if err != nil {
		return "", err
	}
	full := errPoolFull
	if c.Mode == NetworkCustom {
		full = errNetworkFull
		ports, err := s.Infra.PortAddresses(ctx, tx, nodeID)
		if err != nil {
			return "", err
		}
		reserved, err := s.reservedAddresses(ctx, tx, nodeID)
		if err != nil {
			return "", err
		}
		runtime, err := s.Infra.NodeRuntimeOf(ctx, tx, nodeID)
		if err != nil {
			return "", err
		}
		used = slices.Concat(used, ports, reserved)
		for _, a := range runtime.InterfaceAddresses {
			used = append(used, a.Address)
		}
	}
	ip, ok := infra.PickMacvlanAddress(*c.pool, used, want)
	if !ok {
		return "", full
	}
	return ip, nil
}

// addServerNetwork sets ServerSpec.network (SPEC-0013 D1, D3; SPEC-0017 D3,
// D4): unset for a bridge server (unset reads as BRIDGE). A server with its own
// address among allocs gets that address and the gateway of its network, and
// has neither ports nor egress_ip. nodeID is the node the spec is for (a
// transfer's target). A network that the node no longer has or allows leaves
// the gateway empty: the daemon decides and refuses the start.
func (s *Service) addServerNetwork(ctx context.Context, dbtx db.DBTX, spec *daemonv1.ServerSpec, srv Server, nodeID string, allocs []infra.Allocation) error {
	n := &daemonv1.ServerNetwork{}
	var pool *infra.MacvlanPool
	switch srv.NetworkMode {
	case NetworkMacvlan:
		n.Mode = daemonv1.NetworkMode_NETWORK_MODE_MACVLAN
		var err error
		if pool, err = s.Infra.MacvlanPoolOf(ctx, dbtx, nodeID); err != nil {
			return err
		}
	case NetworkHost:
		n.Mode = daemonv1.NetworkMode_NETWORK_MODE_HOST
	case NetworkCustom:
		n.Mode, n.NetworkName = daemonv1.NetworkMode_NETWORK_MODE_CUSTOM, deref(srv.NetworkName)
		if ownAddress(allocs) {
			node, err := s.Infra.GetNode(ctx, dbtx, nodeID)
			if err != nil {
				return err
			}
			consent, err := s.Infra.Consent(ctx, dbtx, node)
			if err != nil {
				return err
			}
			if network, ok := consent.Network(n.NetworkName); ok {
				pool = network.Pool()
			}
		}
	default:
		spec.Network = nil
		return nil
	}
	spec.EgressIp = ""
	if srv.NetworkMode == NetworkMacvlan || ownAddress(allocs) {
		spec.Ports = []*daemonv1.PortBinding{}
		for _, a := range allocs {
			if a.Macvlan() {
				n.AddressV4 = a.IP
			}
		}
		if pool != nil {
			n.Gateway = pool.Gateway
		}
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
// node row (LockNode, D32(3)): 409 allocation_in_use when an assigned or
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
	used, err := s.poolAddresses(ctx, tx, nodeID, old)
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

// poolAddresses are the assigned and held addresses of nodeID that are from its
// pool. The own address of a server in a custom network is not one of them,
// also when the network of the operator overlaps the pool.
func (s *Service) poolAddresses(ctx context.Context, tx pgx.Tx, nodeID string, pool *infra.MacvlanPool) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT a.ip FROM infra.allocations a LEFT JOIN servers.servers s ON s.id = coalesce(a.server_id, a.hold_server_id)
 WHERE a.node_id = $1 AND a.kind = 'macvlan' AND s.network_mode IS DISTINCT FROM 'custom'`, nodeID)
	if err != nil {
		return nil, dbErr("pool addresses", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, dbErr("pool addresses", err)
	}
	return slices.DeleteFunc(out, func(a string) bool { return pool == nil || !pool.Contains(a) }), nil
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
// 409 allocation_conflict) and on the own address of a server in a custom
// network. The caller holds the node row (LockNode).
func (s *Service) RefusePoolAddresses(ctx context.Context, tx pgx.Tx, nodeID string, addrs []string) error {
	pool, err := s.Infra.MacvlanPoolOf(ctx, tx, nodeID)
	if err != nil {
		return err
	}
	used, err := s.Infra.MacvlanAddresses(ctx, tx, nodeID)
	if err != nil {
		return err
	}
	for _, a := range addrs {
		if pool != nil && pool.Contains(a) {
			return errPortInPool
		}
		if slices.Contains(used, a) {
			return errPortInUse
		}
	}
	return nil
}

// switchNetworkMode moves cur to the mode and network c in tx (D1, D3, D32(3);
// SPEC-0017 D3, D4). Between two modes with port allocations the server keeps
// them. An own address belongs to its network: it is released when the server
// leaves that network, and a server that needs ports then gets one. The caller
// holds the node row (LockNode), locked the server's allocations and then the
// server row, and checked that the server is offline. It returns the server
// with its new primary.
func (s *Service) switchNetworkMode(ctx context.Context, tx pgx.Tx, cur Server, c networkChoice) (Server, error) {
	if cur.ForceOutgoingIP {
		if err := checkForcedEgress(c.Mode); err != nil {
			return Server{}, err
		}
	}
	allocs, err := s.Infra.ServerAllocations(ctx, tx, cur.ID)
	if err != nil {
		return Server{}, err
	}
	if c.pool != nil || ownAddress(allocs) {
		primary, err := s.replaceAllocations(ctx, tx, cur, c, allocs)
		if err != nil {
			return Server{}, err
		}
		cur.PrimaryAllocationID = &primary.ID
	}
	cur.NetworkMode, cur.NetworkName = c.Mode, c.stored()
	return cur, setNetworkMode(ctx, tx, cur)
}

func setNetworkMode(ctx context.Context, tx pgx.Tx, srv Server) error {
	_, err := tx.Exec(ctx, `UPDATE servers.servers SET network_mode = $2, network_name = $3 WHERE id = $1`, srv.ID, srv.NetworkMode, srv.NetworkName)
	return dbErr2("set network mode", err)
}

// replaceAllocations releases allocs, all allocations of cur, and gives it one
// allocation of c as its primary: an own address or a port.
func (s *Service) replaceAllocations(ctx context.Context, tx pgx.Tx, cur Server, c networkChoice, allocs []infra.Allocation) (infra.Allocation, error) {
	q := store.New(tx)
	var primary infra.Allocation
	var err error
	if c.pool != nil {
		// Before the release, so that the server never gets the address it leaves.
		if primary, err = s.takeAddress(ctx, tx, cur.NodeID, c, nil, cur.ContainerPort); err != nil {
			return infra.Allocation{}, err
		}
	}
	if err := q.SetPrimaryAllocation(ctx, store.SetPrimaryAllocationParams{ID: cur.ID, PrimaryAllocationID: nil}); err != nil {
		return infra.Allocation{}, dbErr("clear primary", err)
	}
	for _, a := range allocs {
		if err := s.Infra.Release(ctx, tx, a.ID, cur.ID); err != nil {
			return infra.Allocation{}, dbErr("release allocation", err)
		}
	}
	if c.pool == nil {
		if primary, err = s.pickPort(ctx, tx, cur); err != nil {
			return infra.Allocation{}, err
		}
	}
	if err := s.Infra.Assign(ctx, tx, primary.ID, cur.ID); err != nil {
		return infra.Allocation{}, errAllocInUse
	}
	return primary, dbErr2("set primary", q.SetPrimaryAllocation(ctx, store.SetPrimaryAllocationParams{ID: cur.ID, PrimaryAllocationID: &primary.ID}))
}

// pickPort locks the one port allocation of a server that gives up its own
// address (AutoAllocationRequest with ip null; SPEC-0005 D5, D46).
func (s *Service) pickPort(ctx context.Context, tx pgx.Tx, cur Server) (infra.Allocation, error) {
	r, err := s.Infra.NodeResources(ctx, tx, cur.NodeID)
	if err != nil {
		return infra.Allocation{}, err
	}
	picked, err := s.pickAuto(ctx, tx, cur.NodeID, r, AutoSelection{Count: 1})
	if err != nil {
		return infra.Allocation{}, err
	}
	if err := s.Infra.CheckCapacity(ctx, tx, cur.NodeID, 1); err != nil {
		return infra.Allocation{}, err
	}
	locked, err := s.Infra.LockAllocations(ctx, tx, []string{picked[0].ID})
	if err != nil {
		return infra.Allocation{}, err
	}
	a, ok := locked[picked[0].ID]
	if !ok || !a.FreeFor(cur.ID) || a.Hold != nil || a.Macvlan() {
		return infra.Allocation{}, errAutoUnavailable
	}
	return a, nil
}

// hostOf is the host of a node's public URL ("" when unparsable).
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
