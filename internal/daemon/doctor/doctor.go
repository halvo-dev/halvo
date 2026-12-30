// Package doctor computes the node checks of SPEC-0004 § 13 (D29). halvod
// run sends them as SystemInfo.checks and `halvod doctor` prints them; both
// call Checks with the same facts, so they cannot diverge.
package doctor

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/resources"
)

// Check statuses.
const (
	OK      = "ok"
	Warning = "warning"
	Failed  = "failed"
)

// Check is one node check with its fix text.
type Check struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
	Fix    string `json:"fix,omitempty"`
	// FirewallManager and FirewallBlockedPorts are the firewall warning's
	// manager and ports for SystemInfo.checks (TASK-0240); the printed
	// output carries them in Fix already.
	FirewallManager      string `json:"-"`
	FirewallBlockedPorts []int  `json:"-"`
}

// Facts are the observations the checks are computed from.
type Facts struct {
	// QuotaMode is project_quota, project_quota_without_userns or measured;
	// Probed is false for `halvod doctor` without --probe (the mode is then
	// derived from mount options and reported as not probed).
	QuotaMode     string
	Probed        bool
	ProbeConflict bool // the probe project ID is in use (D65)
	ProbeFailed   bool // the probe could not run (data directory unwritable)
	ProbeReason   string

	MemoryBytes uint64 // 0 = unknown

	DockerReachable bool
	// ImageDirs are the directories with images and container layers. ImageDoubt
	// says why these may be the wrong ones, empty if they are certain.
	ImageDirs  []ImageDir
	ImageDoubt string

	Userland resources.Userland
	// DockerSettings is the daemon.json of a rootless Docker; "" is
	// /etc/docker/daemon.json.
	DockerSettings string
	THP            resources.THP

	Controllers      []string // cgroup.controllers of the root cgroup
	ControllersKnown bool
	Burst            bool // cpu.max.burst available

	// Migrations maps a server to its loop-volume migration phase and,
	// when failed, its error code.
	Migrations map[string]Migration
}

// ImageDir is a directory with images or container layers. Separate: its
// filesystem is not the one of /. Unreadable: nobody can say.
type ImageDir struct {
	Path                 string
	Separate, Unreadable bool
}

// Migration is one migration's phase for the legacy_volumes check.
type Migration struct {
	Phase, ErrorCode string
}

// MinMemoryBytes is the minimum node RAM (D69).
const MinMemoryBytes = 2048 << 20

// Checks computes every check of § 13, in contract order.
func Checks(f Facts) []Check {
	return []Check{diskQuota(f), memory(f), dockerRoot(f), userland(f), thp(f), cgroup(f), legacy(f)}
}

func diskQuota(f Facts) Check {
	c := Check{ID: "disk_quota"}
	switch {
	case f.ProbeConflict:
		c.Status, c.Detail, c.Fix = Failed, "probe project ID in use", "choose another --project-id-range (D65)"
	case f.ProbeFailed:
		c.Status, c.Detail, c.Fix = Failed, "the quota probe could not run: "+f.ProbeReason, "make --servers-dir writable for root"
	case f.QuotaMode == "project_quota":
		c.Status = OK
	case f.QuotaMode == "project_quota_without_userns":
		c.Status, c.Fix = Warning, "enable Docker userns-remap (ADR-0028): halvod setup-docker --userns-remap=default on a fresh Docker"
	default:
		c.Status, c.Fix = Warning, "use a dedicated XFS data volume mounted with prjquota at --servers-dir, or run tune2fs -O project,quota on the unmounted ext4 filesystem and mount it with prjquota"
	}
	if !f.Probed && c.Status != Failed {
		c.Detail = "not probed (run halvod doctor --probe)"
	}
	return c
}

func memory(f Facts) Check {
	if f.MemoryBytes >= MinMemoryBytes {
		return Check{ID: "memory", Status: OK}
	}
	return Check{ID: "memory", Status: Failed, Detail: "node RAM below 2048 MiB (or unknown)", Fix: "run halvod on a node with at least 2048 MiB RAM"}
}

func dockerRoot(f Facts) Check {
	c := Check{ID: "docker_data_root", Status: Warning}
	if !f.DockerReachable {
		c.Status, c.Detail, c.Fix = Failed, "Docker unreachable", "start Docker and check the socket"
		return c
	}
	var shared, unreadable []string
	for _, d := range f.ImageDirs {
		switch {
		case d.Unreadable:
			unreadable = append(unreadable, d.Path)
		case !d.Separate:
			shared = append(shared, d.Path)
		}
	}
	doubt := f.ImageDoubt
	if len(f.ImageDirs) == 0 && doubt == "" {
		doubt = "no directory is known"
	}
	var details, fixes []string
	if len(shared) != 0 {
		details = append(details, "not on a filesystem of its own: "+strings.Join(shared, ", "))
		fixes = append(fixes, "put "+strings.Join(shared, " and ")+" on another filesystem than / (ADR-0040 item 3)")
	}
	if len(unreadable) != 0 {
		details = append(details, "cannot read which filesystem this is on: "+strings.Join(unreadable, ", "))
		fixes = append(fixes, "run halvod doctor as root on the host of Docker")
	}
	if doubt != "" {
		details = append(details, "it is not certain that the images are there: "+doubt)
		fixes = append(fixes, "see the check image_storage")
	}
	if len(details) == 0 {
		c.Status = OK
	}
	c.Detail, c.Fix = strings.Join(details, "; "), strings.Join(fixes, "; ")
	return c
}

func userland(f Facts) Check {
	if f.Userland == resources.UserlandDisabled {
		return Check{ID: "userland_proxy", Status: OK}
	}
	detail := "enabled"
	if f.Userland == resources.UserlandUnknown {
		detail = "unknown"
	}
	return Check{ID: "userland_proxy", Status: Warning, Detail: detail, Fix: `set "userland-proxy": false in ` + cmp.Or(f.DockerSettings, "/etc/docker/daemon.json") + ` and restart Docker`}
}

func thp(f Facts) Check {
	if f.THP == resources.THPMadvise {
		return Check{ID: "transparent_huge_pages", Status: OK}
	}
	return Check{ID: "transparent_huge_pages", Status: Warning, Fix: "echo madvise > /sys/kernel/mm/transparent_hugepage/enabled (persist it in the boot configuration)"}
}

func cgroup(f Facts) Check {
	c := Check{ID: "cgroup"}
	for _, want := range []string{"cpu", "cpuset", "memory"} {
		if !f.ControllersKnown || !slices.Contains(f.Controllers, want) {
			c.Status, c.Detail, c.Fix = Failed, "cgroup v2 controller missing: "+want, "enable the cpu, cpuset and memory controllers of cgroup v2"
			return c
		}
	}
	if !f.Burst {
		c.Status, c.Detail, c.Fix = Warning, "burst_unsupported", "use a kernel with cpu.max.burst (5.14 or newer); servers start without burst"
		return c
	}
	c.Status = OK
	return c
}

func legacy(f Facts) Check {
	c := Check{ID: "legacy_volumes", Status: OK}
	ids := make([]string, 0, len(f.Migrations))
	for id := range f.Migrations {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		m := f.Migrations[id]
		switch m.Phase {
		case "done":
		case "failed":
			fix := "see the daemon log; the loop volume is kept and the migration retries at every start"
			switch m.ErrorCode {
			case "disk_usage_above_limit":
				fix = "raise the server's disk limit; the migration retries after the update"
			case "storage_failed":
				fix = "check the image (run e2fsck on it if it needs journal recovery); the migration retries at the next start"
			}
			return Check{ID: c.ID, Status: Failed, Detail: id + ": " + m.ErrorCode, Fix: fix}
		default:
			c.Status, c.Detail = Warning, id+": "+m.Phase
		}
	}
	return c
}

// ExitCode is 0 (all ok), 1 (warnings) or 2 (any failure).
func ExitCode(checks []Check) int {
	code := 0
	for _, c := range checks {
		switch c.Status {
		case Failed:
			return 2
		case Warning:
			code = 1
		}
	}
	return code
}

var checkIDs = map[string]daemonv1.NodeCheckId{
	"disk_quota": daemonv1.NodeCheckId_NODE_CHECK_ID_DISK_QUOTA, "docker_data_root": daemonv1.NodeCheckId_NODE_CHECK_ID_DOCKER_DATA_ROOT,
	"userland_proxy": daemonv1.NodeCheckId_NODE_CHECK_ID_USERLAND_PROXY, "transparent_huge_pages": daemonv1.NodeCheckId_NODE_CHECK_ID_TRANSPARENT_HUGE_PAGES,
	"cgroup": daemonv1.NodeCheckId_NODE_CHECK_ID_CGROUP, "legacy_volumes": daemonv1.NodeCheckId_NODE_CHECK_ID_LEGACY_VOLUMES, "memory": daemonv1.NodeCheckId_NODE_CHECK_ID_MEMORY,
	// SPEC-0012 D54 (S-14): internal/daemon/advisory's check, v1.10 nodes.
	"runtime_advisories": daemonv1.NodeCheckId_NODE_CHECK_ID_RUNTIME_ADVISORIES,
	// TASK-0240 (audit J-10): the read-only firewall check, v1.10 nodes.
	"firewall": daemonv1.NodeCheckId_NODE_CHECK_ID_FIREWALL,
}

var firewallManagers = map[string]daemonv1.FirewallManager{
	"ufw": daemonv1.FirewallManager_FIREWALL_MANAGER_UFW, "firewalld": daemonv1.FirewallManager_FIREWALL_MANAGER_FIREWALLD,
}

var statuses = map[string]daemonv1.CheckStatus{OK: daemonv1.CheckStatus_CHECK_STATUS_OK, Warning: daemonv1.CheckStatus_CHECK_STATUS_WARNING, Failed: daemonv1.CheckStatus_CHECK_STATUS_FAILED}

// Proto maps the checks to SystemInfo.checks (each id at most once).
func Proto(checks []Check) []*daemonv1.NodeCheck {
	out := make([]*daemonv1.NodeCheck, 0, len(checks))
	for _, c := range checks {
		p := &daemonv1.NodeCheck{Id: checkIDs[c.ID], Status: statuses[c.Status]}
		if c.Status == Warning {
			p.FirewallManager = firewallManagers[c.FirewallManager]
			for _, port := range c.FirewallBlockedPorts {
				p.FirewallBlockedPorts = append(p.FirewallBlockedPorts, uint32(port)) //nolint:gosec // validated 1–65535 by firewallPorts
			}
		}
		out = append(out, p)
	}
	return out
}

// Print writes the checks as text or JSON.
func Print(w io.Writer, checks []Check, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Checks []Check `json:"checks"`
		}{checks})
	}
	for _, c := range checks {
		line := fmt.Sprintf("%-24s %s", c.ID, c.Status)
		if c.Detail != "" {
			line += " (" + c.Detail + ")"
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
		if c.Fix != "" && c.Status != OK {
			if _, err := fmt.Fprintln(w, "    fix: "+c.Fix); err != nil {
				return err
			}
		}
	}
	return nil
}

// QuickFacts are the observations of `halvod doctor --quick`.
type QuickFacts struct {
	// Enrollment is the error of loading the node identity (nil = enrolled).
	Enrollment error
	// Docker is the error of reaching Docker or of its version check (nil =
	// a supported Docker answered).
	Docker error
	// The cgroup facts of Facts.
	Controllers      []string
	ControllersKnown bool
	Burst            bool
}

// QuickChecks are the checks a freshly updated daemon must pass before the
// updater keeps it (SPEC-0012 D16, D45(2)): it can load its node identity,
// reach a supported Docker and use cgroup v2. They write nothing and take no
// lock the running daemon holds. A failed check exits 2, so the updater rolls
// back; warnings do not.
func QuickChecks(q QuickFacts) []Check {
	enrollment := Check{ID: "enrollment", Status: OK}
	if q.Enrollment != nil {
		enrollment.Status, enrollment.Detail, enrollment.Fix = Failed, q.Enrollment.Error(), "re-enroll the node with a new token (halvod enroll)"
	}
	docker := Check{ID: "docker", Status: OK}
	if q.Docker != nil {
		docker.Status, docker.Detail, docker.Fix = Failed, q.Docker.Error(), "start Docker 29.4.3 or newer (D47, T-C02: CVE-2026-31431)"
	}
	return []Check{enrollment, docker, cgroup(Facts{Controllers: q.Controllers, ControllersKnown: q.ControllersKnown, Burst: q.Burst})}
}
