package platform

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/daemon/advisory"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/network/hostnet"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/daemon/selfupdate"
	"github.com/halvo/halvo/internal/daemon/store"
)

// Uninstall bits (SPEC-0012 D23, D45(2)).
const (
	// PurgeConfirmation is what the operator types to confirm --purge.
	PurgeConfirmation = "purge"
	// DaemonEnvFile is the daemon's flag file (SPEC-0012 D42).
	DaemonEnvFile = "/etc/halvo/halvod.env"
	packageName   = selfupdate.PackageName
)

// DaemonTLSDir is node.sh's self-signed data-path certificate and key
// (SPEC-0012 D52); an operator's own --tls-cert directory is never it.
const DaemonTLSDir = "/etc/halvo/halvod-tls"

// NodeInstallLog is node.sh's log (TASK-0263: --purge deletes it).
const NodeInstallLog = "/var/log/halvo-node-install.log"

// dockerConfiguredMarker records that node.sh configured Docker.
const dockerConfiguredMarker = ".docker-configured-by-halvo"

// dockerRootlessMarker records that node.sh set up the rootless Docker.
const dockerRootlessMarker = ".docker-rootless-by-halvo"

// daemonNetworks are the Docker networks the daemon creates: the bridge
// network with its link halvo0, and the macvlan network (TASK-0263).
var daemonNetworks = []string{"halvo", "halvo-macvlan"}

// holderImageLabel marks the netns-holder images halvod builds itself for
// macvlan servers (internal/daemon/network/macvlan, LABEL at import). They
// are the only images a purge removes (TASK-0283): egg images carry no
// Halvo label and may be shared with other Docker users on the host.
const holderImageLabel = "halvo.netns_holder.sha256"

// daemonStateEntries are the daemon's own entries in --state-dir. The state
// directory itself is never deleted while it holds anything else: by
// default it is halvod's own /var/lib/halvod (SPEC-0012 D53), but an
// operator may point it at a shared directory (review H1).
// TestPurgeKnowsEveryNameInTheStateDirectory compares the list with the code.
var daemonStateEntries = []string{
	"node.json", "node.key", "node.key.pending", "daemon.db", "daemon.db-wal", "daemon.db-shm", store.EnrollmentFile, HostKeyName, HostKeyName + ".tmp",
	macvlan.StateFile, hostnet.StateFile, "container-access.status", bridgeStatus, "firewall.state", rootlessFirewallState, "panel-addrs", mountNamespaceFile,
	"migration", "install-scripts", "config-staging",
	// D9 accounts, the status files and the D52 ACME cache.
	"etc", "machine-id", orphansStatus, remoteStateFile, remoteSettingsStatus, limitsState, doctor.ScratchStateFile, "acme",
	// The list of vulnerable runtimes; the last two are of its first format.
	advisory.CacheFile, advisory.StatusFile, "runtime-advisories.initialized", advisory.ListFile, advisory.SigsFile,
	// The enrolment's pinned panel certificate and node.sh's Docker markers.
	"panel.pem", ".docker-installed-by-halvo", dockerConfiguredMarker, dockerRootlessMarker,
}

// temporaryName is a file of atomicfile that a crash left before the rename.
var temporaryName = regexp.MustCompile(`^\.(.+)\.[0-9a-f]{16}\.tmp$`)

// updateDirEntries are the self-update entries (SPEC-0012 D16, D38(8)),
// deleted one by one when --update-dir is the state directory (the D53
// default).
var updateDirEntries = []string{selfupdate.StateName, selfupdate.ReconnectName, selfupdate.IndexStateName, "staging", "cache"}

// panelMarkers are files whose presence means a Halvo panel is installed on
// this host (its package, binary, configuration or state, SPEC-0012 D53).
var panelMarkers = []string{"/usr/bin/halvo", "/etc/halvo/halvo.env", config.PanelStateDir + "/panel"}

// Containers is the part of the container runtime --purge needs.
type Containers interface {
	List(context.Context) ([]runtime.Container, error)
	ListTasks(context.Context) ([]runtime.TaskState, error)
	Kill(context.Context, string) error
	Remove(context.Context, string) error
	// ListSandboxes and RemoveSandbox are about the containers that hold the
	// network of a macvlan server or of a server in an operator's network.
	ListSandboxes(context.Context) ([]macvlan.SandboxState, error)
	RemoveSandbox(context.Context, string) error
}

// UninstallOptions configures `halvod uninstall [--purge]`.
type UninstallOptions struct {
	Config config.Config
	In     io.Reader
	Out    io.Writer
	System selfupdate.System
	// Containers is the Docker runtime; nil (with ContainersErr) when Docker
	// is not reachable, which makes --purge refuse.
	Containers    Containers
	ContainersErr error
	// PanelInstalled reports a panel on this host and why; nil uses the
	// package database and panelMarkers.
	PanelInstalled func(ctx context.Context) (bool, string)
	// EnvFile is DaemonEnvFile unless a test sets it.
	EnvFile string
	// TLSDir is DaemonTLSDir unless a test sets it.
	TLSDir string
	// InstallLog is NodeInstallLog unless a test sets it.
	InstallLog string
	// EtcDir is the shared configuration directory, removed once empty;
	// the directory of EnvFile unless a test sets it.
	EtcDir string
	// DpkgLock reports a process that holds the dpkg lock, Sleep pauses
	// between two checks and LockWait bounds the wait; nil and zero use the
	// host's /proc/locks, a timer and DpkgLockWait (TASK-0263).
	DpkgLock func() (int, bool)
	Sleep    func(context.Context, time.Duration)
	LockWait time.Duration
	// CgroupRoot is /sys/fs/cgroup unless a test sets it.
	CgroupRoot string
	// Mountinfo opens the mount table (/proc/self/mountinfo), Unmount
	// unmounts one mount point without following its last component and
	// EvalSymlinks resolves a path; nil uses the host's (tests set them).
	Mountinfo    func() (io.ReadCloser, error)
	Unmount      func(path string) error
	EvalSymlinks func(path string) (string, error)
}

// Uninstall stops and removes the halvod service and package. Without
// --purge it keeps the state, every server's data, the backups and the
// update directory, and leaves the containers alone. The network rules that
// guard the containers stay too; the one that could affect the node's own
// traffic goes, unless a macvlan server runs (releaseParent).
//
// --purge refuses on a host with a Halvo panel and when Docker cannot be
// reached. Otherwise it lists exactly what it deletes, asks for
// PurgeConfirmation, stops the daemon, stops and removes Halvo's server, task
// and network containers (any failure aborts before anything is deleted), unmounts
// every mount strictly below the paths it deletes and below the mount
// staging directory (the per-server quota bind mounts and staging mounts,
// deepest first; a mount that stays aborts before anything is deleted and
// is named, TASK-0257), removes the daemon's Docker networks, holder images,
// slices and nftables tables, purges the package and deletes only daemon-owned
// paths: the server, backup, install-log, volume and update directories,
// the daemon's own entries in the state directory, the env file and
// node.sh's data-path certificate directory (with its private key; kept
// without --purge). A mount at a configured directory itself (a dedicated
// disk) stays mounted, and deletion never crosses into another filesystem.
// The Docker image refuses it (SPEC-0017 D14). The return value is the exit
// code.
func Uninstall(ctx context.Context, o UninstallOptions) int {
	c := o.Config
	if c.ImageMode {
		return refuseInImage(o.Out)
	}
	if o.TLSDir == "" {
		o.TLSDir = DaemonTLSDir
	}
	if o.EnvFile == "" {
		o.EnvFile = DaemonEnvFile
	}
	if o.InstallLog == "" {
		o.InstallLog = NodeInstallLog
	}
	if o.EtcDir == "" {
		o.EtcDir = filepath.Dir(o.EnvFile)
	}
	if o.DpkgLock == nil {
		o.DpkgLock = hostDpkgLock
	}
	if o.Sleep == nil {
		o.Sleep = waitFor
	}
	if o.LockWait == 0 {
		o.LockWait = DpkgLockWait
	}
	if o.CgroupRoot == "" {
		o.CgroupRoot = "/sys/fs/cgroup"
	}
	if o.Mountinfo == nil {
		o.Mountinfo = hostMountinfo
	}
	if o.Unmount == nil {
		o.Unmount = hostUnmount
	}
	if o.EvalSymlinks == nil {
		o.EvalSymlinks = filepath.EvalSymlinks
	}
	if o.PanelInstalled == nil {
		o.PanelInstalled = func(ctx context.Context) (bool, string) { return panelInstalled(ctx, o.System, c.StateDir) }
	}
	if c.Purge {
		return purge(ctx, o)
	}
	code := 0
	stopUnit(ctx, o, &code)
	dpkgStep(ctx, o, &code, "remove the halvod package", "--remove", packageName)
	releaseParent(ctx, o, &code)
	say(o.Out, "kept: the node state, every server's data and the backups in")
	for _, d := range []string{c.ServersDir, c.BackupsDir, c.InstallLogDir, c.VolumeDir, c.StateDir, c.UpdateDir} {
		say(o.Out, "  "+d)
	}
	if _, err := os.Lstat(o.TLSDir); err == nil {
		say(o.Out, "  "+o.TLSDir+" (the data-path certificate and key)")
	}
	say(o.Out, "server containers were not touched, and the network rules that guard them stay until the next reboot; run halvod uninstall --purge to delete everything")
	return code
}

// refuseInImage is Uninstall in the Docker image (SPEC-0017 D14).
func refuseInImage(out io.Writer) int {
	sayf(out, "%v. Remove the container and what you no longer need on the host; the operator guide lists the steps (The node daemon in a container, Remove the node).\n", errImageMode)
	return 1
}

// run runs one step, reports it and records a failure in code.
func uninstallStep(ctx context.Context, o UninstallOptions, code *int, what, name string, args ...string) bool {
	if out, err := o.System.Run(ctx, name, args...); err != nil {
		*code = 1
		sayf(o.Out, "%s failed: %v %s\n", what, err, strings.TrimSpace(string(out)))
		return false
	}
	say(o.Out, what+": done")
	return true
}

func purge(ctx context.Context, o UninstallOptions) int {
	c := o.Config
	if ok, why := o.PanelInstalled(ctx); ok {
		sayf(o.Out, "refused: a Halvo panel is installed on this host (%s); --purge would delete data the panel shares with the daemon. Purge the panel first (halvo uninstall --purge; it keeps the node's files), or run halvod uninstall without --purge. Nothing was changed.\n", why)
		return 1
	}
	targets, err := purgeTargets(c, o.EnvFile, o.TLSDir, o.InstallLog)
	if err != nil {
		sayf(o.Out, "refused: %v. Nothing was changed.\n", err)
		return 1
	}
	if o.Containers == nil {
		cause := o.ContainersErr
		if cause == nil {
			cause = errors.New("no Docker runtime")
		}
		sayf(o.Out, "refused: Docker is not reachable (%v); --purge stops and removes the server containers before it deletes their data. Start Docker and run it again. Nothing was changed.\n", cause)
		return 1
	}
	containers, err := halvoContainers(ctx, o.Containers)
	if err != nil {
		sayf(o.Out, "refused: listing Halvo's containers failed (%v). Nothing was changed.\n", err)
		return 1
	}
	prefixes := purgeMountPrefixes(targets, c.MountStagingDir)
	mounts, err := plannedUnmounts(o, prefixes)
	if err != nil {
		sayf(o.Out, "refused: reading the mount table failed (%v). Nothing was changed.\n", err)
		return 1
	}
	if len(containers) == 0 && len(targets) == 0 && len(mounts) == 0 && len(networkLeftovers(ctx, o)) == 0 {
		// No data is left, so there is nothing to confirm. Only skip the
		// package steps when dpkg confirms a complete purge (TASK-0420).
		say(o.Out, "nothing left to purge: no Halvo container, path, mount, Docker network, nftables table, slice or Halvo-labeled image remains")
		code := 0
		if !packagePurged(ctx, o.System) {
			stopUnit(ctx, o, &code)
			dpkgStep(ctx, o, &code, "purge the halvod package", "--purge", packageName)
		}
		_, _ = o.System.Run(ctx, "rmdir", "--ignore-fail-on-non-empty", "--", c.StateDir)
		_, _ = o.System.Run(ctx, "rmdir", "--ignore-fail-on-non-empty", "--", o.EtcDir)
		return code
	}
	say(o.Out, "halvod uninstall --purge stops the daemon and then deletes:")
	sayf(o.Out, "  %d Halvo container(s):\n", len(containers))
	for _, ct := range containers {
		say(o.Out, "    "+ct)
	}
	say(o.Out, "  the halvod package (dpkg --purge) and these paths:")
	for _, t := range targets {
		say(o.Out, "    "+t)
	}
	if len(targets) == 0 {
		say(o.Out, "    (none exist)")
	}
	if len(mounts) > 0 {
		sayf(o.Out, "  first unmounting these %d mount(s) below them and below %s:\n", len(mounts), c.MountStagingDir)
		for _, m := range mounts {
			say(o.Out, "    "+m)
		}
	}
	sayf(o.Out, "  the Docker networks %s (with the bridge halvo0), the nftables tables %s and inet halvo_host_<server>, the slices halvo-host-<server>.slice and halvod's own images (label %s), where present\n", strings.Join(daemonNetworks, ", "), strings.Join(daemonTables, ", "), holderImageLabel)
	sayf(o.Out, "Everything else, including the rest of %s, is kept.\nType %q to continue: ", c.StateDir, PurgeConfirmation)
	line, _ := bufio.NewReader(io.LimitReader(o.In, 256)).ReadString('\n')
	if strings.TrimSpace(line) != PurgeConfirmation {
		say(o.Out, "aborted; nothing was changed")
		return 1
	}
	code := 0
	stopUnit(ctx, o, &code)
	if _, err := o.System.Run(ctx, "systemctl", "is-active", "--quiet", selfupdate.DaemonUnit); err == nil {
		say(o.Out, "aborted: halvod.service is still running; no container or data was deleted")
		return 1
	}
	for _, id := range containerIDs(ctx, o.Containers) {
		_ = o.Containers.Kill(ctx, id) // a stopped container refuses the kill
		if err := o.Containers.Remove(ctx, id); err != nil {
			sayf(o.Out, "aborted: removing container %s failed (%v); no data was deleted\n", id, err)
			return 1
		}
		sayf(o.Out, "removed container %s\n", id)
	}
	// They go after the servers, which use their network.
	sandboxes, err := o.Containers.ListSandboxes(ctx)
	if err != nil {
		sayf(o.Out, "aborted: listing the network containers failed (%v); no data was deleted\n", err)
		return 1
	}
	for _, s := range sandboxes {
		if err := o.Containers.RemoveSandbox(ctx, s.ID); err != nil {
			sayf(o.Out, "aborted: removing container %s failed (%v); no data was deleted\n", s.ID, err)
			return 1
		}
		sayf(o.Out, "removed container %s\n", s.ID)
	}
	// The containers are gone, so nothing holds the mounts below the data
	// any more; a mount left there keeps its directory from being deleted
	// and a re-install would find it (TASK-0257).
	unmounted, failed := unmountBelow(o, prefixes)
	for _, m := range unmounted {
		say(o.Out, "unmounted "+m)
	}
	if len(failed) > 0 {
		for _, err := range failed {
			sayf(o.Out, "unmount failed: %v\n", err)
		}
		say(o.Out, "aborted: a mount below Halvo's data is still mounted; no data was deleted. Unmount it and run halvod uninstall --purge again.")
		return 1
	}
	removeNetworks(ctx, o, &code)
	dpkgStep(ctx, o, &code, "purge the halvod package", "--purge", packageName)
	for _, t := range targets {
		uninstallStep(ctx, o, &code, "delete "+t, "rm", "-rf", "--one-file-system", "--", t)
	}
	// The state directory and the configuration directory shared with a
	// panel go only once nothing else is in them.
	_, _ = o.System.Run(ctx, "rmdir", "--ignore-fail-on-non-empty", "--", c.StateDir)
	_, _ = o.System.Run(ctx, "rmdir", "--ignore-fail-on-non-empty", "--", o.EtcDir)
	return code
}

// purgeTargets are the existing daemon-owned paths --purge deletes. A
// configured directory that is or contains the state directory is refused,
// except an update directory that is the state directory (the SPEC-0012 D53
// default): its own entries are deleted instead.
func purgeTargets(c config.Config, envFile, tlsDir, installLog string) ([]string, error) {
	var out []string
	exists := func(p string) bool { _, err := os.Lstat(p); return err == nil }
	state := filepath.Clean(c.StateDir)
	entries := daemonStateEntries
	dirs := []string{c.ServersDir, c.BackupsDir, c.InstallLogDir, c.VolumeDir}
	if c.DockerMode == config.DockerRootless {
		dirs = append(dirs, rootlessBindDir) // mounts of the above; --purge unmounts them first
	}
	if filepath.Clean(c.UpdateDir) == state {
		entries = append(slices.Clone(entries), updateDirEntries...)
	} else {
		dirs = append(dirs, c.UpdateDir)
	}
	for _, d := range dirs {
		d = filepath.Clean(d)
		if d == "/" || d == state || strings.HasPrefix(state+"/", d+"/") {
			return nil, fmt.Errorf("%s is or contains the state directory %s", d, state)
		}
		if exists(d) {
			out = append(out, d)
		}
	}
	for _, name := range entries {
		if p := filepath.Join(state, name); exists(p) {
			out = append(out, p)
		}
	}
	if left, err := os.ReadDir(state); err == nil { // else there is nothing to delete
		for _, e := range left {
			if m := temporaryName.FindStringSubmatch(e.Name()); m != nil && slices.Contains(entries, m[1]) {
				out = append(out, filepath.Join(state, e.Name()))
			}
		}
	}
	if exists(envFile) {
		out = append(out, envFile)
	}
	if exists(tlsDir) {
		out = append(out, tlsDir)
	}
	if exists(installLog) {
		out = append(out, installLog)
	}
	return out, nil
}

// panelInstalled reports a Halvo panel on this host: its package, binary,
// configuration or the panel subdirectory of the panel's or the configured
// state directory.
func panelInstalled(ctx context.Context, sys selfupdate.System, stateDir string) (bool, string) {
	if out, err := sys.Run(ctx, "dpkg-query", "--show", "--showformat=${db:Status-Abbrev}", "halvo"); err == nil && strings.HasPrefix(string(out), "i") {
		return true, "package halvo"
	}
	for _, p := range append([]string{filepath.Join(stateDir, "panel")}, panelMarkers...) {
		if _, err := os.Lstat(p); err == nil {
			return true, p
		}
	}
	return false, ""
}

// dockerArgs points the Docker CLI at the Docker of --docker-host.
func dockerArgs(c config.Config, args ...string) []string {
	if c.DockerHost == "" {
		return args
	}
	return append([]string{"--host", c.DockerHost}, args...)
}

// networkLeftovers names the daemon's Docker networks, labeled images, slices
// and nftables tables that still exist. A tool that cannot run (no Docker CLI,
// no nft) finds nothing.
func networkLeftovers(ctx context.Context, o UninstallOptions) []string {
	var out []string
	if names, err := o.System.Run(ctx, "docker", dockerArgs(o.Config, "network", "ls", "--format", "{{.Name}}")...); err == nil {
		for _, line := range strings.Split(string(names), "\n") {
			if n := strings.TrimSpace(line); slices.Contains(daemonNetworks, n) {
				out = append(out, "network "+n)
			}
		}
	}
	if refs, err := o.System.Run(ctx, "docker", dockerArgs(o.Config, "image", "ls", "--filter", "label="+holderImageLabel, "--format", "{{.Repository}}:{{.Tag}} {{.ID}}")...); err == nil {
		for _, line := range strings.Split(string(refs), "\n") {
			ref, id, ok := strings.Cut(strings.TrimSpace(line), " ")
			if !ok {
				continue
			}
			// An untagged image is removed by its ID; a tagged one by its
			// reference, so another tag of the same ID is not forced away.
			if strings.Contains(ref, "<none>") {
				ref = id
			}
			if ref != "" && !slices.Contains(out, "image "+ref) {
				out = append(out, "image "+ref)
			}
		}
	}
	for _, slice := range leftoverSlices(o) {
		out = append(out, "slice "+slice)
	}
	for _, table := range leftoverTables(ctx, o) {
		out = append(out, "table "+table)
	}
	return out
}

// removeNetworks removes the daemon's Docker networks (the bridge halvo0
// goes with its network), its labeled images (TASK-0283), its slices and its
// nftables tables (TASK-0263) after the containers are gone.
func removeNetworks(ctx context.Context, o UninstallOptions, code *int) {
	for _, l := range networkLeftovers(ctx, o) {
		kind, name, _ := strings.Cut(l, " ")
		switch kind {
		case "network":
			uninstallStep(ctx, o, code, "remove the Docker network "+name, "docker", dockerArgs(o.Config, "network", "rm", "--", name)...)
		case "image":
			uninstallStep(ctx, o, code, "remove the Docker image "+name, "docker", dockerArgs(o.Config, "image", "rm", "--", name)...)
		}
	}
	removeTables(ctx, o, code, leftoverTables(ctx, o), removeSlices(ctx, o, code))
}

// halvoContainers describes Halvo's server, task and network containers.
func halvoContainers(ctx context.Context, c Containers) ([]string, error) {
	servers, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	tasks, err := c.ListTasks(ctx)
	if err != nil {
		return nil, err
	}
	sandboxes, err := c.ListSandboxes(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range servers {
		out = append(out, s.ID+" (server "+s.ServerID+")")
	}
	for _, t := range tasks {
		out = append(out, t.ID+" (task "+t.Name+")")
	}
	for _, s := range sandboxes {
		out = append(out, s.ID+" (network of server "+s.ServerID+")")
	}
	return out, nil
}

// containerIDs lists the containers again after the daemon stopped (it may
// have started an installer in between).
func containerIDs(ctx context.Context, c Containers) []string {
	var ids []string
	if servers, err := c.List(ctx); err == nil {
		for _, s := range servers {
			ids = append(ids, s.ID)
		}
	}
	if tasks, err := c.ListTasks(ctx); err == nil {
		for _, t := range tasks {
			ids = append(ids, t.ID)
		}
	}
	return ids
}

func say(w io.Writer, s string) { _, _ = fmt.Fprintln(w, s) }

func sayf(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }

// openUninstallRuntime connects to Docker for --purge with the doctors'
// valid image policy (review H2); tests replace it.
var openUninstallRuntime = func(ctx context.Context, c config.Config) (Containers, func(), error) {
	policy, err := doctorPolicy()
	if err != nil {
		return nil, nil, err
	}
	rt, err := docker.New(ctx, docker.Config{Host: c.DockerHost, UID: c.UID, GID: c.GID, Policy: policy, LogMaxSize: "10m", LogMaxFile: 1})
	if err != nil {
		return nil, nil, err
	}
	return rt, func() { _ = rt.Close() }, nil
}

// UninstallHost is `halvod uninstall` on this host: the real tools and, for
// --purge, the Docker runtime.
func UninstallHost(ctx context.Context, c config.Config, in io.Reader, out io.Writer) int {
	o := UninstallOptions{Config: c, In: in, Out: out, System: selfupdate.ExecSystem{}}
	if c.Purge {
		rt, closeRT, err := openUninstallRuntime(ctx, c)
		if err != nil {
			o.ContainersErr = err
		} else {
			defer closeRT()
			o.Containers = rt
		}
	}
	return Uninstall(ctx, o)
}
