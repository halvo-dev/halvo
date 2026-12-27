package doctor

import (
	"encoding/json"
	"strings"

	"github.com/halvo/halvo/internal/shared/units"
)

// ScratchStateFile holds what `halvod run` found out about the storage of
// container layers, for a doctor that writes nothing (SPEC-0002 D69).
const ScratchStateFile = "installer-scratch.status"

// ScratchState is the record in ScratchStateFile.
type ScratchState struct {
	// Kernel: Docker bounds the layer of a writable installer itself;
	// otherwise only the daemon does, which measures and kills it.
	Kernel bool `json:"kernel"`
	// LimitBytes is --installer-scratch.
	LimitBytes uint64 `json:"limit_bytes"`
	// Reason says why Docker's limit is none.
	Reason string `json:"reason,omitempty"`
	// Paths are the directories whose filesystems hold the layers, as far as
	// the daemon knows: it reserves the budget there and watches their space.
	Paths []string `json:"paths"`
}

// Record is the content of ScratchStateFile.
func (s ScratchState) Record() string {
	b, _ := json.Marshal(s) // plain fields always encode
	return string(b)
}

// InstallerScratch is the check for the content of ScratchStateFile, empty
// before the first start of the daemon.
func InstallerScratch(record []byte) Check {
	c := Check{ID: "installer_scratch", Status: OK}
	if len(record) == 0 {
		c.Detail = "not known before halvod runs"
		return c
	}
	var s ScratchState
	if err := json.Unmarshal(record, &s); err != nil || s.LimitBytes == 0 || s.LimitBytes > 1<<62 {
		c.Status, c.Detail, c.Fix = Warning, "the record of the running daemon is unreadable", "restart halvod.service"
		return c
	}
	limit := units.FormatBytes(int64(s.LimitBytes), units.Binary, "en")
	if s.Kernel {
		c.Detail = "limited to " + limit + " by the kernel; halvod watches what the limit does not cover (/etc/hosts, /etc/hostname, /etc/resolv.conf)"
		return c
	}
	c.Status = Warning
	c.Detail = "limited to " + limit + " by measurement: " + s.Reason + "; watched: " + strings.Join(s.Paths, ", ")
	c.Fix = "put Docker's data-root on an XFS filesystem mounted with pquota, use the overlay2 storage driver, not the containerd image store, and turn on userns-remap; " +
		"until then a package-mode installer can exceed the limit, or fill the disk, until halvod stops it: seconds while halvod runs, and as long as halvod is stopped. " +
		"If containerd keeps its data in another directory than the watched ones, set root in /etc/containerd/config.toml"
	return c
}
