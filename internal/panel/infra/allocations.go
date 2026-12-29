package infra

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/infra/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Allocations (SPEC-0005 § Behavior 1, 2; D1–D8, D40, D44, D59, D68). The
// infra module owns infra.allocations; the servers module decides what a
// server's allocations and holds become and calls these primitives inside
// its transactions, which hold the node row first (lock order, doc.go).

// Limits (SPEC-0005 § Limits).
const (
	MaxAllocationPorts      = 64    // port entries per create request
	MaxPortsPerRange        = 1000  // ports of one a-b entry
	MaxAllocationsPerCreate = 10000 // addresses × ports of one request
	MaxCIDRAddresses        = 128   // IPv4 /25, IPv6 /121
	MaxHostnameAddresses    = 16    // addresses of a resolved hostname
	HostnameTimeout         = 5 * time.Second
	MaxAliasRunes           = 255
	MaxNotesRunes           = 256
	MinAllocationPort       = 1024
	MaxAllocationPort       = 65535
	MaxAutoRangeSpan        = 10000 // port_end − port_start + 1
	MaxPortBindingsPerNode  = 4000  // D60, D67
	MaxAllocationsPerServer = 100
	MaxAllocationPage       = 500
	defaultGamePortStart    = 25565
	defaultGamePortEnd      = 25600
)

// seedDefaultAllocations provisions the first game's host ports at the
// first Hello, when the daemon's reserved ports are known. RecordHello holds
// the node row (its UPDATE); its durable session counter prevents reseeding
// on reconnect or re-enrollment, including after an admin deletes the range.
func (s *Service) seedDefaultAllocations(ctx context.Context, tx pgx.Tx, nodeID string) error {
	existing, err := s.ListAllocations(ctx, tx, nodeID, AllocationFilter{Limit: 1})
	if err != nil || len(existing) > 0 {
		return err
	}
	node, err := s.GetNode(ctx, tx, nodeID)
	if err != nil {
		return err
	}
	r, err := s.NodeResources(ctx, tx, nodeID)
	if err != nil {
		return err
	}
	u, err := url.Parse(node.PublicURL)
	if err != nil {
		return err
	}
	// A DNS name (possibly pointing at NAT) does not prove that an address
	// exists on the daemon host. Bind all IPv4 interfaces in that case; the
	// node hostname remains the advertised alias. No DNS/network I/O in tx.
	ip := WildcardIPv4
	if a, ok := ParseAllocationIP(u.Hostname()); ok && (!a.Is6() || r.IPv6()) {
		ip = a.String()
	}
	alias := u.Hostname()
	auto := r.AutoAllocation
	if auto == nil {
		auto = &AutoAllocation{PortStart: defaultGamePortStart, PortEnd: defaultGamePortEnd}
		// Client self-service stays disabled (SPEC-0005 D8). The range is
		// editable through the existing node settings and allocations UI.
		if err := s.SetAutoAllocation(ctx, tx, nodeID, *auto); err != nil {
			return err
		}
	}
	var ports []int32
	var entries []string
	for p := auto.PortStart; p <= auto.PortEnd; p++ {
		if slices.Contains(r.DaemonPorts(), p) {
			continue
		}
		ports = append(ports, p)
		entries = append(entries, strconv.Itoa(int(p)))
	}
	_, _, err = s.CreateAllocations(ctx, tx, nodeID, []string{ip}, ports, entries, &alias)
	return err
}

// Hold states (D59).
const (
	HoldPending   = "pending"
	HoldRunning   = "running"
	HoldReleasing = "releasing"
	// SPEC-0011 D2, D36: a target allocation held for a transfer until its
	// commit, and a source allocation kept reserved from the commit until
	// the transfer is final. Both are owned by the transfer engine only:
	// the port-hold paths of SPEC-0005 (start results, offline events,
	// Hello applied_ports, purge) never change them.
	HoldTransfer       = "transfer"
	HoldTransferSource = "transfer_source"
)

// Transfer reports whether the hold belongs to a transfer (SPEC-0011 D2,
// D36) rather than to a container.
func (h *Hold) Transfer() bool {
	return h != nil && (h.State == HoldTransfer || h.State == HoldTransferSource)
}

// Wildcard addresses (D2).
const (
	WildcardIPv4 = "0.0.0.0"
	WildcardIPv6 = "::"
)

// Hold is the one port hold of an allocation (D59).
type Hold struct {
	ServerID    string
	State       string
	CommandID   *string
	ContainerID *string
	Generation  *int64
	// TransferID is the transfer of a transfer hold (SPEC-0011 D2, D36);
	// only written, the generic reads leave it nil (the state tells the
	// kind, TransferHolds returns the owner).
	TransferID *string
}

// Allocation is one row of infra.allocations.
type Allocation struct {
	ID       string
	NodeID   string
	IP       string
	Port     int32
	Alias    *string
	ServerID *string // the desired holder
	Notes    *string
	Hold     *Hold
	// ShowPort shows the port in the address users see; Locked lets only an
	// admin take the allocation from its server (TASK-0537).
	ShowPort bool
	Locked   bool
	// Kind is port or macvlan (SPEC-0013 D3, D31(1)): a macvlan row is a
	// pool address of a macvlan server; it is never free and never
	// selected, and it is deleted once no holder and no hold remain.
	Kind string
}

// Allocation kinds (SPEC-0013 D31(1)).
const (
	KindPort    = "port"
	KindMacvlan = "macvlan"
)

// Macvlan reports whether the allocation is a macvlan pool address.
func (a Allocation) Macvlan() bool { return a.Kind == KindMacvlan }

// IPv6 reports whether the allocation's address is an IPv6 address.
func (a Allocation) IPv6() bool { return strings.Contains(a.IP, ":") }

// Wildcard reports whether the address is 0.0.0.0 or ::.
func (a Allocation) Wildcard() bool { return a.IP == WildcardIPv4 || a.IP == WildcardIPv6 }

// Loopback reports whether the address is in 127.0.0.0/8.
func (a Allocation) Loopback() bool {
	addr, err := netip.ParseAddr(a.IP)
	return err == nil && addr.IsLoopback()
}

// FreeFor reports whether the allocation is free for serverID: no desired
// holder and no hold, or a hold of serverID itself (D44, D59).
func (a Allocation) FreeFor(serverID string) bool {
	return a.ServerID == nil && (a.Hold == nil || a.Hold.ServerID == serverID)
}

// allocRow is the common shape of every generated allocation row.
type allocRow = store.GetAllocationRow

func fromAlloc(r allocRow) Allocation {
	a := Allocation{ID: r.ID, NodeID: r.NodeID, IP: r.Ip, Port: r.Port, Alias: r.Alias, ServerID: r.ServerID, Notes: r.Notes, Kind: r.Kind,
		ShowPort: r.ShowPort, Locked: r.IsLocked}
	if r.HoldServerID != nil && r.HoldState != nil {
		a.Hold = &Hold{ServerID: *r.HoldServerID, State: *r.HoldState, CommandID: r.HoldCommandID,
			ContainerID: r.HoldContainerID, Generation: r.HoldGeneration}
	}
	return a
}

func convert[R any](rows []R, conv func(R) allocRow) []Allocation {
	out := make([]Allocation, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromAlloc(conv(r)))
	}
	return out
}

// ParseAllocationIP checks one literal address against D2 and returns its
// canonical text. Allowed: global, private and shared unicast IPv4 and
// IPv6, IPv4 loopback 127.0.0.0/8, and the wildcards 0.0.0.0 and ::.
// Refused: ::1, link-local, multicast, other unspecified forms
// (0.0.0.0/8 except 0.0.0.0), broadcast, IPv4-mapped IPv6 and zones.
func ParseAllocationIP(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return netip.Addr{}, false
	}
	return a, AllowedAddr(a)
}

// AllowedAddr applies the D2 address rules to a parsed address.
func AllowedAddr(a netip.Addr) bool {
	switch {
	case !a.IsValid(), a.Zone() != "", a.Is4In6():
		return false
	case a.Is4():
		b := a.As4()
		switch {
		case a == netip.IPv4Unspecified():
			return true
		case a.IsLoopback():
			return true
		case b[0] == 0, a == netip.AddrFrom4([4]byte{255, 255, 255, 255}):
			return false
		}
		return a.IsGlobalUnicast()
	default:
		if a == netip.IPv6Unspecified() {
			return true
		}
		return a.IsGlobalUnicast()
	}
}

// Resolver resolves a hostname to addresses (S-12: the hostname is only
// resolved, never used as a path or argument). *net.Resolver implements it.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

var hostName = regexp.MustCompile(`^(?i)[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*\.?$`)

// ExpandAddresses turns the create request's ip member (an address, a CIDR
// or a hostname, D2) into canonical addresses. A hostname is resolved once
// with a 5 s timeout; it must yield 1–16 addresses that each pass D2. The
// returned hostname is "" for an address or a CIDR. Every failure is 422
// /ip.
func ExpandAddresses(ctx context.Context, r Resolver, in string) (addrs []string, hostname string, err error) {
	bad := problem.Validation(problem.Field("/ip", apierrors.ValidationFailed))
	if in == "" || len(in) > 253 || hasControl(in) {
		return nil, "", bad
	}
	if strings.Contains(in, "/") {
		p, perr := netip.ParsePrefix(in)
		if perr != nil || p.Addr().Zone() != "" || p.Addr().Is4In6() {
			return nil, "", bad
		}
		switch {
		case p.Addr().Is4() && p.Bits() >= 25:
		case p.Addr().Is6() && p.Bits() >= 121:
		default:
			return nil, "", bad
		}
		p = p.Masked()
		for a := p.Addr(); p.Contains(a); a = a.Next() {
			if !AllowedAddr(a) {
				return nil, "", bad
			}
			addrs = append(addrs, a.String())
			if !a.Next().IsValid() {
				break
			}
		}
		return addrs, "", nil
	}
	if a, perr := netip.ParseAddr(in); perr == nil {
		if a.Zone() != "" || !AllowedAddr(a) {
			return nil, "", bad
		}
		return []string{a.String()}, "", nil
	}
	if strings.ContainsAny(in, ":%[]") || !hostName.MatchString(in) {
		return nil, "", bad
	}
	if r == nil {
		r = net.DefaultResolver
	}
	rctx, cancel := context.WithTimeout(ctx, HostnameTimeout)
	defer cancel()
	found, lerr := r.LookupNetIP(rctx, "ip", in)
	if lerr != nil || len(found) == 0 || len(found) > MaxHostnameAddresses {
		return nil, "", bad
	}
	seen := map[string]bool{}
	for _, a := range found {
		a = a.Unmap()
		if a.Zone() != "" || !AllowedAddr(a) {
			return nil, "", bad
		}
		if s := a.String(); !seen[s] {
			seen[s] = true
			addrs = append(addrs, s)
		}
	}
	return addrs, strings.TrimSuffix(strings.ToLower(in), "."), nil
}

var portEntry = regexp.MustCompile(`^(\d{4,5})(?:-(\d{4,5}))?$`)

// ExpandPorts parses the port entries of D3: 1–64 single ports or ranges
// a-b (a ≤ b, ≤ 1000 ports) in 1024–65535; field errors point at
// /ports/<i>. Duplicates across entries collapse.
func ExpandPorts(entries []string) ([]int32, error) {
	var fields []problem.FieldError
	if len(entries) < 1 || len(entries) > MaxAllocationPorts {
		return nil, problem.Validation(problem.Field("/ports", apierrors.ValidationFailed))
	}
	seen := map[int32]bool{}
	var out []int32
	for i, e := range entries {
		ptr := "/ports/" + strconv.Itoa(i)
		m := portEntry.FindStringSubmatch(e)
		if m == nil {
			fields = append(fields, problem.Field(ptr, apierrors.ValidationFailed))
			continue
		}
		lo, _ := strconv.Atoi(m[1])
		hi := lo
		if m[2] != "" {
			hi, _ = strconv.Atoi(m[2])
		}
		if lo < MinAllocationPort || hi > MaxAllocationPort || lo > hi || hi-lo+1 > MaxPortsPerRange {
			fields = append(fields, problem.Field(ptr, apierrors.ValidationFailed))
			continue
		}
		for p := lo; p <= hi; p++ {
			if !seen[int32(p)] { //nolint:gosec // ≤ 65535
				seen[int32(p)] = true       //nolint:gosec // ≤ 65535
				out = append(out, int32(p)) //nolint:gosec // ≤ 65535
			}
		}
	}
	if len(fields) > 0 {
		return nil, problem.Validation(fields...)
	}
	slices.Sort(out)
	return out, nil
}

// DaemonPorts are the node's own ports allocations must avoid (T-C10): the
// data-path API port and the SFTP port from the last Hello or the last change
// of its listeners, and those it may still use after that change.
func (r Resources) DaemonPorts() []int32 {
	var out []int32
	if r.APIPort != nil {
		out = append(out, *r.APIPort)
	}
	if r.SftpPort != nil {
		out = append(out, *r.SftpPort)
	}
	return append(out, r.ListenerPorts...)
}

// ValidText checks alias or notes: at most n characters of valid UTF-8
// without control characters.
func ValidText(s string, n int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= n && !strings.ContainsFunc(s, func(r rune) bool {
		return r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0)
	})
}

// AutoAllocation is a node's client auto-allocation range (D8).
type AutoAllocation struct {
	Enabled   bool
	PortStart int32
	PortEnd   int32
}

// ValidateAutoAllocation checks a range: ports 1024–65535, start ≤ end and
// a span of at most 10 000 ports (pointers into NodeSettingsUpdate).
func ValidateAutoAllocation(a AutoAllocation) error {
	var f []problem.FieldError
	if a.PortStart < MinAllocationPort || a.PortStart > MaxAllocationPort {
		f = append(f, problem.Field("/auto_allocation/port_start", apierrors.ValidationFailed))
	}
	if a.PortEnd < MinAllocationPort || a.PortEnd > MaxAllocationPort || a.PortEnd < a.PortStart || a.PortEnd-a.PortStart+1 > MaxAutoRangeSpan {
		f = append(f, problem.Field("/auto_allocation/port_end", apierrors.ValidationFailed))
	}
	if len(f) > 0 {
		return problem.Validation(f...)
	}
	return nil
}

// SetAutoAllocation stores a node's range; the caller holds the node row
// and has validated it.
func (s *Service) SetAutoAllocation(ctx context.Context, tx pgx.Tx, nodeID string, a AutoAllocation) error {
	return store.New(tx).SetAutoAllocation(ctx, store.SetAutoAllocationParams{
		ID: nodeID, Enabled: a.Enabled, PortStart: &a.PortStart, PortEnd: &a.PortEnd,
	})
}

// LockNodeShare takes the node row FOR SHARE in tx (allocation changes that
// neither change a server's desired set nor grow the node's count).
func (s *Service) LockNodeShare(ctx context.Context, tx pgx.Tx, nodeID string) error {
	if !ids.Valid(ids.Node, nodeID) {
		return ErrNodeNotFound
	}
	_, err := store.New(tx).NodeEpochForShare(ctx, nodeID)
	if db.IsNoRows(err) {
		return ErrNodeNotFound
	}
	return err
}

// AllocationFilter selects a page of a node's allocations.
type AllocationFilter struct {
	IP        *string
	Port      *int32
	Assigned  *bool
	AfterIP   *string
	AfterPort int32
	Limit     int
}

// ListAllocations returns a page ordered by (ip, port).
func (s *Service) ListAllocations(ctx context.Context, dbtx db.DBTX, nodeID string, f AllocationFilter) ([]Allocation, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	rows, err := store.New(dbtx).ListAllocations(ctx, store.ListAllocationsParams{
		NodeID: nodeID, Ip: f.IP, Port: f.Port, Assigned: f.Assigned, AfterIp: f.AfterIP, AfterPort: f.AfterPort,
		Max: int32(f.Limit), //nolint:gosec // ≤ 501
	})
	if err != nil {
		return nil, fmt.Errorf("infra: list allocations: %w", err)
	}
	return convert(rows, func(r store.ListAllocationsRow) allocRow { return allocRow(r) }), nil
}

// ErrAllocationNotFound is the 404 of an unknown allocation.
var ErrAllocationNotFound = problem.New(apierrors.NotFound, "The allocation does not exist.")

// GetAllocation reads one allocation through dbtx.
func (s *Service) GetAllocation(ctx context.Context, dbtx db.DBTX, id string) (Allocation, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	if !ids.Valid(ids.Alloc, id) {
		return Allocation{}, ErrAllocationNotFound
	}
	r, err := store.New(dbtx).GetAllocation(ctx, id)
	if db.IsNoRows(err) {
		return Allocation{}, ErrAllocationNotFound
	}
	if err != nil {
		return Allocation{}, fmt.Errorf("infra: get allocation: %w", err)
	}
	return fromAlloc(r), nil
}

// GetAllocations reads allocations by ID; one that does not exist is left out.
func (s *Service) GetAllocations(ctx context.Context, allocIDs []string) ([]Allocation, error) {
	rows, err := store.New(s.pool).GetAllocations(ctx, allocIDs)
	if err != nil {
		return nil, fmt.Errorf("infra: get allocations: %w", err)
	}
	return convert(rows, func(r store.GetAllocationsRow) allocRow { return allocRow(r) }), nil
}

// LockAllocations locks the given allocations FOR UPDATE in ID order and
// returns the existing ones by ID.
func (s *Service) LockAllocations(ctx context.Context, tx pgx.Tx, allocIDs []string) (map[string]Allocation, error) {
	valid := make([]string, 0, len(allocIDs))
	for _, id := range allocIDs {
		if ids.Valid(ids.Alloc, id) {
			valid = append(valid, id)
		}
	}
	out := map[string]Allocation{}
	if len(valid) == 0 {
		return out, nil
	}
	rows, err := store.New(tx).LockAllocations(ctx, valid)
	if err != nil {
		return nil, fmt.Errorf("infra: lock allocations: %w", err)
	}
	for _, a := range convert(rows, func(r store.LockAllocationsRow) allocRow { return allocRow(r) }) {
		out[a.ID] = a
	}
	return out, nil
}

// LockAllocationsOnIP locks every allocation of a node on one address.
func (s *Service) LockAllocationsOnIP(ctx context.Context, tx pgx.Tx, nodeID, ip string) ([]Allocation, error) {
	rows, err := store.New(tx).LockAllocationsOnIP(ctx, store.LockAllocationsOnIPParams{NodeID: nodeID, Ip: ip})
	if err != nil {
		return nil, fmt.Errorf("infra: lock allocations on ip: %w", err)
	}
	return convert(rows, func(r store.LockAllocationsOnIPRow) allocRow { return allocRow(r) }), nil
}

// ServerAllocations returns a server's desired allocations by (ip, port).
func (s *Service) ServerAllocations(ctx context.Context, dbtx db.DBTX, serverID string) ([]Allocation, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	rows, err := store.New(dbtx).ServerAllocations(ctx, &serverID)
	if err != nil {
		return nil, fmt.Errorf("infra: server allocations: %w", err)
	}
	return convert(rows, func(r store.ServerAllocationsRow) allocRow { return allocRow(r) }), nil
}

// ServersAllocations returns the desired allocations of several servers.
func (s *Service) ServersAllocations(ctx context.Context, dbtx db.DBTX, serverIDs []string) (map[string][]Allocation, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	rows, err := store.New(dbtx).ServersAllocations(ctx, serverIDs)
	if err != nil {
		return nil, fmt.Errorf("infra: servers allocations: %w", err)
	}
	out := map[string][]Allocation{}
	for _, a := range convert(rows, func(r store.ServersAllocationsRow) allocRow { return allocRow(r) }) {
		out[*a.ServerID] = append(out[*a.ServerID], a)
	}
	return out, nil
}

// HeldBy returns the allocations a server holds, in ID order.
func (s *Service) HeldBy(ctx context.Context, dbtx db.DBTX, serverID string) ([]Allocation, error) {
	rows, err := store.New(dbtx).HeldBy(ctx, &serverID)
	if err != nil {
		return nil, fmt.Errorf("infra: held by: %w", err)
	}
	return convert(rows, func(r store.HeldByRow) allocRow { return allocRow(r) }), nil
}

// NodeHolds returns every held allocation of a node, in ID order.
func (s *Service) NodeHolds(ctx context.Context, tx pgx.Tx, nodeID string) ([]Allocation, error) {
	rows, err := store.New(tx).NodeHolds(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("infra: node holds: %w", err)
	}
	return convert(rows, func(r store.NodeHoldsRow) allocRow { return allocRow(r) }), nil
}

// AddrPort is an (ip, port) pair of a binding.
type AddrPort struct {
	IP   string
	Port int32
}

// AllocationsAt returns the node's allocations at the given pairs.
func (s *Service) AllocationsAt(ctx context.Context, tx pgx.Tx, nodeID string, at []AddrPort) (map[AddrPort]Allocation, error) {
	out := map[AddrPort]Allocation{}
	if len(at) == 0 {
		return out, nil
	}
	ips, ports := make([]string, 0, len(at)), make([]int32, 0, len(at))
	for _, p := range at {
		ips, ports = append(ips, p.IP), append(ports, p.Port)
	}
	rows, err := store.New(tx).AllocationsAt(ctx, store.AllocationsAtParams{NodeID: nodeID, Ips: ips, Ports: ports})
	if err != nil {
		return nil, fmt.Errorf("infra: allocations at: %w", err)
	}
	for _, a := range convert(rows, func(r store.AllocationsAtRow) allocRow { return allocRow(r) }) {
		out[AddrPort{a.IP, a.Port}] = a
	}
	return out, nil
}

// CountCommitted counts the node's allocations with a desired holder or any
// hold, each once (D68); the caller holds the node row (LockNode).
func (s *Service) CountCommitted(ctx context.Context, tx pgx.Tx, nodeID string) (int64, error) {
	n, err := store.New(tx).CountCommitted(ctx, nodeID)
	if err != nil {
		return 0, fmt.Errorf("infra: count committed: %w", err)
	}
	return n, nil
}

// ErrNodeCapacity is the 409 of D60/D67: the node would exceed 4 000
// committed allocations.
var ErrNodeCapacity = problem.New(apierrors.NodeCapacityExceeded, "The node has the maximum number of port bindings.")

// CheckCapacity fails with ErrNodeCapacity when adding n newly committed
// allocations would exceed MaxPortBindingsPerNode (D67, D68). The caller
// holds the node row (LockNode).
func (s *Service) CheckCapacity(ctx context.Context, tx pgx.Tx, nodeID string, n int) error {
	if n <= 0 {
		return nil
	}
	have, err := s.CountCommitted(ctx, tx, nodeID)
	if err != nil {
		return err
	}
	if have+int64(n) > MaxPortBindingsPerNode {
		return ErrNodeCapacity
	}
	return nil
}

// ErrAllocationConflict is the 409 of D4.
var ErrAllocationConflict = problem.New(apierrors.AllocationConflict, "A port cannot be on the wildcard and on a concrete address of the same family.")

// CreateAllocations inserts addrs × ports on a node under its row lock
// (§ Behavior 1.2): the daemon ports are refused (T-C10, 422 at the port
// entry that contains them), D4 is checked against the existing rows and
// within the request, existing pairs are skipped and counted.
func (s *Service) CreateAllocations(ctx context.Context, tx pgx.Tx, nodeID string, addrs []string, ports []int32, entries []string, alias *string) (created, skipped int, err error) {
	if err := s.LockNode(ctx, tx, nodeID); err != nil {
		return 0, 0, err
	}
	r, err := s.NodeResources(ctx, tx, nodeID)
	if err != nil {
		return 0, 0, err
	}
	if total := len(addrs) * len(ports); total > MaxAllocationsPerCreate {
		return 0, 0, problem.Validation(problem.Field("/ports", apierrors.ValidationFailed))
	}
	var fields []problem.FieldError
	for _, dp := range r.DaemonPorts() {
		if slices.Contains(ports, dp) {
			for i, e := range entries {
				if entryContains(e, dp) {
					fields = append(fields, problem.Field("/ports/"+strconv.Itoa(i), apierrors.ValidationFailed))
				}
			}
		}
	}
	if len(fields) > 0 {
		return 0, 0, problem.Validation(fields...)
	}
	q := store.New(tx)
	kinds := map[[2]bool]bool{} // {ipv6, wildcard}
	for _, a := range addrs {
		v6 := strings.Contains(a, ":")
		kinds[[2]bool{v6, a == WildcardIPv4 || a == WildcardIPv6}] = true
	}
	for k := range kinds {
		if kinds[[2]bool{k[0], !k[1]}] {
			return 0, 0, ErrAllocationConflict // wildcard and concrete of one family in one request
		}
		hits, err := q.WildcardConflict(ctx, store.WildcardConflictParams{NodeID: nodeID, Ipv6: k[0], Ports: ports, Wildcard: k[1]})
		if err != nil {
			return 0, 0, fmt.Errorf("infra: wildcard check: %w", err)
		}
		if len(hits) > 0 {
			return 0, 0, ErrAllocationConflict
		}
	}
	total := len(addrs) * len(ports)
	newIDs, ips, ps := make([]string, 0, total), make([]string, 0, total), make([]int32, 0, total)
	for _, a := range addrs {
		for _, p := range ports {
			newIDs, ips, ps = append(newIDs, ids.New(ids.Alloc)), append(ips, a), append(ps, p)
		}
	}
	n, err := q.InsertAllocations(ctx, store.InsertAllocationsParams{
		Ids: newIDs, NodeID: nodeID, Ips: ips, Ports: ps, Alias: alias, CreatedAt: s.clock.Now(),
	})
	if err != nil {
		return 0, 0, fmt.Errorf("infra: insert allocations: %w", err)
	}
	return int(n), total - int(n), nil
}

func entryContains(e string, p int32) bool {
	m := portEntry.FindStringSubmatch(e)
	if m == nil {
		return false
	}
	lo, _ := strconv.Atoi(m[1])
	hi := lo
	if m[2] != "" {
		hi, _ = strconv.Atoi(m[2])
	}
	return int(p) >= lo && int(p) <= hi
}

// AllocationDisplay are the operator's fields of an allocation.
type AllocationDisplay struct {
	Alias    *string
	ShowPort bool
	Locked   bool
}

// SetDisplay stores the operator's fields; false if the allocation is not
// the node's.
func (s *Service) SetDisplay(ctx context.Context, tx pgx.Tx, nodeID, id string, d AllocationDisplay) (bool, error) {
	n, err := store.New(tx).SetAllocationDisplay(ctx, store.SetAllocationDisplayParams{ID: id, NodeID: nodeID, Alias: d.Alias, ShowPort: d.ShowPort, IsLocked: d.Locked})
	return n == 1, err
}

// MoveFree moves every port allocation of the node from one address to
// another (canonical, allowed, different). The caller holds the node row
// (LockNode), has locked the rows on oldIP and checked that they are free and
// that newIP is outside the macvlan pool.
func (s *Service) MoveFree(ctx context.Context, tx pgx.Tx, nodeID, oldIP, newIP string) (int, error) {
	q := store.New(tx)
	hit, err := q.AllocationIPConflict(ctx, store.AllocationIPConflictParams{NodeID: nodeID, OldIp: oldIP, NewIp: newIP,
		Ipv6: strings.Contains(newIP, ":"), Wildcard: newIP == WildcardIPv4 || newIP == WildcardIPv6})
	if err != nil {
		return 0, fmt.Errorf("infra: address conflict: %w", err)
	}
	if hit != nil && *hit {
		return 0, problem.New(apierrors.AllocationConflict, "A port of the old address is already in use on the new address, on the wildcard address or by a macvlan address.")
	}
	n, err := q.MoveAllocationsIP(ctx, store.MoveAllocationsIPParams{NodeID: nodeID, OldIp: oldIP, NewIp: newIP})
	if err != nil {
		return 0, fmt.Errorf("infra: move allocations: %w", err)
	}
	return int(n), nil
}

// DeleteFree deletes the given allocations of a node that are free; the
// caller has locked and checked them.
func (s *Service) DeleteFree(ctx context.Context, tx pgx.Tx, nodeID string, allocIDs []string) (int, error) {
	n, err := store.New(tx).DeleteAllocations(ctx, store.DeleteAllocationsParams{Ids: allocIDs, NodeID: nodeID})
	return int(n), err
}

// errAssign means an allocation was not free for the server at its write.
var errAssign = errors.New("infra: allocation not free")

// Assign makes serverID the desired holder of a locked, free allocation.
func (s *Service) Assign(ctx context.Context, tx pgx.Tx, id, serverID string) error {
	n, err := store.New(tx).AssignAllocation(ctx, store.AssignAllocationParams{ID: id, ServerID: &serverID})
	if err != nil {
		return fmt.Errorf("infra: assign: %w", err)
	}
	if n != 1 {
		return errAssign
	}
	return nil
}

// Release clears the desired holder and the notes of a server's allocation;
// a pending or running hold becomes releasing (D44, D59). The caller has
// already moved the server's primary away (D45).
func (s *Service) Release(ctx context.Context, tx pgx.Tx, id, serverID string) error {
	n, err := store.New(tx).ReleaseAllocation(ctx, store.ReleaseAllocationParams{ID: id, ServerID: &serverID})
	if err != nil {
		return fmt.Errorf("infra: release: %w", err)
	}
	if n != 1 {
		return errAssign
	}
	return s.dropOrphanMacvlan(ctx, tx, id)
}

// dropOrphanMacvlan deletes a macvlan address that has neither a desired
// holder nor a hold left (SPEC-0013 D31(1), D32(3)): it never becomes a
// free row. A port allocation is never touched.
func (s *Service) dropOrphanMacvlan(ctx context.Context, tx pgx.Tx, id string) error {
	if _, err := store.New(tx).DeleteOrphanMacvlan(ctx, id); err != nil {
		return fmt.Errorf("infra: drop released macvlan address: %w", err)
	}
	return nil
}

// SetNotes sets the notes of a server's allocation.
func (s *Service) SetNotes(ctx context.Context, tx pgx.Tx, id, serverID string, notes *string) (bool, error) {
	n, err := store.New(tx).SetAllocationNotes(ctx, store.SetAllocationNotesParams{ID: id, ServerID: &serverID, Notes: notes})
	return n == 1, err
}

// SetHold writes an allocation's hold; a nil hold clears it.
func (s *Service) SetHold(ctx context.Context, tx pgx.Tx, id string, h *Hold) error {
	q := store.New(tx)
	if h == nil {
		if err := q.ClearHold(ctx, id); err != nil {
			return err
		}
		return s.dropOrphanMacvlan(ctx, tx, id)
	}
	return q.SetHold(ctx, store.SetHoldParams{ID: id, HoldServerID: &h.ServerID, HoldState: &h.State,
		HoldCommandID: h.CommandID, HoldContainerID: h.ContainerID, HoldGeneration: h.Generation, HoldTransferID: h.TransferID})
}

// FreeFilter selects free allocations for auto-allocation.
type FreeFilter struct {
	IP          *string
	IPv6Allowed bool
	PortStart   int32
	PortEnd     int32
	Limit       int
}

// FreeAllocations returns free rows of a node, lowest (ip, port) first.
func (s *Service) FreeAllocations(ctx context.Context, tx pgx.Tx, nodeID string, f FreeFilter) ([]Allocation, error) {
	rows, err := store.New(tx).FreeAllocations(ctx, store.FreeAllocationsParams{
		NodeID: nodeID, Ip: f.IP, Ipv6Allowed: f.IPv6Allowed, PortStart: f.PortStart, PortEnd: f.PortEnd,
		Max: int32(f.Limit), //nolint:gosec // ≤ 10 000
	})
	if err != nil {
		return nil, fmt.Errorf("infra: free allocations: %w", err)
	}
	return convert(rows, func(r store.FreeAllocationsRow) allocRow { return allocRow(r) }), nil
}

// DedicatedAddresses lists the node's addresses without any desired holder
// or hold, lowest first (D46).
func (s *Service) DedicatedAddresses(ctx context.Context, tx pgx.Tx, nodeID string, ipv6Allowed bool) ([]string, error) {
	return store.New(tx).DedicatedAddresses(ctx, store.DedicatedAddressesParams{NodeID: nodeID, Ipv6Allowed: ipv6Allowed})
}

// CreateAt inserts one allocation at the lowest port in [lo, hi] on ip that
// is unused on ip, not taken by the other kind of the family (D4) and not a
// daemon port; ok is false when there is none. The caller holds the node
// row (LockNode).
func (s *Service) CreateAt(ctx context.Context, tx pgx.Tx, nodeID, ip string, lo, hi int32, skip []int32) (Allocation, bool, error) {
	q := store.New(tx)
	v6 := strings.Contains(ip, ":")
	used, err := q.UsedPorts(ctx, store.UsedPortsParams{NodeID: nodeID, PortStart: lo, PortEnd: hi, Ip: ip, Ipv6: v6,
		Wildcard: ip == WildcardIPv4 || ip == WildcardIPv6})
	if err != nil {
		return Allocation{}, false, fmt.Errorf("infra: used ports: %w", err)
	}
	taken := map[int32]bool{}
	for _, p := range used {
		taken[p] = true
	}
	for _, p := range skip {
		taken[p] = true
	}
	for p := lo; p <= hi; p++ {
		if taken[p] {
			continue
		}
		a := Allocation{ID: ids.New(ids.Alloc), NodeID: nodeID, IP: ip, Port: p}
		if err := q.InsertAllocation(ctx, store.InsertAllocationParams{ID: a.ID, NodeID: nodeID, Ip: ip, Port: p, CreatedAt: s.clock.Now()}); err != nil {
			return Allocation{}, false, fmt.Errorf("infra: insert allocation: %w", err)
		}
		return a, true, nil
	}
	return Allocation{}, false, nil
}

// TransferHolds returns the allocations a transfer holds (hold state
// transfer or transfer_source, SPEC-0011 D2, D36), in ID order. The caller
// locks them (LockAllocations) before it changes one.
func (s *Service) TransferHolds(ctx context.Context, q db.DBTX, transferID string) ([]Allocation, error) {
	rows, err := q.Query(ctx, `SELECT id, node_id, ip, port, alias, server_id, notes, hold_server_id, hold_state, hold_command_id,
       hold_container_id, hold_generation, kind, show_port, is_locked FROM infra.allocations WHERE hold_transfer_id = $1 ORDER BY id`, transferID)
	if err != nil {
		return nil, fmt.Errorf("infra: transfer holds: %w", err)
	}
	defer rows.Close()
	var out []Allocation
	for rows.Next() {
		var r allocRow
		if err := rows.Scan(&r.ID, &r.NodeID, &r.Ip, &r.Port, &r.Alias, &r.ServerID, &r.Notes, &r.HoldServerID, &r.HoldState,
			&r.HoldCommandID, &r.HoldContainerID, &r.HoldGeneration, &r.Kind, &r.ShowPort, &r.IsLocked); err != nil {
			return nil, fmt.Errorf("infra: transfer holds: %w", err)
		}
		a := fromAlloc(r)
		if a.Hold != nil {
			a.Hold.TransferID = &transferID
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("infra: transfer holds: %w", err)
	}
	return out, nil
}
