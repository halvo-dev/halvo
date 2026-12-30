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

// ErrUnanswered is a request to Docker that says nothing about its effect: it
// ended at its time limit, or an earlier one for the container is not done.
// Docker may have done what was asked, or may still do it.
//
// Only the runtime knows which request has ended, so it marks the error there.
// Any other time limit is no such error, although it is a DeadlineExceeded as
// well: work of the daemon itself that did not get done has failed.
var ErrUnanswered = errors.New("docker has not answered yet")

// Unanswered reports an error that ErrUnanswered describes.
func Unanswered(err error) bool { return errors.Is(err, ErrUnanswered) }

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
	// HostNetwork is set for a container in the host's network namespace
	// (SPEC-0017 D3), CgroupParent is the slice it was created in ("" for
	// Docker's own).
	HostNetwork  bool
	CgroupParent string
	// IOWeight is the BlkioWeight Docker kept for the container (0 when
	// none was asked for or Docker discarded it; SPEC-0014 D49).
	IOWeight uint32
	// Mounts are the bind mounts it was created with. Source is "" where a
	// rootless Docker names a path that halvod did not prepare.
	Mounts []Mount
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
	// ImageID is the image in which the targets of Mounts were looked up
	// (ImageView.ID). The runtime refuses to create the container from another
	// one. "" without mounts.
	ImageID string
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
	// daemon's staging point, Target the place in the container, with no
	// symlink of the image on the way; it passed mounttarget.Valid. Bound
	// non-recursively.
	Mounts []Mount
	// Timezone is the server's own TZ, a name KnownZone accepted; "" is the
	// zone of the node.
	Timezone string
	// NetworkContainer is the verified sandbox the container of a server in
	// network mode MACVLAN or CUSTOM joins (NetworkMode container:<id>,
	// SPEC-0013 D4, D22; SPEC-0017 D4); it excludes Network and Ports.
	NetworkContainer string
	// Host puts the container into the host's network namespace, behind a
	// verified guard (SPEC-0017 D3); it excludes Network, Ports and
	// NetworkContainer. Without it, the container of a server in network mode
	// HOST has no network.
	Host *HostNetwork
	// IOWeight is Docker's BlkioWeight (cgroup v2 io.bfq.weight or
	// io.weight), 10–1000; 0 applies none (SPEC-0014 D23, D49: only when the
	// node's data device supports it).
	IOWeight uint32
}

// HostNetwork is what the guard of a server in network mode HOST hands to its
// container (SPEC-0017 D3). Docker does not combine the host's network with a
// user namespace, so the process has the host IDs itself.
type HostNetwork struct {
	// Slice is the systemd slice the rules of the guard match, always
	// HostSlice of the server.
	Slice string
	// UID and GID are the host IDs of the container user, as with a user
	// namespace: the owner of the server's files stays the same.
	UID, GID int
	// Resolver is the host path of the resolv.conf, Passwd and Group those of
	// the account files with UID and GID; all are mounted read-only.
	Resolver, Passwd, Group string
}

// HostSlice is the systemd slice of a server in network mode HOST. The ID is a
// valid server ID and holds no "-", which would nest the slice deeper.
func HostSlice(serverID string) string { return "halvo-host-" + serverID + ".slice" }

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

// ImageFiles is the runtime part that looks at the files of an image. The
// target of an admin mount is a path in the container, and the image may have
// a symlink on the way to it, which the runtime of Docker follows (SPEC-0017
// D6).
type ImageFiles interface {
	// OpenImage opens the image ref for a start of the server. Nothing of the
	// image runs, and no file of the server is touched. The caller closes the
	// view.
	OpenImage(ctx context.Context, serverID, command, ref string) (ImageView, error)
	// LookAhead looks at the image ref for the creation of a container of it,
	// which needs to know where the volume paths of the image lead. Without it
	// the creation looks itself.
	LookAhead(ctx context.Context, serverID, command, ref string) error
}

// ImageView is a look at the files that a container of one image starts with,
// before anything is mounted.
type ImageView interface {
	// ID is the ID of the image, for Launch.ImageID.
	ID() string
	// Lstat returns the entry at an absolute path whose parents are no
	// symlinks. The error is fs.ErrNotExist for a path without an entry and
	// ErrImagePath for one that cannot be looked up, such as a symlink that
	// leads to itself. Every other error says that the view is of no use.
	Lstat(ctx context.Context, path string) (ImageEntry, error)
	Close(ctx context.Context)
}

// ImageEntry is a file of an image.
type ImageEntry struct {
	Dir bool
	// Link is the target of a symlink as the image has it: absolute, or
	// relative to the directory of the symlink, and maybe another symlink. ""
	// for every other entry.
	Link string
}

// RoleLook is the label halvo.role of a container through which OpenImage looks
// at an image. It never runs.
const RoleLook = "look"

// ErrImagePath: this path of an image cannot be looked up; others can.
var ErrImagePath = errors.New("path of the image cannot be looked up")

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
	// CreateTask creates the container or returns the existing one's ID. The
	// error is ErrUnanswered while Docker still works on an earlier call.
	CreateTask(context.Context, TaskRequest) (string, error)
	// InspectTask returns nil when no container has the name.
	InspectTask(context.Context, string) (*TaskState, error)
	// StartTask starts the container. Only an error that is ErrUnanswered leaves
	// open whether it runs. After any other one the container has to go, also if
	// it is still there.
	StartTask(context.Context, string) error
	// SealTask does for a container that Docker started without an answer what
	// StartTask does after a start: it takes the container's cgroup. Its error
	// means what every other error of StartTask means.
	SealTask(context.Context, string) error
	KillTask(context.Context, string) error
	RemoveTask(context.Context, string) error
	// TaskOutput returns the container's stdout and stderr since it started,
	// following until it exits when follow is set.
	TaskOutput(context.Context, string, bool) (io.ReadCloser, error)
	WaitTask(context.Context, string) (int32, error)
	// ListTasks lists every installer and fixup container, and every container
	// with the role RoleLook.
	ListTasks(context.Context) ([]TaskState, error)
}
