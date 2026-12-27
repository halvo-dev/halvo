package server

import (
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/backoff"
)

// TASK-0557, ServerSpec.autostart: after a restart of the host the daemon
// starts the servers again that were starting or running before. That is no
// crash: nothing is recorded, and the crash policy and its lock do not apply.
//
// The start cannot run at once. The network guard refuses every start until
// the panel's settings arrived, and the stored spec may be older than a
// suspension or an autostart = false set while the host was down. So the
// server record keeps a mark (StartAfterBoot) until the guard accepts starts
// and the current spec is here, however long the panel takes.
//
// The mark is set only when the host restarted, and stays while any start is
// open. It ends when the server's process runs, when the daemon accepts a stop,
// a kill, an install or a deletion (in the same write), or when the daemon's
// own start is refused for good.
const (
	// bootStartPrefix names the daemon's own start after a host restart.
	bootStartPrefix = "internal-start:boot:"
	// BootStartInterval spreads these starts: one server at a time begins.
	BootStartInterval = 3 * time.Second
	// bootStartRetry is the wait before the guard or the panel is asked again.
	// It doubles up to bootRetryMax while the panel refuses the spec, and while
	// starts fail on the network behind an open guard.
	bootStartRetry = time.Second
	bootRetryMax   = 5 * time.Minute
	// bootNotFound ends the wait for a server that the panel does not know. It
	// is long, because the panel also answers that when its database fails.
	bootNotFound = time.Hour

	// kernelBootID changes with every boot of the host and only then.
	kernelBootID = "/proc/sys/kernel/random/boot_id"
)

// bootWait is a server's wait for its start after a host restart.
type bootWait struct {
	at      time.Time     // the next look; zero is now
	slot    time.Time     // its place in the row of starts; zero is none yet
	retry   time.Duration // the last wait after a refusal
	refused connect.Code  // the refusal in the log
	missing time.Time     // the first "not found" without another answer since
}

var bootIDPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// readBootID returns the host's boot ID, or "" when it cannot be known: then
// every daemon start counts as one on the same boot.
func readBootID(path string) (string, error) {
	b, err := os.ReadFile(path) //nolint:gosec // a fixed kernel file, another one only in tests
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil // not Linux
	}
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(b))
	if !bootIDPattern.MatchString(id) {
		return "", errors.New("server: the kernel's boot ID is not a UUID")
	}
	return id, nil
}

// isBootStart reports the daemon's own start after a host restart.
func isBootStart(c *store.Command) bool { return strings.HasPrefix(c.ID, bootStartPrefix) }

// hostRestarted reports whether the host restarted since the record was
// written.
func (a *actor) hostRestarted() bool {
	last, current := a.record.BootID, a.manager.bootID
	return last != "" && current != "" && last != current
}

// keptDown reports an open command that keeps the server down.
func (a *actor) keptDown() bool {
	return slices.ContainsFunc(a.pending, func(c *store.Command) bool {
		return c.Phase != "done" && store.EndsBootStart(c.Action)
	})
}

// upBeforeBoot reports, from the record and the journal of the last boot, a
// server that was up or about to be, and that nothing was stopping.
func (a *actor) upBeforeBoot() bool {
	if a.keptDown() {
		return false
	}
	return a.record.State == daemonv1.ServerState_SERVER_STATE_STARTING || a.record.State == daemonv1.ServerState_SERVER_STATE_RUNNING ||
		len(a.open("start")) > 0 || len(a.open("restart")) > 0
}

// bootSlot returns the time at which the next server may start after a host
// restart.
func (m *Manager) bootSlot(now time.Time) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	slot := now
	if m.nextBootStart.After(now) {
		slot = m.nextBootStart
	}
	m.nextBootStart = slot.Add(BootStartInterval)
	return slot
}

// bootStart starts a server marked with StartAfterBoot, or decides when to
// look again.
func (a *actor) bootStart() error {
	now := time.Now()
	if len(a.open("start")) > 0 || len(a.open("restart")) > 0 {
		// It may still fail; then this one follows.
		a.waitBootStart(bootStartRetry)
		return nil
	}
	if a.record.State != daemonv1.ServerState_SERVER_STATE_OFFLINE {
		return a.dropBootStart("")
	}
	if a.guardClosed() {
		// Not verified yet, or the panel has not been reached since the boot.
		a.boot.retry = 0
		a.waitBootStart(bootStartRetry)
		return nil
	}
	if a.boot.slot.IsZero() {
		if a.boot.slot = a.manager.bootSlot(now); a.boot.slot.After(now) {
			a.boot.at = a.boot.slot
			return nil
		}
	}
	if err := a.pullSpec(a.spec.GetGeneration()); err != nil {
		return a.bootSpecFailed(err)
	}
	a.boot.missing = time.Time{}
	if a.spec.Autostart != nil && !a.spec.GetAutostart() {
		return a.dropBootStart("")
	}
	code, err := a.internalStartRefusal()
	if err != nil {
		return err
	}
	if code != "" {
		return a.dropBootStart(code)
	}
	c := a.internalStart(bootStartPrefix, time.Now(), 0)
	if err = a.commit([]*store.Command{c}, nil); err != nil {
		return err
	}
	a.pending = append(a.pending, c)
	a.waitBootStart(bootStartRetry)
	return a.start(c, false)
}

// waitBootStart looks again after d, with a new place in the row.
func (a *actor) waitBootStart(d time.Duration) {
	a.boot.slot, a.boot.at = time.Time{}, time.Now().Add(d)
}

// slowBootStart looks again after a wait that doubles every time.
func (a *actor) slowBootStart() {
	a.boot.retry = backoff.Grow(a.boot.retry, bootStartRetry, bootRetryMax)
	a.waitBootStart(a.boot.retry)
}

// bootSpecFailed decides what a failed GetSpec means. A refusal of the panel
// can end (an admin updates the node, the panel's database is back), so the
// server keeps waiting, but asks slowly. Every other failure of the call means
// that the panel is not reachable.
func (a *actor) bootSpecFailed(err error) error {
	refusal := connect.CodeOf(err)
	switch refusal {
	case connect.CodeNotFound, connect.CodeFailedPrecondition, connect.CodePermissionDenied:
	default:
		if code := runtime.Code(err); code != "runtime_failed" {
			return a.dropBootStart(code) // the daemon itself refuses this spec
		}
		a.boot.retry, a.boot.missing = 0, time.Time{}
		a.waitBootStart(bootStartRetry)
		return nil
	}
	now := time.Now()
	switch {
	case refusal != connect.CodeNotFound:
		a.boot.missing = time.Time{}
	case a.boot.missing.IsZero():
		a.boot.missing = now
	case now.Sub(a.boot.missing) >= bootNotFound:
		return a.dropBootStart("not_found")
	}
	if a.boot.refused != refusal {
		a.boot.refused = refusal
		a.manager.options.Logger.Warn("server waits after the host restart: the panel refuses its settings", "server_id", a.record.ID, "reason", refusal.String(), "error", err.Error())
	}
	a.slowBootStart()
	return nil
}

// guardClosed reports a network guard that refuses every start.
func (a *actor) guardClosed() bool {
	n := a.manager.options.Egg.Network
	return n != nil && n.Require() != nil
}

// bootStartEnded settles the mark when the daemon's own start ends; the caller
// commits it. A guard that closed meanwhile means "wait again", and so does a
// start that a daemon restart canceled. A stop or a kill cleared the mark
// before it canceled the start.
func (a *actor) bootStartEnded(code string) {
	switch {
	case code == "" || code == "start_canceled":
	case code == "network_unavailable" && a.record.StartAfterBoot:
		a.slowBootStart()
	default:
		a.logBootStart(code)
		a.record.StartAfterBoot = false
	}
}

// dropBootStart leaves the server as it is. A code is the refusal that the
// operator can find in the log.
func (a *actor) dropBootStart(code string) error {
	if code != "" {
		a.logBootStart(code)
	}
	a.record.StartAfterBoot = false
	return a.commit(nil, nil)
}

func (a *actor) logBootStart(code string) {
	a.manager.options.Logger.Warn("server not started after the host restart", "server_id", a.record.ID, "error_code", code)
}
