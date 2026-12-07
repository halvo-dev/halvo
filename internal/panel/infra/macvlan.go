package infra

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/infra/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Macvlan pools (SPEC-0013 D1, D3, D23, D25(19), D28, D32; TASK-0123). A
// node's pool is IPv4 only (D32(2)) and travels as NodeSettings.macvlan
// with settings_revision (SPEC-0007 D67). Its addresses become kind=macvlan
// allocations of the servers module.

// MaxMacvlanAddresses bounds the usable addresses of an ip_range (the
// contract: at most 65 536 addresses are used).
const MaxMacvlanAddresses = 1 << 16

// MacvlanPool is a node's pool in canonical text.
type MacvlanPool struct {
	Subnet  string
	Gateway string
	IPRange string
}

// Prefixes parses a canonical pool (stored pools are always canonical).
func (p MacvlanPool) Prefixes() (subnet, ipRange netip.Prefix, gateway netip.Addr, ok bool) {
	var err error
	if subnet, err = netip.ParsePrefix(p.Subnet); err != nil {
		return subnet, ipRange, gateway, false
	}
	if ipRange, err = netip.ParsePrefix(p.IPRange); err != nil {
		return subnet, ipRange, gateway, false
	}
	if gateway, err = netip.ParseAddr(p.Gateway); err != nil {
		return subnet, ipRange, gateway, false
	}
	return subnet, ipRange, gateway, true
}

// Contains reports whether ip lies inside the pool's ip_range.
func (p MacvlanPool) Contains(ip string) bool {
	_, r, _, ok := p.Prefixes()
	a, err := netip.ParseAddr(ip)
	return ok && err == nil && r.Contains(a.Unmap())
}

// ValidateMacvlanPool checks a MacvlanPool (D1, D32(2)): subnet an IPv4
// CIDR with prefix length 8–30 in canonical form outside the non-unicast
// and special-purpose blocks, gateway an IPv4 address
// in subnet (not its network or broadcast address) and outside ip_range,
// ip_range an IPv4 CIDR inside subnet with a prefix length at least the
// subnet's that still holds a usable address. Field errors point into
// NodeSettingsUpdate (/macvlan/pool/...).
func ValidateMacvlanPool(in MacvlanPool) error {
	if f := InvalidMacvlanField(in); f != "" {
		return problem.Validation(problem.Field("/macvlan/pool/"+f, apierrors.ValidationFailed))
	}
	return nil
}

// InvalidMacvlanField names the first invalid member of a pool ("" when
// it is valid): subnet, ip_range or gateway.
func InvalidMacvlanField(in MacvlanPool) string {
	subnet, err := netip.ParsePrefix(in.Subnet)
	if err != nil || !subnet.Addr().Is4() || subnet.Bits() < 8 || subnet.Bits() > 30 || subnet.Masked() != subnet || subnet.String() != in.Subnet ||
		specialPurpose(subnet) {
		return "subnet"
	}
	ipRange, err := netip.ParsePrefix(in.IPRange)
	if err != nil || !ipRange.Addr().Is4() || ipRange.Masked() != ipRange || ipRange.String() != in.IPRange ||
		ipRange.Bits() < subnet.Bits() || !subnet.Contains(ipRange.Addr()) {
		return "ip_range"
	}
	gw, err := netip.ParseAddr(in.Gateway)
	if err != nil || !gw.Is4() || gw.String() != in.Gateway || !subnet.Contains(gw) || ipRange.Contains(gw) ||
		gw == subnet.Addr() || gw == lastAddr(subnet) {
		return "gateway"
	}
	if _, ok := firstUsable(subnet, ipRange, gw, nil, nil); !ok {
		return "ip_range"
	}
	return ""
}

// nonUnicast are the IPv4 blocks a pool must not overlap (review F1): "this
// network" incl. the unspecified address, loopback, link-local (it holds
// the metadata address 169.254.169.254), multicast, and the reserved block
// incl. the limited broadcast 255.255.255.255. The daemon validates again.
var nonUnicast = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

// specialPurpose reports whether p overlaps a block of nonUnicast.
func specialPurpose(p netip.Prefix) bool {
	for _, b := range nonUnicast {
		if p.Overlaps(b) {
			return true
		}
	}
	a := p.Addr()
	return a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsMulticast() || a.IsUnspecified()
}

// lastAddr is the broadcast address of an IPv4 prefix.
func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().As4()
	v := binary.BigEndian.Uint32(b[:]) | (uint32(1)<<(32-p.Bits()) - 1)
	var out [4]byte
	binary.BigEndian.PutUint32(out[:], v)
	return netip.AddrFrom4(out)
}

// firstUsable returns the lowest address of ipRange that is a host address
// of subnet (not its network or broadcast address), not the gateway, not in
// taken and accepted by want (nil: any). At most MaxMacvlanAddresses
// addresses are considered.
func firstUsable(subnet, ipRange netip.Prefix, gw netip.Addr, taken map[netip.Addr]bool, want func(netip.Addr) bool) (netip.Addr, bool) {
	a := ipRange.Masked().Addr()
	bcast := lastAddr(subnet)
	for i := 0; i < MaxMacvlanAddresses && ipRange.Contains(a); i++ {
		if a != subnet.Addr() && a != bcast && a != gw && !taken[a] && (want == nil || want(a)) {
			return a, true
		}
		next := a.Next()
		if !next.IsValid() {
			break
		}
		a = next
	}
	return netip.Addr{}, false
}

// PickMacvlanAddress returns the lowest free address of the pool, or
// exactly want when it is a usable, free address of the pool (D32(3)).
func PickMacvlanAddress(p MacvlanPool, used []string, want *string) (string, bool) {
	subnet, ipRange, gw, ok := p.Prefixes()
	if !ok {
		return "", false
	}
	taken := make(map[netip.Addr]bool, len(used))
	for _, u := range used {
		if a, err := netip.ParseAddr(u); err == nil {
			taken[a.Unmap()] = true
		}
	}
	var accept func(netip.Addr) bool
	if want != nil {
		w, err := netip.ParseAddr(*want)
		if err != nil || !ipRange.Contains(w.Unmap()) {
			return "", false
		}
		w = w.Unmap()
		accept = func(a netip.Addr) bool { return a == w }
		// Only the wanted address can match; start the scan there.
		ipRange = netip.PrefixFrom(w, 32)
	}
	a, ok := firstUsable(subnet, ipRange, gw, taken, accept)
	if !ok {
		return "", false
	}
	return a.String(), true
}

// MacvlanPoolOf reads a node's pool (nil without one).
func (s *Service) MacvlanPoolOf(ctx context.Context, dbtx db.DBTX, nodeID string) (*MacvlanPool, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	var subnet, gw, rng *string
	err := dbtx.QueryRow(ctx, `SELECT macvlan_subnet, macvlan_gateway, macvlan_ip_range FROM infra.nodes WHERE id=$1`, nodeID).Scan(&subnet, &gw, &rng)
	if db.IsNoRows(err) {
		return nil, ErrNodeNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("infra: macvlan pool: %w", err)
	}
	if subnet == nil || gw == nil || rng == nil {
		return nil, nil
	}
	return &MacvlanPool{Subnet: *subnet, Gateway: *gw, IPRange: *rng}, nil
}

// SetMacvlanPool stores or (nil) removes a node's pool; the caller holds the
// node row FOR UPDATE and bumps settings_revision in the same transaction.
func (s *Service) SetMacvlanPool(ctx context.Context, tx pgx.Tx, nodeID string, p *MacvlanPool) error {
	var subnet, gw, rng *string
	if p != nil {
		subnet, gw, rng = &p.Subnet, &p.Gateway, &p.IPRange
	}
	_, err := tx.Exec(ctx, `UPDATE infra.nodes SET macvlan_subnet=$2, macvlan_gateway=$3, macvlan_ip_range=$4 WHERE id=$1`, nodeID, subnet, gw, rng)
	if err != nil {
		return fmt.Errorf("infra: set macvlan pool: %w", err)
	}
	return nil
}

// MacvlanAddresses lists every macvlan address of a node: assigned, held
// or a transfer's pending target address (D32(3)).
func (s *Service) MacvlanAddresses(ctx context.Context, dbtx db.DBTX, nodeID string) ([]string, error) {
	out, err := store.New(dbtx).MacvlanAddresses(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("infra: macvlan addresses: %w", err)
	}
	return out, nil
}

// PortAddresses lists the distinct IPv4 addresses of a node's port
// allocations (the cross-kind collision check, D32(3)).
func (s *Service) PortAddresses(ctx context.Context, dbtx db.DBTX, nodeID string) ([]string, error) {
	out, err := store.New(dbtx).PortAddresses(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("infra: port addresses: %w", err)
	}
	return out, nil
}

// InsertMacvlan creates a macvlan allocation of nodeID at ip; port is the
// server's container port (informational, D31(1)). The caller holds the
// node row FOR UPDATE and checked that ip is a free pool address; the
// partial unique index refuses a duplicate anyway.
func (s *Service) InsertMacvlan(ctx context.Context, tx pgx.Tx, nodeID, ip string, port int32, now time.Time) (Allocation, error) {
	id := ids.New(ids.Alloc)
	if err := store.New(tx).InsertMacvlanAllocation(ctx, store.InsertMacvlanAllocationParams{ID: id, NodeID: nodeID, Ip: ip, Port: port, CreatedAt: now}); err != nil {
		return Allocation{}, fmt.Errorf("infra: insert macvlan allocation: %w", err)
	}
	return Allocation{ID: id, NodeID: nodeID, IP: ip, Port: port, Kind: KindMacvlan}, nil
}
