package nodesettings

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/servicedestinations"
)

// The node defaults for containers (contracts/openapi/panel.yaml NodeSettings).
const (
	TmpfsSizeField  = "tmpfs_size_mib"
	TmpfsExecField  = "tmpfs_exec"
	PidsField       = "pids"
	DNSServersField = "dns_servers"
	// BridgeMTUField has a version of its own (BridgeMTUContractVersion).
	BridgeMTUField           = "bridge_mtu"
	ChownOnStartField        = "chown_on_start"
	ConsoleLinesField        = "console_lines_per_second"
	ConsoleBacklogField      = "console_backlog_lines"
	MaxTmpfsSizeMiB          = 4096
	MaxPids                  = 32768
	MaxDNSServers            = 3
	MinBridgeMTU             = 1280
	MaxBridgeMTU             = 65535
	MaxConsoleLines          = 20000
	MaxConsoleBacklog        = 5000
	DefaultTmpfsSizeMiB      = 100
	DefaultPids              = 512
	DefaultConsoleLines      = 2000
	DefaultConsoleBacklog    = 500
	maxDNSServerBytes        = 45
	dnsPort                  = 53
	containerContractVersion = "v1.11"
	// BridgeMTUContractVersion is the first minor whose daemons bring the
	// network of the servers to another MTU (TASK-0675). The field is from
	// v1.11, but an older daemon refuses every start while its network has
	// another MTU than the settings.
	BridgeMTUContractVersion = "v1.13"
)

// Container holds the desired container defaults of a node.
type Container struct {
	TmpfsSizeMiB int32
	TmpfsExec    bool
	Pids         int32
	// DNSServers are canonical addresses; empty keeps Docker's resolvers.
	DNSServers []string
	// BridgeMTU 0 is Docker's default.
	BridgeMTU           int32
	ChownOnStart        bool
	ConsoleLines        int32
	ConsoleBacklogLines int32
}

var defaultContainer = Container{TmpfsSizeMiB: DefaultTmpfsSizeMiB, Pids: DefaultPids,
	ConsoleLines: DefaultConsoleLines, ConsoleBacklogLines: DefaultConsoleBacklog}

// ContainerUpdate preserves fields with nil values.
type ContainerUpdate struct {
	TmpfsSizeMiB        *int32
	TmpfsExec           *bool
	Pids                *int32
	DNSServers          *[]string
	BridgeMTU           *int32
	ChownOnStart        *bool
	ConsoleLines        *int32
	ConsoleBacklogLines *int32
}

func (u ContainerUpdate) merge(c Container) Container {
	keep(&c.TmpfsSizeMiB, u.TmpfsSizeMiB)
	keep(&c.TmpfsExec, u.TmpfsExec)
	keep(&c.Pids, u.Pids)
	keep(&c.DNSServers, u.DNSServers)
	keep(&c.BridgeMTU, u.BridgeMTU)
	keep(&c.ChownOnStart, u.ChownOnStart)
	keep(&c.ConsoleLines, u.ConsoleLines)
	keep(&c.ConsoleBacklogLines, u.ConsoleBacklogLines)
	return c
}

func keep[T any](dst, value *T) {
	if value != nil {
		*dst = *value
	}
}

func (c Container) changedFrom(old Container) []string {
	var fields []string
	for _, f := range []struct {
		name    string
		changed bool
	}{
		{TmpfsSizeField, c.TmpfsSizeMiB != old.TmpfsSizeMiB},
		{TmpfsExecField, c.TmpfsExec != old.TmpfsExec},
		{PidsField, c.Pids != old.Pids},
		{DNSServersField, !slices.Equal(c.DNSServers, old.DNSServers)},
		{BridgeMTUField, c.BridgeMTU != old.BridgeMTU},
		{ChownOnStartField, c.ChownOnStart != old.ChownOnStart},
		{ConsoleLinesField, c.ConsoleLines != old.ConsoleLines},
		{ConsoleBacklogField, c.ConsoleBacklogLines != old.ConsoleBacklogLines},
	} {
		if f.changed {
			fields = append(fields, f.name)
		}
	}
	return fields
}

// validate checks the bounds of the contract and replaces the DNS servers by
// their canonical form.
func (u ContainerUpdate) validate() (ContainerUpdate, error) {
	var fields []problem.FieldError
	for _, f := range []struct {
		name   string
		value  *int32
		lo, hi int32
	}{
		{TmpfsSizeField, u.TmpfsSizeMiB, 1, MaxTmpfsSizeMiB},
		{PidsField, u.Pids, 1, MaxPids},
		{ConsoleLinesField, u.ConsoleLines, 1, MaxConsoleLines},
		{ConsoleBacklogField, u.ConsoleBacklogLines, 1, MaxConsoleBacklog},
	} {
		if f.value != nil && (*f.value < f.lo || *f.value > f.hi) {
			fields = append(fields, problem.Field("/"+f.name, apierrors.ValidationFailed))
		}
	}
	if mtu := u.BridgeMTU; mtu != nil && *mtu != 0 && (*mtu < MinBridgeMTU || *mtu > MaxBridgeMTU) {
		fields = append(fields, problem.Field("/"+BridgeMTUField, apierrors.ValidationFailed))
	}
	if u.DNSServers != nil {
		canonical, ok := canonicalDNSServers(*u.DNSServers)
		if !ok {
			fields = append(fields, problem.Field("/"+DNSServersField, apierrors.ValidationFailed))
		}
		u.DNSServers = &canonical
	}
	if len(fields) > 0 {
		return u, problem.Validation(fields...)
	}
	return u, nil
}

var refusedResolverRanges = [...]netip.Prefix{netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("::/96")}

// canonicalDNSServers applies the address rules of the daemon
// (internal/daemon/network ContainerDNS), which does not use a resolver that
// breaks them.
func canonicalDNSServers(servers []string) ([]string, bool) {
	if len(servers) > MaxDNSServers {
		return nil, false
	}
	canonical := make([]string, 0, len(servers))
	for _, raw := range servers {
		a, err := netip.ParseAddr(raw)
		if err != nil || len(raw) > maxDNSServerBytes || a.Zone() != "" || a.Is4In6() || !a.IsGlobalUnicast() ||
			servicedestinations.Contains(servicedestinations.ContainerEgress, a) ||
			slices.ContainsFunc(refusedResolverRanges[:], func(p netip.Prefix) bool { return p.Contains(a) }) ||
			slices.Contains(canonical, a.String()) {
			return nil, false
		}
		canonical = append(canonical, a.String())
	}
	return canonical, true
}

// refuseProtectedDNS refuses resolvers that containers must not reach: the
// protected tuples of the panel on the DNS port (SPEC-0007 D41, D56) and the
// node itself, as far as its allocations name its addresses. The daemon
// checks all addresses of its host.
func refuseProtectedDNS(ctx context.Context, tx pgx.Tx, nodeID string, servers []string) error {
	if len(servers) == 0 {
		return nil
	}
	refused := problem.Validation(problem.Field("/"+DNSServersField, apierrors.ValidationFailed))
	var payload []byte
	if err := tx.QueryRow(ctx, `SELECT tuples FROM infra.panel_protection WHERE singleton`).Scan(&payload); err != nil {
		return err
	}
	var tuples []*daemonv1.ProtectedTuple
	if err := json.Unmarshal(payload, &tuples); err != nil {
		return err
	}
	for _, t := range tuples {
		if t.GetPort() != dnsPort {
			continue
		}
		a, err := netip.ParseAddr(t.GetAddress())
		if err != nil || a.IsUnspecified() || slices.Contains(servers, a.Unmap().WithZone("").String()) {
			return refused
		}
	}
	var local bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM infra.allocations WHERE node_id = $1 AND ip = ANY($2::text[]))`,
		nodeID, servers).Scan(&local); err != nil {
		return err
	}
	if local {
		return refused
	}
	return nil
}

// ReadContainer reads the stored container defaults of a node.
func ReadContainer(ctx context.Context, q db.DBTX, nodeID string) (Container, error) {
	var c Container
	err := q.QueryRow(ctx, `SELECT tmpfs_size_mib, tmpfs_exec, pids, dns_servers, bridge_mtu, chown_on_start,
console_lines_per_second, console_backlog_lines FROM infra.nodes WHERE id = $1`, nodeID).
		Scan(&c.TmpfsSizeMiB, &c.TmpfsExec, &c.Pids, &c.DNSServers, &c.BridgeMTU, &c.ChownOnStart, &c.ConsoleLines, &c.ConsoleBacklogLines)
	return c, err
}

// addTo sets the overrides in the wire snapshot. A default stays zero, which
// selects the same value in the daemon.
func (c Container) addTo(s *daemonv1.NodeSettings) {
	override := func(v, def int32) uint32 {
		if v == def {
			return 0
		}
		return uint32(v) //nolint:gosec // positive (check constraints)
	}
	s.TmpfsSizeMib = override(c.TmpfsSizeMiB, DefaultTmpfsSizeMiB)
	s.TmpfsExec = c.TmpfsExec
	s.Pids = override(c.Pids, DefaultPids)
	s.DnsServers = c.DNSServers
	s.BridgeMtu = override(c.BridgeMTU, 0)
	s.ChownOnStart = c.ChownOnStart
	s.ConsoleLinesPerSecond = override(c.ConsoleLines, DefaultConsoleLines)
	s.ConsoleBacklogLines = override(c.ConsoleBacklogLines, DefaultConsoleBacklog)
}

// ContainerSupport is what a node can apply: the minor it speaks covers the
// container defaults and the MTU, and its daemon reports the names in
// Unsupported as fields it cannot apply.
type ContainerSupport struct {
	Defaults, BridgeMTU bool
	Unsupported         []string
}

// refuse refuses the non-default values of u that the node cannot apply.
func (s ContainerSupport) refuse(u ContainerUpdate) error {
	overrides := u.merge(defaultContainer).changedFrom(defaultContainer)
	if i := slices.Index(overrides, BridgeMTUField); i >= 0 {
		if err := refuseUnsupported(overrides[i:i+1], BridgeMTUContractVersion, s.BridgeMTU, s.Unsupported); err != nil {
			return err
		}
		overrides = slices.Delete(overrides, i, i+1)
	}
	return refuseUnsupported(overrides, containerContractVersion, s.Defaults, s.Unsupported)
}

// SetContainerTx validates and stores the supplied defaults under the
// caller's node lock. A changed revision queues delivery through the
// existing outbox.
func SetContainerTx(ctx context.Context, tx pgx.Tx, nodeID string, update ContainerUpdate, support ContainerSupport) ([]string, error) {
	update, err := update.validate()
	if err != nil {
		return nil, err
	}
	if err := support.refuse(update); err != nil {
		return nil, err
	}
	if update.DNSServers != nil {
		if err := refuseProtectedDNS(ctx, tx, nodeID, *update.DNSServers); err != nil {
			return nil, err
		}
	}
	old, err := ReadContainer(ctx, tx, nodeID)
	if err != nil {
		return nil, err
	}
	next := update.merge(old)
	changed := next.changedFrom(old)
	if len(changed) == 0 {
		return nil, nil
	}
	_, err = tx.Exec(ctx, `UPDATE infra.nodes SET tmpfs_size_mib = $2, tmpfs_exec = $3, pids = $4, dns_servers = $5,
bridge_mtu = $6, chown_on_start = $7, console_lines_per_second = $8, console_backlog_lines = $9,
settings_revision = settings_revision + 1 WHERE id = $1`,
		nodeID, next.TmpfsSizeMiB, next.TmpfsExec, next.Pids, next.DNSServers, next.BridgeMTU, next.ChownOnStart, next.ConsoleLines, next.ConsoleBacklogLines)
	return changed, err
}
