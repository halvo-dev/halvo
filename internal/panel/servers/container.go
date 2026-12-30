package servers

import (
	"encoding/json"
	"slices"
	"strings"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/units"
)

// Per-server container settings (TASK-0508, TASK-0534): swap, the PID
// limit, Docker labels and /tmp. An unset one inherits the node default.

// Bounds of the container settings (ServerLimits, ServerContainerSettings).
const (
	UnlimitedSwap       = -1
	MaxSwapMiB          = 1048576
	MaxPids             = 32768
	MaxTmpfsMiB         = 4096
	MaxDockerLabels     = 32
	MaxDockerLabelKey   = 128
	MaxDockerLabelValue = 256
)

// What a v1.10 daemon applies on its own (nodelink.ForContract).
const (
	legacyPids     = 512
	legacyTmpfsMiB = 100
)

// legacyMaxMiB is the most memory and swap that a daemon below v1.13 takes.
const legacyMaxMiB = 65536

// reservedLabelPrefixes belong to Halvo, Docker and the image format.
var reservedLabelPrefixes = []string{"halvo.", "com.docker.", "io.containerd.", "org.opencontainers."}

// DockerLabel is one custom label of a game container.
type DockerLabel struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// ContainerSettings are a server's container overrides as stored; a nil
// member inherits the node default. An empty label list is kept apart from
// a missing one.
type ContainerSettings struct {
	DockerLabels []DockerLabel `json:"docker_labels,omitzero"`
	TmpfsSizeMiB *int32        `json:"tmpfs_size_mib,omitempty"`
	TmpfsExec    *bool         `json:"tmpfs_exec,omitempty"`
}

// ValidDockerLabelKey reports whether a label may be set by an admin.
func ValidDockerLabelKey(key string) bool {
	if len(key) < 1 || len(key) > MaxDockerLabelKey {
		return false
	}
	for i := range len(key) {
		c := key[i]
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !alnum && (i == 0 || c != '_' && c != '.' && c != '-') {
			return false
		}
	}
	return !slices.ContainsFunc(reservedLabelPrefixes, func(p string) bool { return strings.HasPrefix(key, p) })
}

// ValidDockerLabelValue bounds a value in bytes, as the daemon does. NUL
// cannot be stored.
func ValidDockerLabelValue(value string) bool {
	return len(value) <= MaxDockerLabelValue && !strings.ContainsRune(value, 0)
}

// equal reports whether both give the container the same settings: the order
// of the labels has no meaning, and no labels are the same as absent ones.
func (c ContainerSettings) equal(o ContainerSettings) bool {
	byKey := func(l []DockerLabel) []DockerLabel {
		return slices.SortedFunc(slices.Values(l), func(a, b DockerLabel) int { return strings.Compare(a.Key, b.Key) })
	}
	return slices.Equal(byKey(c.DockerLabels), byKey(o.DockerLabels)) &&
		eqPtr32(c.TmpfsSizeMiB, o.TmpfsSizeMiB) &&
		(c.TmpfsExec == nil) == (o.TmpfsExec == nil) && (c.TmpfsExec == nil || *c.TmpfsExec == *o.TmpfsExec)
}

func (c ContainerSettings) stored() []byte {
	b, _ := json.Marshal(c) //nolint:errchkjson // plain struct
	return b
}

func parseContainerSettings(b []byte) ContainerSettings {
	var c ContainerSettings
	if json.Unmarshal(b, &c) != nil {
		return ContainerSettings{}
	}
	return c
}

// optPids is the stored PID limit: NULL inherits the node default.
func optPids(pids int32) *int32 {
	if pids == 0 {
		return nil
	}
	return &pids
}

// addTo sets the overrides in spec (docker_labels = 30, tmpfs_size_mib = 31,
// tmpfs_exec = 32).
func (c ContainerSettings) addTo(spec *daemonv1.ServerSpec) {
	spec.DockerLabels, spec.TmpfsSizeMib, spec.TmpfsExec = nil, nil, nil
	if len(c.DockerLabels) > 0 {
		spec.DockerLabels = make(map[string]string, len(c.DockerLabels))
		for _, l := range c.DockerLabels {
			spec.DockerLabels[l.Key] = l.Value
		}
	}
	if c.TmpfsSizeMiB != nil {
		spec.TmpfsSizeMib = ptr(uint32(*c.TmpfsSizeMiB)) //nolint:gosec // 1..4096 (validated)
	}
	if c.TmpfsExec != nil {
		spec.TmpfsExec = ptr(*c.TmpfsExec)
	}
}

// limitsSupported reports whether node takes the memory and swap of l: a daemon
// below v1.13 refuses a spec or an update with more than 64 GiB of either
// (TASK-0745), so the panel never sends it one.
func limitsSupported(node infra.Node, l Limits) bool {
	return l.MemoryMiB <= legacyMaxMiB && l.SwapMiB <= legacyMaxMiB || node.SupportsDeleteFiles()
}

func requireLimitSupport(node infra.Node, l Limits) error {
	if limitsSupported(node, l) {
		return nil
	}
	return errNodeOutdated("More than " + units.Bound(legacyMaxMiB*units.MiB) + " of memory or swap requires a NodeLink " +
		infra.DeleteFilesContractVersion + " or newer Hello. Update the daemon of the node.")
}

// containerSupported reports whether node can run srv with its limits and container
// settings: a v1.10 node only knows the fixed values it always used, and
// the panel never sends it a spec or an update with others.
func containerSupported(node infra.Node, srv Server) bool {
	c := srv.Container
	return limitsSupported(node, srv.Limits) && (node.KnowsContainerSettings() ||
		srv.Limits.SwapMiB == 0 && (srv.Limits.Pids == 0 || srv.Limits.Pids == legacyPids) &&
			len(c.DockerLabels) == 0 && (c.TmpfsSizeMiB == nil || *c.TmpfsSizeMiB == legacyTmpfsMiB) &&
			(c.TmpfsExec == nil || !*c.TmpfsExec))
}

func requireContainerSupport(node infra.Node, srv Server) error {
	if err := requireLimitSupport(node, srv.Limits); err != nil {
		return err
	}
	if containerSupported(node, srv) {
		return nil
	}
	return errNodeOutdated("Swap, a PID limit, Docker labels and /tmp settings require a NodeLink v1.11 or newer Hello.")
}

func errNodeOutdated(detail string) error {
	p := problem.New(apierrors.FeatureUnavailable, detail)
	p.Reason = "node_outdated"
	return p
}
