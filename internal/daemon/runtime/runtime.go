// Package runtime defines the container boundary without exposing Docker types.
package runtime

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// Failure carries only a catalog code across the runtime boundary.
type Failure string

func (e Failure) Error() string { return string(e) }

// Code hides implementation errors from the control and data paths.
func Code(err error) string {
	var failure Failure
	if errors.As(err, &failure) {
		return string(failure)
	}
	var coded interface{ Code() string }
	if errors.As(err, &coded) {
		return coded.Code()
	}
	return "runtime_failed"
}

// Container is an observed immutable container identity and current process state.
type Container struct {
	ID                string
	ServerID          string
	Generation        uint64
	Running           bool
	StartedAt         time.Time
	ObservationFailed bool
	ExitCode          int32
	// Pid is the init process of a running container (0 otherwise); the
	// cgroup is resolved from /proc/<pid>/cgroup (SPEC-0004 § 7.2).
	Pid int
	// OOMKilled is Docker's OOM flag of the last exit (D19; it covers an OOM
	// while the daemon was down).
	OOMKilled bool
	// Dedicated is the halvo.cpu_mode=dedicated label (§ 8).
	Dedicated bool
	// Cpuset is the container's CpusetCpus ("" = all).
	Cpuset string
	// NetworkContainer is the container whose network namespace this one
	// joined (NetworkMode container:<id>, SPEC-0013 D22); "" otherwise.
	NetworkContainer string
	// LogBytes is what the container may use for its log with the limits it was
	// created with; 0 is unknown.
	LogBytes uint64
	// IOWeight is the BlkioWeight Docker kept for the container (0 when
	// none was asked for or Docker discarded it; SPEC-0014 D49).
	IOWeight uint32
}

// Attachment is acquired before Start; output and stdin are independent streams.
type Attachment interface {
	io.ReadCloser
	CloseInput() error
	Input(context.Context, string) error
}

// Runtime implements idempotent effects. Find returns nil when absent.
// Logs returns output since the current start, including output during downtime.
// Signal with STOP_SIGNAL_UNSPECIFIED sends the container's own stop signal (the
// STOPSIGNAL of its image, SIGTERM without one), the first half of the runtime's
// own stop. The caller escalates to Kill, for this signal as for every other.
type Runtime interface {
	List(context.Context) ([]Container, error)
	Find(context.Context, string) (*Container, error)
	Create(context.Context, *daemonv1.ServerSpec, Launch) (*Container, error)
	Remove(context.Context, string) error
	Attach(context.Context, string) (Attachment, error)
	Start(context.Context, string) error
	Logs(context.Context, string, time.Time, time.Time) (io.ReadCloser, error)
	Signal(context.Context, string, daemonv1.StopSignal) error
	Kill(context.Context, string) error
	Wait(context.Context, string) (int32, error)
}

// Launch is what the daemon resolved for one server container: the image to
// run (after the trusted-set check and pull), the rendered argv (D34), the
// volume mountpoint and whether the container joins the Halvo bridge. The
// spec itself is validated again by the runtime before any effect.
type Launch struct {
	Command string
	Image   string
	// Argv is the rendered argv; for a spec in shell mode it holds exactly the
	// rendered startup line (SPEC-0002 D65).
	Argv []string
	// Volume is the host mountpoint mounted at /home/container; empty only
	// in tests without volumes.
	Volume string
	// Network joins the Halvo bridge; false keeps network mode none.
	Network bool
	// HeapMiB is SERVER_MEMORY, the planner heap (SPEC-0004 D18).
	HeapMiB uint32
	// Cpuset is CpusetCpus: the dedicated CPUs or the shared pool ("" = all
	// CPUs; D13, D14).
	Cpuset string
	// Dedicated marks a dedicated-core container: NanoCPUs 0 and the label
	// halvo.cpu_mode=dedicated (D14).
	Dedicated bool
	// Ports are the validated bindings of ServerSpec.ports (ValidateBindings,
	// SPEC-0005 D12), published for TCP and UDP; they require Network.
	Ports []PortBinding
	// Mounts are the staged admin mounts of SPEC-0011 (D31): Source is the
	// daemon's staging point, Target below /mnt/; bound non-recursively.
	Mounts []Mount
	// NetworkContainer is the verified macvlan sandbox the container joins
	// (NetworkMode container:<id>, SPEC-0013 D4, D22); it excludes Network
	// and Ports.
	NetworkContainer string
	// IOWeight is Docker's BlkioWeight (cgroup v2 io.bfq.weight or
	// io.weight), 10–1000; 0 applies none (SPEC-0014 D23, D49: only when the
	// node's data device supports it).
	IOWeight uint32
}

// Labeled is a container that carries the halvo.server_id label, as
// listed (SPEC-0014 D2): ServerID is the label value as found, possibly not
// a valid server ID.
type Labeled struct {
	ID, Name, ServerID string
}

// Inventory is the optional runtime part of the orphan report (SPEC-0014
// D2): every container with the halvo.server_id label, installer and fixup
// containers excluded. It only lists; nothing it returns is ever touched.
type Inventory interface {
	Labeled(context.Context) ([]Labeled, error)
}

// Addresser is the optional runtime part of the egress SNAT (SPEC-0005
// D48): the container's current addresses on the Halvo bridge (the zero
// Addr for a family it has none in).
type Addresser interface {
	BridgeAddrs(ctx context.Context, id string) (v4, v6 netip.Addr, err error)
}

// Resources are the live-updatable container values (SPEC-0004 § 17):
// NanoCPUs (0 = no ceiling), memory and swap, and the cpuset.
type Resources struct {
	NanoCPUs    int64
	MemoryBytes int64
	MemorySwap  int64
	Cpuset      string
}

// Updater is the optional runtime part of live resource updates and pool
// narrowing (Docker container update; SPEC-0004 § 8, § 17).
type Updater interface {
	// Update applies the non-zero fields of r; Cpuset is applied when
	// SetCpuset is true (an empty cpuset means all CPUs).
	Update(ctx context.Context, id string, r Resources, setCpuset bool) error
	// Inspect returns the container's current resources.
	Resources(ctx context.Context, id string) (Resources, error)
}

// Mount is a bind mount of a task container.
type Mount struct {
	Source, Target string
	ReadOnly       bool
}

// TaskRequest is an installer or fixup container (SPEC-0002 § Container).
type TaskRequest struct {
	Name        string
	Labels      map[string]string
	Image       string
	Cmd         []string
	Env         []string
	User        string
	CapAdd      []string
	Network     bool
	Mounts      []Mount
	Tmpfs       map[string]string
	MemoryBytes uint64
	CPUPercent  uint32
	Pids        int64
	// ReadonlyRootfs is false only for an installer in package mode
	// (SPEC-0002 D68), which then has a container layer of its own.
	ReadonlyRootfs bool
	// ScratchBytes bounds that layer in the kernel (D69); 0 leaves it to the
	// daemon, which measures it.
	ScratchBytes uint64
	// Cpuset is the shared pool at create (SPEC-0004 D62; "" = all CPUs).
	Cpuset string
}

// Docker states of a task container (§ Resume tables).
const (
	TaskCreated = "created"
	TaskRunning = "running"
	TaskExited  = "exited"
	TaskDead    = "dead"
	TaskUnknown = "unknown"
)

// TaskState is an observed task container.
type TaskState struct {
	ID       string
	Name     string
	Status   string
	ExitCode int32
	Labels   map[string]string
	// Created is the container's creation time (zero when unknown).
	Created time.Time
	// Writable is a container with a writable layer, as InspectTask found it;
	// ScratchBytes is the size Docker enforces on that layer, 0 without one.
	Writable     bool
	ScratchBytes uint64
}

// Tasks runs installer and fixup containers by deterministic name.
type Tasks interface {
	// CreateTask creates the container or returns the existing one's ID.
	CreateTask(context.Context, TaskRequest) (string, error)
	// InspectTask returns nil when no container has the name.
	InspectTask(context.Context, string) (*TaskState, error)
	StartTask(context.Context, string) error
	KillTask(context.Context, string) error
	RemoveTask(context.Context, string) error
	// TaskOutput returns the container's stdout and stderr since it started,
	// following until it exits when follow is set.
	TaskOutput(context.Context, string, bool) (io.ReadCloser, error)
	WaitTask(context.Context, string) (int32, error)
	// ListTasks lists every installer and fixup container.
	ListTasks(context.Context) ([]TaskState, error)
}
