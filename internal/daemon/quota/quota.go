// Package quota owns project allocation and quota provisioning for server data.
package quota

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/daemon/idmap"
)

type Mode int

const (
	ModeProjectQuota Mode = iota
	ModeProjectQuotaWithoutUserns
	ModeMeasured
)
const Unlimited int64 = -1

// ProbeServerID prefixes reserved Store keys, never tenant/server IDs. The
// random suffix is also the durable private probe directory name, so cleanup
// can resume after any crash. No server foreign key applies.
const ProbeServerID = ".halvo-quota-probe"

func newProbeKey() string { return ProbeServerID + "-" + rand.Text() }
func validProbeKey(key string) bool {
	if !strings.HasPrefix(key, ProbeServerID+"-") || len(key) != len(ProbeServerID)+1+26 {
		return false
	}
	for _, ch := range key[len(ProbeServerID)+1:] {
		if (ch < 'A' || ch > 'Z') && (ch < '2' || ch > '7') {
			return false
		}
	}
	return true
}

// Store implementations must support concurrent reads and durable inserts.
type Store interface {
	Project(context.Context, string) (uint32, bool, error)
	Insert(context.Context, string, uint32) error
	Projects(context.Context) (map[string]uint32, error)
	// DeleteProject removes a server's project row (Deprovision).
	DeleteProject(context.Context, string) error
}
type Config struct {
	// BackupRepositories restricts this manager to brp_ roots rather than
	// srv_ roots. Repository directories are owned by the daemon (root).
	BackupRepositories bool
	ServersDir         string
	FirstID, LastID    uint32
	ProjidPath         string
	Owner              idmap.IDs
	UsernsRemap        bool
	Store              Store
	Hook               func(step string) error
	// MinFreeBytes is the host reserve for XFS ENOSPC classification (D86).
	// Zero selects the node default of 1 GiB.
	MinFreeBytes int64
	// DockerPID is set when halvod runs in its Docker image (SPEC-0017 D14): a
	// process of dockerd's mount namespace. ServersDir must be a mount shared
	// with it, and a data directory counts as mounted only if Docker, which
	// binds it into the servers, sees the mount with its flags, too.
	DockerPID int
	// probeTimeout replaces ProbeTimeout in tests; zero selects ProbeTimeout.
	probeTimeout time.Duration
}

// ProbeTimeout bounds each enforcement probe write: the XFS control write and
// the 1 MiB-limited write get one bound each. The writer syncs every 4 KiB, so
// a busy disk slows it (TASK-0274); a probe that exceeds the bound falls back
// to measured mode, and the panel shows that state (TASK-0330, S-16 6.15).
const ProbeTimeout = 30 * time.Second

// ErrProbeTimeout is a probe write that its own bound ended, not the caller.
var ErrProbeTimeout = errors.New("quota probe write timed out")

func (c Config) probeBound() time.Duration {
	if c.probeTimeout > 0 {
		return c.probeTimeout
	}
	return ProbeTimeout
}

// probeBoundError names the cause when the probe's bound expired while the
// caller's context was still live, so the fallback warning says "timed out"
// instead of the killed writer's exit status. A writer that exited by itself
// (codes 2 to 4) right at the deadline keeps its own error; only a writer
// ended by a signal, or a failure without an exit status, is the timeout.
func probeBoundError(parent, bounded context.Context, bound time.Duration, err error) error {
	if err == nil || parent.Err() != nil || !errors.Is(bounded.Err(), context.DeadlineExceeded) {
		return err
	}
	if exited, ok := errors.AsType[*exec.ExitError](err); ok && exited.Exited() {
		return err
	}
	return fmt.Errorf("probe write exceeded the %v bound (slow or busy data disk): %w", bound, ErrProbeTimeout)
}

type Status struct {
	OK         bool
	Deviations []string
}
type Report struct {
	Mode       Mode
	Filesystem string
	Device     uint64
	ProbeError string
}

var (
	ErrNoProject       = errors.New("quota project missing")
	ErrForeignProject  = errors.New("foreign quota project")
	ErrUsageAboveLimit = errors.New("disk usage above limit")
	ErrProbeIDConflict = errors.New("probe project ID in use; change --project-id-range")
	ErrRepairLimit     = errors.New("quota repair budget exceeded")
	ErrUnsupported     = errors.New("project quotas unsupported")
	ErrInvalidConfig   = errors.New("invalid project quota configuration")
	ErrInvalidArgument = errors.New("invalid project quota argument")
	ErrNoID            = errors.New("project ID range exhausted")
	// ErrNotEmpty refuses Deprovision of a root that still has entries
	// (SPEC-0005 D69: only after fs.Purge reported contents-done).
	ErrNotEmpty = errors.New("data directory not empty")
	// ErrReleasePending is a Deprovision whose directory is gone while the
	// kernel still charges the project ID; it is retried until the row is
	// freed (no quota release is reported before that).
	ErrReleasePending = errors.New("quota project still charged; release pending")
)

// readProjid never accepts a truncated file or a malformed non-comment line:
// skipping either could allocate an operator's existing project ID (D2, S-07).
func readProjid(r io.Reader) (map[uint32]bool, error) {
	limited := &io.LimitedReader{R: r, N: (1 << 20) + 1}
	s := bufio.NewScanner(limited)
	s.Buffer(make([]byte, 4096), (1<<20)+1)
	ids := make(map[uint32]bool)
	lines := 0
	for s.Scan() {
		lines++
		if lines > 10000 || limited.N == 0 {
			return nil, ErrInvalidConfig
		}
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || name == "" || strings.ContainsAny(name, " \t\r\n\x00") || strings.Contains(value, ":") {
			return nil, ErrInvalidConfig
		}
		id, err := strconv.ParseUint(value, 10, 32)
		if err != nil || id == 0 {
			return nil, ErrInvalidConfig
		}
		ids[uint32(id)] = true
	}
	if s.Err() != nil || limited.N == 0 {
		return nil, ErrInvalidConfig
	}
	return ids, nil
}
