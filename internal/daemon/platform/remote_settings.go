package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/link"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
)

// The daemon settings of the panel (NodeSettings.daemon, SPEC-0017 D9,
// TASK-0582). The daemon checks a block against the host and applies all of it
// or nothing. A value that is set on the node wins over the panel. After a
// change the daemon expects the NodeLink back; if it does not return in time the
// previous block is in force again.

const (
	// remoteStateFile keeps the block in force and the last answer.
	remoteStateFile = "daemon-settings.json"
	maxRemoteState  = 256 << 10

	// listenerOverlap is how long a previous address stays open, and
	// maxPreviousSockets how many of them (S-08).
	listenerOverlap    = 10 * time.Minute
	maxPreviousSockets = 8
	// linkReturn is how long the NodeLink may stay away after a change.
	linkReturn = 5 * time.Minute
)

// refusedSetting is a setting the node did not apply.
type refusedSetting struct {
	Field string `json:"field"`
	Code  string `json:"code"`
}

// remoteState is what the daemon remembers of the panel's block.
type remoteState struct {
	// Node and Epoch are the enrollment the block belongs to (S-04).
	Node  string `json:"node"`
	Epoch uint64 `json:"epoch"`
	// Revision is the last processed settings revision with its answer:
	// Refused are fields of the block, Outside other fields of NodeSettings.
	Revision uint64                      `json:"revision"`
	Status   daemonv1.NodeSettingsStatus `json:"status"`
	Refused  []refusedSetting            `json:"refused,omitempty"`
	Outside  []refusedSetting            `json:"outside,omitempty"`
	// Applied is the last block the daemon accepted. Previous is the last one
	// the NodeLink came back with, until it comes back with Applied.
	Applied  daemonsettings.Settings  `json:"applied"`
	Previous *daemonsettings.Settings `json:"previous,omitempty"`
	// Fallback is the block of the last start that could not use Applied.
	Fallback *daemonsettings.Settings `json:"fallback,omitempty"`
	// RolledBack is the block the daemon went back from. It does not apply
	// the same one again.
	RolledBack *daemonsettings.Settings `json:"rolled_back,omitempty"`
}

// liveSettings are the values in force.
type liveSettings struct {
	config.Config
	zone string // of the containers
}

// remoteHost answers what only the host knows.
type remoteHost struct {
	memory     uint64 // 0: unknown
	hasAddress func(netip.Addr) (bool, error)
	// allocated are the ports of the servers' allocations.
	allocated func(context.Context) ([]uint16, error)
	// panel are the addresses and the port of the panel.
	panel func() ([]netip.Addr, uint16)
}

// remoteSettings holds the values in force and changes them.
type remoteSettings struct {
	local   config.Config // as set on the node
	locked  []string      // fields that keep their local value
	enabled bool          // the contract has the block
	host    remoteHost
	logger  *slog.Logger
	// onChange receives every new set of values for what does not read them
	// at each use. report asks for a new NodeRuntimeReport and hello for a
	// new Hello, which carries the ports.
	onChange      func(liveSettings)
	report, hello func()
	hostKey       string // fingerprint of the SFTP host key

	live     atomic.Pointer[liveSettings]
	ports    atomic.Pointer[[]uint16]
	interval chan struct{} // the disk check interval changed
	wake     chan struct{} // the run loop has something new to wait for
	lost     chan error    // a listener that cannot be opened again

	mu         sync.Mutex
	state      remoteState
	current    daemonsettings.Settings // the block in force
	data, sftp *service
	linkUp     bool
	helloDue   bool
	deadline   time.Time // for the return of the NodeLink
}

// newRemoteSettings loads the block that was in force before the restart.
func newRemoteSettings(c config.Config, contract, node string, epoch uint64, logger *slog.Logger) *remoteSettings {
	listen := new(net.ListenConfig).Listen
	r := &remoteSettings{local: c, locked: lockedDaemonSettings(c), enabled: speaksDaemonSettings(contract), logger: logger,
		onChange: func(liveSettings) {}, report: func() {}, hello: func() {},
		interval: make(chan struct{}, 1), wake: make(chan struct{}, 1), lost: make(chan error, 1),
		state: remoteState{Node: node, Epoch: epoch}, data: newService(daemonsettings.Listen, listen), sftp: newService(daemonsettings.SFTPListen, listen)}
	if r.enabled {
		stored, err := readRemoteState(c.StateDir)
		switch {
		case err != nil:
			// The panel delivers its block again with the next Hello.
			logger.Error("stored daemon settings not readable; starting with the values of this node", "error", err.Error())
		case stored.Node == node && stored.Epoch == epoch:
			r.state = r.unlocked(stored)
		default:
			// Of another enrollment (S-04), or there is none.
			_ = os.Remove(filepath.Join(c.StateDir, remoteStateFile))
		}
	}
	r.current = r.state.Applied
	r.use(withRemote(c, r.current))
	return r
}

func readRemoteState(stateDir string) (remoteState, error) {
	var s remoteState
	path := filepath.Join(stateDir, remoteStateFile)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxRemoteState {
		return s, errors.New("not a state file")
	}
	raw, err := os.ReadFile(path) //nolint:gosec // the daemon's own state file
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return remoteState{}, err
	}
	for _, block := range []*daemonsettings.Settings{&s.Applied, s.Previous, s.Fallback} {
		if block != nil && len(block.Invalid()) > 0 {
			return remoteState{}, errors.New("a value is out of bounds")
		}
	}
	return s, nil
}

// withStoredRemote returns c with the values of the panel that the daemon of
// this node applied last, for halvod doctor.
func withStoredRemote(contract string, c config.Config) config.Config {
	if !speaksDaemonSettings(contract) {
		return c
	}
	stored, err := readRemoteState(c.StateDir)
	if err != nil {
		return c
	}
	return withRemote(c, stored.Applied.Merge(daemonsettings.Settings{}, lockedDaemonSettings(c)))
}

// lockedDaemonSettings are the settings the panel cannot change on this node:
// all of them with --no-remote-settings, else those that are set locally.
func lockedDaemonSettings(c config.Config) []string {
	var locked []string
	for _, name := range daemonsettings.Fields() {
		local, ok := c.Setting(daemonsettings.Flag(name))
		if c.NoRemoteSettings || ok && local.Source != config.SourceDefault {
			locked = append(locked, name)
		}
	}
	return locked
}

// unlocked takes the fields that were locked since from the stored blocks.
func (r *remoteSettings) unlocked(s remoteState) remoteState {
	s.Applied = s.Applied.Merge(daemonsettings.Settings{}, r.locked)
	for _, block := range []*daemonsettings.Settings{s.Previous, s.Fallback, s.RolledBack} {
		if block != nil {
			*block = block.Merge(daemonsettings.Settings{}, r.locked)
		}
	}
	return s
}

// withRemote returns c with the values of the panel.
func withRemote(c config.Config, s daemonsettings.Settings) config.Config {
	if s.Listen != nil {
		c.Listen = *s.Listen
	}
	if s.SFTPListen != nil {
		c.SftpListen = *s.SFTPListen
	}
	if s.LogLevel != nil {
		_ = c.LogLevel.UnmarshalText([]byte(*s.LogLevel)) // one of the four levels
	}
	if s.LogMaxSizeMiB != nil {
		c.LogMaxSize = strconv.FormatInt(*s.LogMaxSizeMiB, 10) + "m"
	}
	if s.LogMaxFile != nil {
		c.LogMaxFile = int(*s.LogMaxFile)
	}
	if size, err := config.Bytes(c.LogMaxSize); err == nil && c.LogMaxFile > 0 {
		c.LogBytes = size * uint64(c.LogMaxFile)
	}
	if s.InstallerMemoryMiB != nil {
		c.InstallerMemory = uint64(*s.InstallerMemoryMiB) << 20 //nolint:gosec // 256 to 16384
	}
	if s.Timezone != nil {
		c.Timezone = *s.Timezone
	}
	if s.CPUBurst != nil {
		c.CPUBurst = *s.CPUBurst
	}
	if s.DiskCheckIntervalSeconds != nil {
		c.DiskCheckInterval = time.Duration(*s.DiskCheckIntervalSeconds) * time.Second
	}
	if s.SearchSkip != nil {
		c.SearchSkip = *s.SearchSkip
	}
	if s.PullTimeoutSeconds != nil {
		c.PullTimeout = time.Duration(*s.PullTimeoutSeconds) * time.Second
	}
	if s.PullMaxBytes != nil {
		c.PullMaxBytes = *s.PullMaxBytes
	}
	return c
}

// config returns the values in force.
func (r *remoteSettings) config() liveSettings { return *r.live.Load() }

// ownPorts are the ports of every address the daemon accepts connections on, or
// is about to.
func (r *remoteSettings) ownPorts() []uint16 { return slices.Clone(*r.ports.Load()) }

// publishPorts publishes the ports of the open sockets and those of next.
func (r *remoteSettings) publishPorts(next ...string) {
	ports := []uint16{}
	add := func(p uint16) {
		if p != 0 && !slices.Contains(ports, p) {
			ports = append(ports, p)
		}
	}
	for _, s := range []*service{r.data, r.sftp} {
		for _, o := range s.sockets() {
			add(o.port)
		}
	}
	for _, address := range next {
		add(listenPort(address))
	}
	r.ports.Store(&ports)
}

// use puts values in force.
func (r *remoteSettings) use(c config.Config) {
	before := r.live.Load()
	next := &liveSettings{Config: c, zone: ResolveTimezone(c.Timezone).Name}
	r.live.Store(next)
	if before != nil && before.DiskCheckInterval != c.DiskCheckInterval {
		notify(r.interval)
	}
	r.publishPorts(c.Listen, c.SftpListen)
	r.onChange(*next)
}

func notify(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// open binds the listeners at the start of the daemon. When the addresses of
// the panel cannot be bound, the daemon starts with those it had before, so that
// it still reaches the panel, and tries again with the next delivery.
func (r *remoteSettings) open(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	blocks := []daemonsettings.Settings{r.state.Applied}
	if r.state.Previous != nil {
		blocks = append(blocks, *r.state.Previous)
		r.deadline = time.Now().Add(linkReturn)
	}
	if r.state.Fallback != nil {
		blocks = append(blocks, *r.state.Fallback)
	}
	blocks = append(blocks, daemonsettings.Settings{})
	var refused []refusedSetting
	var err error
	for i, block := range blocks {
		if i > 0 && same(block, blocks[i-1]) {
			continue
		}
		next := withRemote(r.local, block)
		moves, field, bindErr := r.bind(ctx, next)
		if bindErr != nil {
			if err = bindErr; field == daemonsettings.SFTPListen {
				err = fmt.Errorf("halvod: SFTP listener: %w", bindErr)
			}
			if refused == nil {
				refused = []refusedSetting{{Field: field, Code: bindCode(bindErr)}}
			}
			continue
		}
		for _, m := range moves {
			m.commit(time.Time{})
		}
		r.current = block
		r.use(next)
		state := r.state
		state.Fallback = nil
		if i > 0 {
			r.logger.Error("the listeners of the panel's settings cannot be opened; starting with the previous ones", "field", refused[0].Field, "error_code", refused[0].Code)
			state.Status, state.Refused, state.Previous, state.Fallback = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_REJECTED, refused, nil, &block
		}
		return r.save(state)
	}
	return err
}

func same(a, b daemonsettings.Settings) bool { return len(a.Changed(b)) == 0 }

// bind prepares both listeners of next. On an error everything is as before and
// field names the listener.
func (r *remoteSettings) bind(ctx context.Context, next config.Config) (moves []*move, field string, err error) {
	for _, l := range []struct {
		service *service
		address string
	}{{r.data, next.Listen}, {r.sftp, next.SftpListen}} {
		m, err := l.service.prepare(ctx, l.address)
		if err == nil {
			moves = append(moves, m)
			continue
		}
		for _, m := range slices.Backward(moves) {
			err = errors.Join(err, m.undo(ctx))
		}
		if errors.Is(err, errListenerLost) {
			select {
			case r.lost <- err:
			default:
			}
		}
		return nil, l.service.field, err
	}
	return moves, "", nil
}

// attach connects the values to what checks and uses them.
func (r *remoteSettings) attach(facts hostFacts, db *store.Store, guard *network.Guard, admission *runtime.Admission) {
	r.host = remoteHost{memory: facts.MemTotal, hasAddress: network.HostHasAddress, allocated: allocatedPorts(db), panel: guard.Panel}
	r.onChange = func(l liveSettings) {
		processLevel.Set(l.LogLevel)
		admission.SetHeadroom(runtime.ContainerHeadroom(l.LogBytes))
	}
}

// The values as their consumers read them.

func (r *remoteSettings) containerValues() docker.ContainerValues {
	l := r.config()
	return docker.ContainerValues{LogMaxSize: l.LogMaxSize, LogMaxFile: l.LogMaxFile, Timezone: l.zone}
}

func (r *remoteSettings) installer() (uint64, string) {
	l := r.config()
	return l.InstallerMemory, l.zone
}

func (r *remoteSettings) pullLimits() (time.Duration, int64) {
	l := r.config()
	return l.PullTimeout, l.PullMaxBytes
}

func (r *remoteSettings) cpuBurst() bool       { return r.config().CPUBurst }
func (r *remoteSettings) searchSkip() []string { return r.config().SearchSkip }

// usesSFTP reports whether SFTP is on or the panel may turn it on.
func (r *remoteSettings) usesSFTP() bool {
	return r.config().SftpListen != "" || r.enabled && !slices.Contains(r.locked, daemonsettings.SFTPListen)
}

// announce puts the ports of the moment into a Hello; without SFTP it has no
// SftpInfo.
func (r *remoteSettings) announce(hello *daemonv1.HelloRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.helloDue = false
	if s := r.data.current; s != nil && hello.System != nil {
		hello.System.ApiPort = uint32(s.port)
	}
	hello.Sftp = nil
	if s := r.sftp.current; s != nil {
		hello.Sftp = link.SftpInfo(netip.AddrPortFrom(netip.IPv6Unspecified(), s.port), r.hostKey)
	}
}

func bindCode(err error) string {
	switch {
	case errors.Is(err, syscall.EADDRINUSE):
		return string(apierrors.DaemonPortInUse)
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		return string(apierrors.DaemonAddressUnavailable)
	}
	return string(apierrors.Internal)
}

// ignored names the values of the block that this node does not apply: those it
// has locked, and settings this version does not know.
func (r *remoteSettings) ignored(p *daemonv1.DaemonSettings) []string {
	if !r.on() {
		return nil
	}
	var names []string
	for _, name := range daemonsettings.FromProto(p).Changed(daemonsettings.Settings{}) {
		if slices.Contains(r.locked, name) {
			names = append(names, name)
		}
	}
	for raw := p.ProtoReflect().GetUnknown(); len(raw) > 0; {
		number, _, n := protowire.ConsumeField(raw)
		if n < 0 {
			break
		}
		if name := "unknown_" + strconv.Itoa(int(number)); !slices.Contains(names, name) && len(names) < len(daemonsettings.Fields())+8 {
			names = append(names, name)
		}
		raw = raw[n:]
	}
	return names
}

// apply processes the block of a snapshot. The answer is stored; only a failure
// of the daemon itself is an error.
func (r *remoteSettings) apply(ctx context.Context, s *daemonv1.NodeSettings) error {
	if !r.on() {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if s.GetSettingsRevision() < r.state.Revision {
		return nil // an earlier change that arrives late
	}
	want := daemonsettings.FromProto(s.GetDaemon()).Merge(daemonsettings.Settings{}, r.locked)
	next := r.state
	if next.RolledBack != nil && !same(want, *next.RolledBack) {
		next.RolledBack = nil
	}
	switch {
	case next.RolledBack != nil:
		next.Status, next.Refused = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_ROLLED_BACK, nil
	case same(want, r.current):
		next.Status, next.Refused, next.Applied = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED, nil, want
	case next.Status == daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_REJECTED && next.Revision == s.GetSettingsRevision() && same(r.current, next.Applied):
		// Answered; it is checked again with the next revision.
	default:
		return r.change(ctx, want, next, s)
	}
	next.Revision = s.GetSettingsRevision()
	return r.save(next)
}

// change checks want and puts it in force, or stores why not.
func (r *remoteSettings) change(ctx context.Context, want daemonsettings.Settings, state remoteState, s *daemonv1.NodeSettings) error {
	next := withRemote(r.local, want)
	// From here on no server gets the new ports.
	r.publishPorts(next.Listen, next.SftpListen)
	state.Revision = s.GetSettingsRevision()
	refused, err := r.check(ctx, want, next, s)
	if err != nil {
		r.publishPorts()
		return err
	}
	var moves []*move
	if len(refused) == 0 {
		var field string
		if moves, field, err = r.bind(ctx, next); err != nil {
			refused = []refusedSetting{{Field: field, Code: bindCode(err)}}
			r.logger.Warn("a listener of the panel's settings cannot be opened", "field", field, "error", err.Error())
		}
	}
	if len(refused) > 0 {
		r.publishPorts()
		r.logger.Warn("daemon settings of the panel refused; the previous values stay in force", "settings_revision", state.Revision, "refused", refused)
		state.Status, state.Refused = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_REJECTED, refused
		return r.save(state)
	}
	before := r.current
	state.Status, state.Refused, state.Applied, state.Fallback = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED, nil, want, nil
	// Of several changes without the NodeLink in between, all are taken back.
	if state.Previous == nil {
		state.Previous = &before
	} else if same(want, *state.Previous) {
		state.Previous = nil
	}
	if err := r.save(state); err != nil {
		for _, m := range slices.Backward(moves) {
			err = errors.Join(err, m.undo(ctx))
		}
		r.publishPorts()
		return err
	}
	changed := want.Changed(before)
	r.commit(moves, time.Now().Add(listenerOverlap))
	r.current, r.deadline = want, time.Now().Add(linkReturn)
	r.use(next)
	r.logger.Info("daemon settings of the panel applied", "settings_revision", state.Revision, "changed", changed)
	notify(r.wake)
	return nil
}

// commit serves the prepared addresses. A new one asks for a new Hello.
func (r *remoteSettings) commit(moves []*move, closeAt time.Time) {
	for _, m := range moves {
		m.commit(closeAt)
		r.helloDue = r.helloDue || m != nil
	}
	for len(r.data.previous)+len(r.sftp.previous) > maxPreviousSockets {
		oldest := r.data
		if len(r.data.previous) == 0 || len(r.sftp.previous) > 0 && r.sftp.previous[0].closeAt.Before(r.data.previous[0].closeAt) {
			oldest = r.sftp
		}
		oldest.closeOldest()
	}
}

// check returns the fields that this host cannot apply, in the order of
// daemonsettings.Fields.
func (r *remoteSettings) check(ctx context.Context, want daemonsettings.Settings, next config.Config, s *daemonv1.NodeSettings) ([]refusedSetting, error) {
	codes := map[string]apierrors.Code{}
	for _, name := range want.Invalid() {
		codes[name] = apierrors.DaemonSettingOutOfRange
	}
	for _, name := range want.Changed(daemonsettings.Settings{}) {
		// The daemon has no trusted proxies and no extra origins yet
		// (SPEC-0017 D10, D11), so it must not claim to apply them.
		if daemonsettings.RootOnly(name) {
			codes[name] = apierrors.DaemonSettingOutOfRange
		}
	}
	if m := want.InstallerMemoryMiB; m != nil && r.host.memory > 0 && next.InstallerMemory > r.host.memory {
		codes[daemonsettings.InstallerMemoryMiB] = apierrors.DaemonSettingOutOfRange
	}
	if want.Timezone != nil && codes[daemonsettings.Timezone] == "" && !validZone(*want.Timezone) {
		codes[daemonsettings.Timezone] = apierrors.DaemonTimezoneUnknown
	}
	for _, l := range []struct {
		service, other *service
		address, next  string // next is that of the other service
	}{{r.data, r.sftp, next.Listen, next.SftpListen}, {r.sftp, r.data, next.SftpListen, next.Listen}} {
		if l.address == "" || l.address == l.service.address() || codes[l.service.field] != "" {
			continue
		}
		code, err := r.checkListener(ctx, l.service, l.other, l.address, l.next, s)
		if err != nil {
			return nil, err
		}
		if code != "" {
			codes[l.service.field] = code
		}
	}
	var refused []refusedSetting
	for _, name := range daemonsettings.Fields() {
		if codes[name] != "" {
			refused = append(refused, refusedSetting{Field: name, Code: string(codes[name])})
		}
	}
	return refused, nil
}

func (r *remoteSettings) checkListener(ctx context.Context, service, other *service, address, otherAddress string, s *daemonv1.NodeSettings) (apierrors.Code, error) {
	host, _, _ := net.SplitHostPort(address)
	port := listenPort(address)
	if a, err := netip.ParseAddr(host); err == nil {
		has, err := r.host.hasAddress(a)
		if err != nil {
			return "", fmt.Errorf("halvod: addresses of this host: %w", err)
		}
		if !has {
			return apierrors.DaemonAddressUnavailable, nil
		}
	}
	if service == r.data {
		// The rules of the command line: cleartext only on loopback, and a
		// certificate that is ordered on this listener needs port 443.
		if a, _ := netip.ParseAddr(host); r.local.Dev && !a.IsLoopback() {
			return apierrors.DaemonAddressUnavailable, nil
		}
		if r.local.TLSACMEDomain != "" && r.local.TLSACMEChallenge == config.ChallengeTLSALPN01 && port != 443 {
			return apierrors.DaemonSettingOutOfRange, nil
		}
	}
	taken := []uint16{listenPort(otherAddress)}
	for _, o := range other.sockets() {
		taken = append(taken, o.port)
	}
	if r.local.TLSACMEDomain != "" && r.local.TLSACMEChallenge == config.ChallengeHTTP01 {
		// Open only during an order, which would fail then.
		taken = append(taken, listenPort(r.local.TLSACMEHTTPListen))
	}
	for _, a := range s.GetContainerAccess() {
		taken = append(taken, uint16(min(a.GetPort(), 65535)))
	}
	allocated, err := r.host.allocated(ctx)
	if err != nil {
		return "", fmt.Errorf("halvod: ports of the servers: %w", err)
	}
	if slices.Contains(taken, port) || slices.Contains(allocated, port) {
		return apierrors.DaemonPortInUse, nil
	}
	if addrs, panelPort := r.host.panel(); panelPort == port {
		for _, a := range addrs {
			if has, err := r.host.hasAddress(a); err == nil && has {
				return apierrors.DaemonPortInUse, nil
			}
		}
	}
	return "", nil
}

// allocatedPorts are the host ports of every server of this node, also of a
// container that still has the ports of an older spec.
func allocatedPorts(db *store.Store) func(context.Context) ([]uint16, error) {
	return func(ctx context.Context) ([]uint16, error) {
		servers, err := db.Servers(ctx)
		if err != nil {
			return nil, err
		}
		var ports []uint16
		for _, s := range servers {
			spec, err := s.ServerSpec()
			if err != nil {
				return nil, err
			}
			for _, p := range spec.GetPorts() {
				ports = append(ports, uint16(p.GetHostPort())) //nolint:gosec // a port
			}
			for _, p := range s.Ports {
				ports = append(ports, uint16(p.HostPort)) //nolint:gosec // a port
			}
		}
		return ports, nil
	}
}

// save stores a changed state and reports it.
func (r *remoteSettings) save(next remoteState) error {
	if reflect.DeepEqual(next, r.state) {
		return nil
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := persistStateFile(r.local.StateDir, remoteStateFile, string(raw)); err != nil {
		return fmt.Errorf("halvod: daemon settings: %w", err)
	}
	r.state = next
	r.report()
	return nil
}

// on reports whether the daemon processes NodeSettings.daemon.
func (r *remoteSettings) on() bool { return r != nil && r.enabled }

// settle adds what became of the fields outside the block to the answer for a
// revision whose block was processed.
func (r *remoteSettings) settle(revision uint64, outside []refusedSetting) error {
	if !r.on() {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state.Revision != revision {
		return nil
	}
	next := r.state
	next.Outside = outside
	return r.save(next)
}

// answer is the answer to a command. Without a status the block of this revision
// was not processed.
func (r *remoteSettings) answer(revision uint64) *daemonv1.NodeSettingsOutcome {
	if r.on() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if o := r.state.outcome(); o.GetSettingsRevision() == revision && o != nil {
			return o
		}
	}
	return &daemonv1.NodeSettingsOutcome{SettingsRevision: revision}
}

// outcome is the answer to the last processed revision; nil before the first.
func (s remoteState) outcome() *daemonv1.NodeSettingsOutcome {
	if s.Status == daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_UNSPECIFIED {
		return nil
	}
	o := &daemonv1.NodeSettingsOutcome{SettingsRevision: s.Revision, Status: s.Status}
	for _, f := range slices.Concat(s.Refused, s.Outside) {
		if len(o.RejectedFields) < maxRejectedFields {
			o.RejectedFields = append(o.RejectedFields, &daemonv1.RejectedNodeSetting{Field: f.Field, Code: f.Code})
		}
	}
	if o.Status == daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED && len(s.Outside) > 0 {
		o.Status = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_REJECTED
	}
	return o
}

// maxRejectedFields bounds the refused fields of an answer (node_link.proto).
const maxRejectedFields = 32

// connected is called when a NodeLink session stands: the panel is reachable
// with the values in force.
func (r *remoteSettings) connected() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.linkUp = true
	r.confirm()
	notify(r.wake)
}

func (r *remoteSettings) disconnected() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.linkUp && r.state.Previous != nil {
		r.deadline = time.Now().Add(linkReturn) // it has to return from now on
		notify(r.wake)
	}
	r.linkUp = false
}

func (r *remoteSettings) confirm() {
	if r.state.Previous == nil {
		return
	}
	next := r.state
	next.Previous = nil
	if err := r.save(next); err != nil {
		r.logger.Warn("daemon settings not stored", "error", err.Error())
	}
}

// run closes previous addresses when their time is over and takes a change back
// after which the NodeLink stayed away.
func (r *remoteSettings) run(ctx context.Context) {
	for {
		next := r.tick(ctx)
		due := time.NewTimer(time.Until(next))
		if next.IsZero() {
			due.Stop()
		}
		select {
		case <-ctx.Done():
		case <-due.C:
		case <-r.wake:
		}
		due.Stop()
		if ctx.Err() != nil {
			return
		}
	}
}

// everyDiskCheck runs round every disk check interval; a changed interval
// starts at once.
func (r *remoteSettings) everyDiskCheck(ctx context.Context, round func()) {
	ticker := time.NewTicker(r.config().DiskCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.interval:
			ticker.Reset(r.config().DiskCheckInterval)
		case <-ticker.C:
			round()
		}
	}
}

// tick does what is due and returns when the next thing is; zero is never.
func (r *remoteSettings) tick(ctx context.Context) (next time.Time) {
	r.mu.Lock()
	defer func() {
		hello := r.helloDue && r.linkUp
		r.helloDue = r.helloDue && !hello
		r.mu.Unlock()
		if hello {
			r.hello()
		}
	}()
	now := time.Now()
	if r.state.Previous != nil && !now.Before(r.deadline) {
		if r.linkUp {
			r.confirm()
		} else {
			r.rollBack(ctx)
		}
	}
	earliest := func(t time.Time) {
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	for _, s := range []*service{r.data, r.sftp} {
		for len(s.previous) > 0 && !now.Before(s.previous[0].closeAt) {
			s.closeOldest()
			r.publishPorts()
		}
		if len(s.previous) > 0 {
			earliest(s.previous[0].closeAt)
		}
	}
	if r.state.Previous != nil {
		earliest(r.deadline)
	}
	return next
}

// rollBack puts the previous block in force again. Its addresses are still open
// unless the daemon restarted since, and the new ones close at once.
func (r *remoteSettings) rollBack(ctx context.Context) {
	state := r.state
	previous, from := *state.Previous, state.Applied
	state.Previous = nil
	next := withRemote(r.local, previous)
	moves, field, err := r.bind(ctx, next)
	if err != nil {
		r.logger.Error("the panel is not reachable since the last change of the daemon settings, but the previous listeners cannot be opened; keeping the change", "field", field, "error", err.Error())
	} else {
		state.Applied, state.RolledBack = previous, &from
		state.Status, state.Refused = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_ROLLED_BACK, nil
	}
	if err := r.save(state); err != nil {
		r.logger.Warn("daemon settings not stored", "error", err.Error())
		r.state = state
	}
	if state.RolledBack == nil {
		return
	}
	r.commit(moves, time.Time{})
	r.current = previous
	r.use(next)
	r.logger.Error("the panel was not reachable for 5 minutes after a change of the daemon settings; the previous values are in force again", "settings_revision", state.Revision, "changed", from.Changed(previous))
}

// close ends both listeners.
func (r *remoteSettings) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data.close()
	r.sftp.close()
}
