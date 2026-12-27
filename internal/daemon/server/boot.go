package server

import (
	"errors"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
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
const (
	// bootStartPrefix names the daemon's own start after a host restart.
	bootStartPrefix = "internal-start:boot:"
	// BootStartInterval spreads these starts: one server at a time begins.
	BootStartInterval = 3 * time.Second
	// bootStartRetry is the wait before the guard or the panel is asked again.
	bootStartRetry = time.Second

	// kernelBootID changes with every boot of the host and only then.
	kernelBootID = "/proc/sys/kernel/random/boot_id"
)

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

// upBeforeBoot reports, from the record and the journal of the last boot, a
// server that was up or about to be, and that nothing was stopping.
func (a *actor) upBeforeBoot() bool {
	up := a.record.State == daemonv1.ServerState_SERVER_STATE_STARTING || a.record.State == daemonv1.ServerState_SERVER_STATE_RUNNING
	for _, c := range a.pending {
		if c.Phase == "done" {
			continue
		}
		switch c.Action {
		case "stop", "kill", "delete":
			return false
		case "start", "restart":
			up = true
		}
	}
	return up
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
// look again. The mark goes once the server is up or a stop is open.
func (a *actor) bootStart() error {
	if a.record.State != daemonv1.ServerState_SERVER_STATE_OFFLINE || len(a.open("stop")) > 0 {
		return a.dropBootStart("")
	}
	now := time.Now()
	if len(a.open("start")) > 0 || a.guardClosed() {
		// A start from before the restart is open and may still fail, the
		// guard is not verified yet, or the panel has not been reached.
		a.bootSlot, a.bootStartAt = time.Time{}, now.Add(bootStartRetry)
		return nil
	}
	if a.bootSlot.IsZero() {
		if a.bootSlot = a.manager.bootSlot(now); a.bootSlot.After(now) {
			a.bootStartAt = a.bootSlot
			return nil
		}
	}
	if err := a.pullSpec(a.spec.GetGeneration()); err != nil {
		if code := runtime.Code(err); code != "runtime_failed" {
			return a.dropBootStart(code)
		}
		a.bootSlot, a.bootStartAt = time.Time{}, time.Now().Add(bootStartRetry)
		return nil
	}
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
	a.record.StartAfterBoot = false
	if err = a.commit([]*store.Command{c}, nil); err != nil {
		return err
	}
	a.pending = append(a.pending, c)
	return a.start(c, false)
}

// guardClosed reports a network guard that refuses every start.
func (a *actor) guardClosed() bool {
	n := a.manager.options.Egg.Network
	return n != nil && n.Require() != nil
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

// retryBootStart puts the mark back for a start that a daemon restart
// interrupted before its container existed: the guard refuses it now, too.
func (a *actor) retryBootStart(c *store.Command) error {
	a.record.StartAfterBoot = true
	a.bootSlot, a.bootStartAt = time.Time{}, time.Time{}
	return a.failStart(c, "start_canceled")
}
