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
	"github.com/halvo/halvo/internal/shared/backoff"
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
	// retryFirst and retryMost bound the wait before the daemon tries again
	// what failed.
	retryFirst = time.Second
	retryMost  = time.Minute
)

// refusedSetting is a setting the node did not apply.
type refusedSetting struct {
	Field string `json:"field"`
	Code  string `json:"code"`
}

// remoteState is what the daemon remembers of the panel's block.
type remoteState struct {
	// Node, Epoch and Key, the fingerprint of the node's key, are the
	// enrollment the block belongs to (S-04). An older halvod knows no Key.
	Node  string `json:"node"`
	Epoch uint64 `json:"epoch"`
	Key   string `json:"key,omitempty"`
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
	// Failed are the listeners of Applied that could not be opened. The daemon
	// runs without them and tries again.
	Failed []refusedSetting `json:"failed,omitempty"`
	// Waiting is set after a damaged file, until the panel sends its settings.
	// Which listeners the admin chose is unknown until then, so those the panel
	// may set stay closed.
	Waiting bool `json:"waiting,omitempty"`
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
	// contract is the NodeLink version of the session with the panel, "" while
	// there is none.
	contract func() string
	host     remoteHost
	logger   *slog.Logger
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

	mu                     sync.Mutex
	state                  remoteState // Applied is the block in force
	unsaved                bool        // state is not on the disk yet
	data, sftp             *service
	linkUp                 bool
	helloDue               bool
	announced              bool      // a Hello was made after the last change
	deadline               time.Time // for the return of the NodeLink
	listenAgain, saveAgain retry
}

// retry is when to try again what failed.
type retry struct {
	*backoff.Backoff
	at time.Time
}

func newRetry() retry { return retry{Backoff: backoff.New(retryFirst, retryMost)} }

func (r *retry) failed() { r.at = time.Now().Add(r.Next()) }

// newRemoteSettings loads the block that was in force before the restart.
func newRemoteSettings(c config.Config, contract, node string, enrollment store.Enrollment, logger *slog.Logger) *remoteSettings {
	listen := new(net.ListenConfig).Listen
	r := &remoteSettings{local: c, locked: lockedDaemonSettings(c), enabled: speaksDaemonSettings(contract), contract: func() string { return contract }, logger: logger,
		onChange: func(liveSettings) {}, report: func() {}, hello: func() {},
		interval: make(chan struct{}, 1), wake: make(chan struct{}, 1), lost: make(chan error, 1), listenAgain: newRetry(), saveAgain: newRetry(),
		state: remoteState{Node: node, Epoch: enrollment.Epoch, Key: enrollment.Fingerprint()}, data: newService(daemonsettings.Listen, listen), sftp: newService(daemonsettings.SFTPListen, listen)}
	if r.enabled {
		stored, err := readRemoteState(c.StateDir)
		switch {
		case err != nil:
			// The panel delivers its block again with the next Hello.
			r.state.Waiting = true
			logger.Error("stored daemon settings not readable; a listener that is not set on this node stays closed until the panel sends its settings", "error", err.Error())
		case stored.Node == node && stored.Epoch == r.state.Epoch && (stored.Key == "" || stored.Key == r.state.Key):
			stored.Key = r.state.Key
			r.state = r.unlocked(stored)
		default:
			// Of another enrollment (S-04), or there is none.
			_ = os.Remove(filepath.Join(c.StateDir, remoteStateFile))
		}
	}
	r.use(withRemote(c, r.state.Applied))
	for _, l := range r.listeners(r.config().Config) {
		l.service.listener.setAddr(l.address)
	}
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
	for _, block := range []*daemonsettings.Settings{&s.Applied, s.Previous} {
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
	for _, block := range []*daemonsettings.Settings{s.Previous, s.RolledBack} {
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
	if s.TrustedProxies != nil {
		c.TrustedProxies = prefixes(*s.TrustedProxies)
	}
	if s.Edge != nil {
		c.Edge = *s.Edge
	}
	if s.ExtraOrigins != nil {
		c.ExtraOrigins = *s.ExtraOrigins
	}
	return c
}

// config returns the values in force.
func (r *remoteSettings) config() liveSettings { return *r.live.Load() }

// ownPorts are the ports of every address the daemon accepts connections on, or
// is about to.
func (r *remoteSettings) ownPorts() []uint16 { return slices.Clone(*r.ports.Load()) }

// publishPorts publishes the ports of the open sockets, of the listeners in
// force, also while one is not open, of those a rollback would bring back, and
// of next.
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
	configs := []config.Config{r.config().Config}
	if r.state.Previous != nil {
		configs = append(configs, withRemote(r.local, *r.state.Previous))
	}
	for _, c := range configs {
		next = append(next, c.Listen, c.SftpListen)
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
	r.publishPorts()
	r.onChange(*next)
}

func notify(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// open opens the listeners at the start of the daemon. A node that never got
// settings from the panel does not start without them, so that its operator
// notices at once. Later the daemon runs without an address that cannot be
// opened: the NodeLink does not need one, so the panel can still change it. It
// never opens another one instead, which more could reach than the admin chose.
func (r *remoteSettings) open(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.config()
	if r.state.Previous != nil {
		r.deadline = time.Now().Add(linkReturn)
	}
	if r.state.Revision == 0 && !r.state.Waiting {
		moves, field, err := r.bind(ctx, c.Config)
		if err != nil && field == daemonsettings.SFTPListen {
			err = fmt.Errorf("halvod: SFTP listener: %w", err)
		}
		if err != nil {
			return err
		}
		for _, m := range moves {
			m.commit(time.Time{})
		}
		r.publishPorts()
		return nil
	}
	for _, l := range r.listeners(c.Config) {
		if !r.state.Waiting || slices.Contains(r.locked, l.service.field) {
			l.service.missing = l.address
		}
	}
	r.keep(r.openMissing(ctx, r.state, nil))
	return nil
}

// serviceAddress is a service with an address for it.
type serviceAddress struct {
	service *service
	address string
}

func (r *remoteSettings) listeners(c config.Config) []serviceAddress {
	return []serviceAddress{{r.data, c.Listen}, {r.sftp, c.SftpListen}}
}

// openMissing opens the listeners in force that are not open and returns the
// state with those that failed. It logs what is not among the known failures.
func (r *remoteSettings) openMissing(ctx context.Context, state remoteState, known []refusedSetting) remoteState {
	state.Failed = nil
	for _, s := range []*service{r.data, r.sftp} {
		if s.missing == "" {
			continue
		}
		address := s.missing
		next, err := s.open(ctx, address)
		if err == nil {
			(&move{service: s, next: next}).commit(time.Time{})
			if known != nil {
				r.logger.Info("listener opened", "field", s.field, "address", address)
			}
			continue
		}
		failed := refusedSetting{Field: s.field, Code: bindCode(err)}
		if !slices.Contains(known, failed) {
			r.logger.Error("a listener cannot be opened; halvod runs without it and tries again", "field", s.field, "address", address, "error", err.Error())
		}
		state.Failed = append(state.Failed, failed)
	}
	if state.Failed == nil {
		r.listenAgain.Reset()
	} else {
		r.listenAgain.failed()
	}
	r.publishPorts()
	return state
}

func same(a, b daemonsettings.Settings) bool { return len(a.Changed(b)) == 0 }

// bind prepares both listeners of next. On an error everything is as before and
// field names the listener.
func (r *remoteSettings) bind(ctx context.Context, next config.Config) (moves []*move, field string, err error) {
	for _, l := range r.listeners(next) {
		m, err := l.service.prepare(ctx, l.address)
		if err != nil {
			return nil, l.service.field, r.undo(ctx, moves, err)
		}
		moves = append(moves, m)
	}
	return moves, "", nil
}

// undo takes prepared changes back because of err. If an address in use cannot
// be bound again, the daemon ends.
func (r *remoteSettings) undo(ctx context.Context, moves []*move, err error) error {
	for _, m := range slices.Backward(moves) {
		err = errors.Join(err, m.undo(ctx))
	}
	if errors.Is(err, errListenerLost) {
		select {
		case r.lost <- err:
		default:
		}
	}
	return err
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
// SftpInfo. A listener that is not open has the port of its setting.
func (r *remoteSettings) announce(hello *daemonv1.HelloRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.helloDue, r.announced = false, true
	c := r.config()
	if port := r.data.port(c.Listen); port != 0 && hello.System != nil {
		hello.System.ApiPort = uint32(port)
	}
	hello.Sftp = nil
	if port := r.sftp.port(c.SftpListen); port != 0 {
		hello.Sftp = link.SftpInfo(netip.AddrPortFrom(netip.IPv6Unspecified(), port), r.hostKey)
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
// of the daemon itself is an error. With anyRevision the block counts although
// its revision is lower than that of the last one. A snapshot without a block
// does not ask for the defaults, and the values in force stay: it is from an
// older panel, after a rollback, or from one whose version is not known yet. The
// link puts an empty block in when a newer panel leaves it out. Only after a
// damaged state file, with no values in force, does the older panel leave them to
// the node.
func (r *remoteSettings) apply(ctx context.Context, s *daemonv1.NodeSettings, anyRevision bool) error {
	if !r.on() {
		return nil
	}
	contract := r.contract()
	older := contract != "" && !speaksDaemonSettings(contract)
	r.mu.Lock()
	defer r.mu.Unlock()
	if s.GetDaemon() == nil && (!older || !r.state.Waiting) {
		if revision := s.GetSettingsRevision(); anyRevision && revision > 0 && revision < r.state.Revision {
			// The next block has a number of the restored panel, too.
			next := r.state
			next.Revision = revision
			return r.save(next)
		}
		return nil
	}
	if !anyRevision && s.GetSettingsRevision() < r.state.Revision {
		return nil // an earlier change that arrives late
	}
	want := daemonsettings.FromProto(s.GetDaemon()).Merge(daemonsettings.Settings{}, r.locked)
	unchanged := same(want, r.state.Applied)
	if unchanged && r.state.Failed != nil {
		r.keep(r.openMissing(ctx, r.state, r.state.Failed)) // for the answer
	}
	next := r.state
	if next.RolledBack != nil && !same(want, *next.RolledBack) {
		next.RolledBack = nil
	}
	switch {
	case next.Waiting:
		return r.change(ctx, want, next, s)
	case next.RolledBack != nil:
		next.Status, next.Refused = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_ROLLED_BACK, nil
	case unchanged:
		next.Status, next.Refused = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED, nil
	case next.Status == daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_REJECTED && next.Revision == s.GetSettingsRevision():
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
	if state.Waiting && len(refused) == 0 {
		r.adopt(ctx, want, next, state)
		return nil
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
	before := r.state.Applied
	state.Status, state.Refused, state.Applied = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED, nil, want
	state.Failed = stillFailed(state.Failed, moves)
	// Of several changes without the NodeLink in between, all are taken back.
	if state.Previous == nil {
		state.Previous = &before
	} else if same(want, *state.Previous) {
		state.Previous = nil
	}
	if err := r.save(state); err != nil {
		err = r.undo(ctx, moves, err)
		r.publishPorts()
		return err
	}
	r.commit(moves, time.Now().Add(listenerOverlap))
	r.deadline = time.Now().Add(linkReturn)
	// Only a Hello made with the change in force can confirm it.
	r.announced, r.helloDue = false, r.helloDue || state.Previous != nil
	r.use(next)
	r.logger.Info("daemon settings of the panel applied", "settings_revision", state.Revision, "changed", want.Changed(before))
	notify(r.wake)
	return nil
}

// adopt starts with the settings the panel sent after a damaged state file.
// There are no previous ones to go back to.
func (r *remoteSettings) adopt(ctx context.Context, want daemonsettings.Settings, next config.Config, state remoteState) {
	state.Waiting, state.Applied = false, want
	state.Status, state.Refused = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED, nil
	for _, l := range r.listeners(next) {
		if l.service.current == nil {
			l.service.missing = l.address
		}
	}
	state = r.openMissing(ctx, state, state.Failed)
	r.keep(state)
	r.announced, r.helloDue = false, true
	r.use(next)
	r.logger.Info("daemon settings of the panel applied after a damaged state file", "settings_revision", state.Revision)
	notify(r.wake)
}

// stillFailed leaves the listeners that moved out of failed.
func stillFailed(failed []refusedSetting, moves []*move) []refusedSetting {
	var left []refusedSetting
	for _, f := range failed {
		if !slices.ContainsFunc(moves, func(m *move) bool { return m != nil && m.service.field == f.Field }) {
			left = append(left, f)
		}
	}
	return left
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
		// After a damaged state file the daemon waits for the address, as at a
		// start.
		if !has && !r.state.Waiting {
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
	changed := !reflect.DeepEqual(next, r.state)
	if !changed && !r.unsaved {
		return nil
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := persistStateFile(r.local.StateDir, remoteStateFile, string(raw)); err != nil {
		return fmt.Errorf("halvod: daemon settings: %w", err)
	}
	r.state, r.unsaved = next, false
	r.saveAgain.Reset()
	if changed {
		r.report()
	}
	return nil
}

// keep is save for what has happened already: a state that cannot be stored
// counts as well, and the daemon tries again to store it.
func (r *remoteSettings) keep(next remoteState) {
	if reflect.DeepEqual(next, r.state) {
		return
	}
	if err := r.save(next); err != nil {
		r.logger.Warn("daemon settings not stored; trying again", "error", err.Error())
		r.state, r.unsaved = next, true
		r.saveAgain.failed()
		r.report()
		notify(r.wake)
	}
}

// on reports whether the daemon processes NodeSettings.daemon.
func (r *remoteSettings) on() bool { return r != nil && r.enabled }

// linked reports whether the panel of the session knows NodeSettings.daemon too.
func (r *remoteSettings) linked() bool { return r.on() && speaksDaemonSettings(r.contract()) }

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
	if s.Status == daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_ROLLED_BACK {
		s.Failed = nil // the contract has only fields outside the block here
	}
	o := &daemonv1.NodeSettingsOutcome{SettingsRevision: s.Revision, Status: s.Status}
	for _, f := range slices.Concat(s.Refused, s.Failed, s.Outside) {
		if len(o.RejectedFields) < maxRejectedFields && !slices.ContainsFunc(o.RejectedFields, func(r *daemonv1.RejectedNodeSetting) bool { return r.GetField() == f.Field }) {
			o.RejectedFields = append(o.RejectedFields, &daemonv1.RejectedNodeSetting{Field: f.Field, Code: f.Code})
		}
	}
	if o.Status == daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED && len(o.RejectedFields) > 0 {
		o.Status = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_REJECTED
	}
	return o
}

// maxRejectedFields bounds the refused fields of an answer (node_link.proto).
const maxRejectedFields = 32

// connected is called when a NodeLink session stands. The panel is reachable
// with the values in force if they already were when the Hello of the session was
// made; a change that came with the answer to it waits for the next one.
func (r *remoteSettings) connected() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.linkUp = true
	if r.announced && r.state.Previous != nil {
		next := r.state
		next.Previous = nil
		r.keep(next)
		r.publishPorts()
	}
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

// run closes previous addresses when their time is over, takes a change back
// after which the NodeLink stayed away and tries again what failed.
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
		r.rollBack(ctx)
	}
	if r.state.Failed != nil && !now.Before(r.listenAgain.at) {
		r.keep(r.openMissing(ctx, r.state, r.state.Failed))
	}
	if r.unsaved && !now.Before(r.saveAgain.at) && r.save(r.state) != nil {
		r.saveAgain.failed()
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
	if r.state.Failed != nil {
		earliest(r.listenAgain.at)
	}
	if r.unsaved {
		earliest(r.saveAgain.at)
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
		r.keep(state)
		r.publishPorts()
		return
	}
	state.Applied, state.RolledBack = previous, &from
	state.Status, state.Refused = daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_ROLLED_BACK, nil
	state.Failed = stillFailed(state.Failed, moves)
	r.keep(state)
	r.commit(moves, time.Time{})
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
