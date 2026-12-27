package infra

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Host facts of a node (TASK-0580, NodeLink v1.13): the addresses of its
// interfaces and its swap accounting (NodeRuntimeReport, stored), its load,
// swap and disks (ResourceReport, in memory with the node samples), and the
// addresses an admin advertises for it.

// HostFactsContractVersion is the first minor whose nodes report host facts;
// like the rest of v1.13 it is not negotiated yet.
const HostFactsContractVersion = DeleteFilesContractVersion

// Bounds of the host facts (S-07, node_link.proto).
const (
	MaxInterfaceAddresses = 64
	maxInterfaceNameBytes = 15
	MaxNodeDisks          = 32
	maxMountPointBytes    = 255
	maxHostBytes          = 1 << 62
	// MaxAdvertisedIPs bounds NodeSettingsUpdate.advertised_ips.
	MaxAdvertisedIPs = 32
)

// AdvertisedIPsField is the name of the setting in the API and the activity.
const AdvertisedIPsField = "advertised_ips"

// InterfaceAddress is one address of a node's interface.
type InterfaceAddress struct {
	Interface string `json:"interface"`
	Address   string `json:"address"`
}

// NodeDisk is a mount of the node that holds a directory of Halvo.
type NodeDisk struct {
	MountPoint string
	TotalBytes int64
	UsedBytes  int64
	// Purposes are the names of NodeDisk.purposes in the API.
	Purposes []string
}

// Swap accounting of a node; the empty string is "not reported".
const (
	SwapAccountingSupported   = "supported"
	SwapAccountingUnsupported = "unsupported"
)

var swapAccountings = map[daemonv1.SwapAccounting]string{
	daemonv1.SwapAccounting_SWAP_ACCOUNTING_UNSPECIFIED: "",
	daemonv1.SwapAccounting_SWAP_ACCOUNTING_SUPPORTED:   SwapAccountingSupported,
	daemonv1.SwapAccounting_SWAP_ACCOUNTING_UNSUPPORTED: SwapAccountingUnsupported,
}

var diskPurposes = map[daemonv1.NodeDiskPurpose]string{
	daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_ROOT:     "root",
	daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_DATA:     "data",
	daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_BACKUPS:  "backups",
	daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_ARCHIVES: "archives",
	daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_LOGS:     "logs",
	daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_TEMP:     "temp",
	daemonv1.NodeDiskPurpose_NODE_DISK_PURPOSE_DOCKER:   "docker",
}

// SupportsHostFacts reports whether the current enrollment negotiated a
// minor with the host facts. Every other node has not reported them,
// whatever an earlier daemon of it did.
func (n Node) SupportsHostFacts() bool {
	return n.LastSeenAt != nil && n.knowsContract(HostFactsContractVersion)
}

// validateHostFacts checks the host facts of a NodeRuntimeReport.
func validateHostFacts(r *daemonv1.NodeRuntimeReport) error {
	if _, ok := swapAccountings[r.GetSwapAccounting()]; !ok || len(r.GetInterfaceAddresses()) > MaxInterfaceAddresses {
		return ErrInvalidRuntimeReport
	}
	for _, a := range r.GetInterfaceAddresses() {
		if !interfaceName(a.GetInterface()) || !interfaceAddress(a.GetAddress()) {
			return ErrInvalidRuntimeReport
		}
	}
	return nil
}

func interfaceName(s string) bool {
	return s != "" && len(s) <= maxInterfaceNameBytes && strings.IndexFunc(s, func(r rune) bool { return r < ' ' || r > '~' }) < 0
}

// interfaceAddress accepts a canonical literal without a zone that is no
// loopback, link-local, multicast or unspecified address.
func interfaceAddress(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && a.String() == s && a.Zone() == "" && !a.Is4In6() &&
		!a.IsUnspecified() && !a.IsLoopback() && !a.IsLinkLocalUnicast() && !a.IsMulticast()
}

// hostFactsOf returns the stored form of the host facts of a validated
// report. A report with neither of them comes from an older node, whose
// fields were stripped: nothing is stored then. A node without any address
// still reports its swap accounting and gets an empty list.
func hostFactsOf(r *daemonv1.NodeRuntimeReport) (addresses []byte, swap *string, err error) {
	if s := swapAccountings[r.GetSwapAccounting()]; s != "" {
		swap = &s
	}
	if swap == nil && len(r.GetInterfaceAddresses()) == 0 {
		return nil, nil, nil
	}
	list := make([]InterfaceAddress, 0, len(r.GetInterfaceAddresses()))
	for _, a := range r.GetInterfaceAddresses() {
		list = append(list, InterfaceAddress{Interface: a.GetInterface(), Address: a.GetAddress()})
	}
	addresses, err = json.Marshal(list)
	return addresses, swap, err
}

// ValidateNodeUse checks the load, the swap and the disks of a
// ResourceReport's node part: used never exceeds total, and the disks are at
// most MaxNodeDisks, sorted by distinct mount points.
func ValidateNodeUse(n *daemonv1.NodeResources) error {
	if n.GetSwapTotalBytes() > maxHostBytes || n.GetSwapUsedBytes() > n.GetSwapTotalBytes() || len(n.GetDisks()) > MaxNodeDisks {
		return ErrInvalidNodeUse
	}
	last := ""
	for _, d := range n.GetDisks() {
		mount := d.GetMountPoint()
		if !strings.HasPrefix(mount, "/") || len(mount) > maxMountPointBytes || !printable(mount) || mount <= last ||
			d.GetTotalBytes() > maxHostBytes || d.GetUsedBytes() > d.GetTotalBytes() || len(d.GetPurposes()) == 0 || len(d.GetPurposes()) > len(diskPurposes) {
			return ErrInvalidNodeUse
		}
		last = mount
		for i, p := range d.GetPurposes() {
			if _, ok := diskPurposes[p]; !ok || slices.Contains(d.GetPurposes()[:i], p) {
				return ErrInvalidNodeUse
			}
		}
	}
	return nil
}

// AddNodeUse copies the load, the swap and the disks of a validated report
// into a node sample; what the node did not report stays nil.
func (s *StatsSample) AddNodeUse(n *daemonv1.NodeResources) {
	s.LoadAvg1Permille, s.LoadAvg5Permille, s.LoadAvg15Permille = whole[int](n.LoadAvg1Permille), whole[int](n.LoadAvg5Permille), whole[int](n.LoadAvg15Permille)
	s.SwapTotalBytes, s.SwapUsedBytes = whole[int64](n.SwapTotalBytes), whole[int64](n.SwapUsedBytes)
	for _, d := range n.GetDisks() {
		disk := NodeDisk{MountPoint: d.GetMountPoint(), TotalBytes: int64(d.GetTotalBytes()), UsedBytes: int64(d.GetUsedBytes())} //nolint:gosec // ≤ maxHostBytes
		for _, p := range d.GetPurposes() {
			disk.Purposes = append(disk.Purposes, diskPurposes[p])
		}
		s.Disks = append(s.Disks, disk)
	}
}

// whole converts a value of a validated report (≤ maxHostBytes).
func whole[T int | int64, V uint32 | uint64](v *V) *T {
	if v == nil {
		return nil
	}
	n := T(*v)
	return &n
}

// AdvertisedIPs returns the addresses an admin advertises for the node, in
// the order the admin gave them.
func (s *Service) AdvertisedIPs(ctx context.Context, dbtx db.DBTX, nodeID string) ([]string, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	ips, err := store.New(dbtx).NodeAdvertisedIPs(ctx, nodeID)
	if db.IsNoRows(err) {
		return nil, ErrNodeNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("infra: advertised addresses: %w", err)
	}
	return ips, nil
}

// setAdvertisedIPsTx stores validated addresses under the caller's node lock
// and reports whether the list changed.
func (s *Service) setAdvertisedIPsTx(ctx context.Context, tx pgx.Tx, nodeID string, ips []string) (bool, error) {
	old, err := s.AdvertisedIPs(ctx, tx, nodeID)
	if err != nil || slices.Equal(old, ips) {
		return false, err
	}
	if err := store.New(tx).SetNodeAdvertisedIPs(ctx, store.SetNodeAdvertisedIPsParams{ID: nodeID, AdvertisedIps: ips}); err != nil {
		return false, fmt.Errorf("infra: set advertised addresses: %w", err)
	}
	return true, nil
}

// canonicalAdvertisedIPs returns the addresses in canonical text form. An
// address must be one an allocation can use (ParseAllocationIP), but no
// wildcard and no loopback address; the same address twice is refused in any
// spelling.
func canonicalAdvertisedIPs(ips []string) ([]string, []problem.FieldError) {
	const pointer = "/" + AdvertisedIPsField
	if len(ips) > MaxAdvertisedIPs {
		return nil, []problem.FieldError{problem.Field(pointer, apierrors.ValidationFailed)}
	}
	var bad []problem.FieldError
	out := make([]string, 0, len(ips))
	for i, s := range ips {
		a, ok := ParseAllocationIP(s)
		if !ok || a.IsUnspecified() || a.IsLoopback() || slices.Contains(out, a.String()) {
			bad = append(bad, problem.Field(pointer+"/"+strconv.Itoa(i), apierrors.ValidationFailed))
			continue
		}
		out = append(out, a.String())
	}
	return out, bad
}
