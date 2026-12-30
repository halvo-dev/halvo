package backup

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The commands of the archive helper (SPEC-0003 D60). The daemon starts the
// first one, which sets the sandbox up and becomes the second one.
const (
	ArchiveSandboxCommand = "archive-sandbox"
	ArchiveHelperCommand  = "archive-helper"
)

// ArchiveFailure is the step at which an archive helper did not start. It is
// the exit code of both commands, because the sandbox has nothing else to say
// it with; no byte of the archive was read before. A helper that an archive
// took over can end with the same codes, so they are good for the log only.
type ArchiveFailure int

// The steps, from the last to the first.
const (
	ArchiveFilterFailed ArchiveFailure = 118 + iota
	ArchiveProgramDynamic
	ArchiveProgramFailed
	ArchiveConfineFailed
	ArchiveLeaveFailed
	ArchiveCopyFailed
	ArchiveRootFailed
	ArchiveRefused
)

var archiveFailures = map[ArchiveFailure]string{
	ArchiveRefused:        "it was not started by the daemon",
	ArchiveRootFailed:     "cannot mount a file system of its own",
	ArchiveCopyFailed:     "cannot copy halvod into its file system",
	ArchiveLeaveFailed:    "cannot leave the file system of the node",
	ArchiveConfineFailed:  "cannot give up its privileges or install the system call filter",
	ArchiveProgramFailed:  "cannot start halvod in its file system",
	ArchiveProgramDynamic: "this halvod is linked dynamically and finds no libraries in the sandbox; build it with CGO_ENABLED=0",
	ArchiveFilterFailed:   "cannot install the system call filter of the archive helper",
}

func (f ArchiveFailure) Error() string {
	return "backup: archive sandbox: " + cmp.Or(archiveFailures[f], "exit code "+strconv.Itoa(int(f)))
}

// Known reports whether f is one of the steps and not another exit code.
func (f ArchiveFailure) Known() bool { return archiveFailures[f] != "" }

// Limits of one archive helper (SPEC-0003 § Limits).
const (
	archiveMemoryMax = 512 << 20
	archivePidsMax   = 16
	// archiveCPUWeight is the share of all helpers together against the
	// other groups of the node, which have 100.
	archiveCPUWeight = 20
)

// ArchiveGroups are the cgroups of the archive helpers, one for each. They
// have a parent of their own, because the parent of restic's groups has no
// controllers and stays as it is.
type ArchiveGroups struct{ Root string }

const (
	cgroupMount   = "/sys/fs/cgroup"
	archivePrefix = "archive-"
)

func (g ArchiveGroups) root() string {
	if g.Root != "" {
		return g.Root
	}
	return cgroupMount + "/halvod-archive.slice"
}

// Prepare makes the parent and switches the controllers on that the limits
// need, from the top of the tree down. It runs again before every helper:
// systemd may have switched one off that no unit of its own uses.
func (g ArchiveGroups) Prepare() error {
	rel, err := filepath.Rel(cgroupMount, g.root())
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return errors.New("backup: the cgroup of the archive helper is outside the cgroup tree")
	}
	if err = os.MkdirAll(g.root(), 0700); err != nil {
		return err
	}
	dir := cgroupMount
	for _, part := range append(strings.Split(rel, "/"), "") {
		for _, controller := range []string{"memory", "pids"} {
			if err = writeGroup(dir, "cgroup.subtree_control", "+"+controller); err != nil {
				return fmt.Errorf("backup: cgroup controller %s: %w", controller, err)
			}
		}
		// Without the cpu controller the helper has no lower share. That
		// is no reason to refuse it: its limits hold, and it is one
		// process of the node with at most two threads that compute.
		_ = writeGroup(dir, "cgroup.subtree_control", "+cpu")
		dir = filepath.Join(dir, part)
	}
	_ = writeGroup(g.root(), "cpu.weight", strconv.Itoa(archiveCPUWeight))
	return nil
}

// Open makes the group of one helper with all its limits and returns its name.
func (g ArchiveGroups) Open(ctx context.Context) (string, *os.File, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	if err := g.Prepare(); err != nil {
		return "", nil, err
	}
	name := archivePrefix + strings.ToLower(rand.Text())
	f, err := openGroup(g.root(), name)
	if err != nil {
		return "", nil, err
	}
	dir := filepath.Join(g.root(), name)
	for _, limit := range [][2]string{
		{"memory.max", strconv.Itoa(archiveMemoryMax)},
		{"memory.oom.group", "1"},
		{"pids.max", strconv.Itoa(archivePidsMax)},
	} {
		if err = writeGroup(dir, limit[0], limit[1]); err != nil {
			break
		}
	}
	// A kernel without swap accounting has no such file.
	if e := writeGroup(dir, "memory.swap.max", "0"); err == nil && !errors.Is(e, os.ErrNotExist) {
		err = e
	}
	if err != nil {
		_ = f.Close()
		_ = os.Remove(dir)
		return "", nil, fmt.Errorf("backup: limits of the archive helper: %w", err)
	}
	return name, f, nil
}

// OutOfMemory reports whether the kernel ended the group for its memory limit.
// Ask before Fence, which removes the group.
func (g ArchiveGroups) OutOfMemory(name string) (bool, error) {
	if !validArchiveGroup(name) {
		return false, errors.New("backup: invalid archive group")
	}
	r, err := os.OpenRoot(filepath.Join(g.root(), name))
	if err != nil {
		return false, err
	}
	defer func() { _ = r.Close() }()
	b, err := r.ReadFile("memory.events")
	if err != nil {
		return false, err
	}
	for line := range strings.Lines(string(b)) {
		if n, ok := strings.CutPrefix(line, "oom_kill "); ok {
			return strings.TrimSpace(n) != "0", nil
		}
	}
	return false, errors.New("backup: memory.events without oom_kill")
}

// Fence ends every process of the group and removes it.
func (g ArchiveGroups) Fence(ctx context.Context, name string) error {
	if !validArchiveGroup(name) {
		return errors.New("backup: invalid archive group")
	}
	return fenceGroup(ctx, filepath.Join(g.root(), name))
}

// Clear fences what a daemon that ended without its clean-up left behind.
func (g ArchiveGroups) Clear(ctx context.Context) error {
	entries, err := os.ReadDir(g.root())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() && validArchiveGroup(e.Name()) {
			err = errors.Join(err, g.Fence(ctx, e.Name()))
		}
	}
	return err
}

func validArchiveGroup(name string) bool {
	id, ok := strings.CutPrefix(name, archivePrefix)
	return ok && len(id) == 26 && strings.Trim(id, "abcdefghijklmnopqrstuvwxyz234567") == ""
}

func writeGroup(dir, name, value string) error {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	f, err := r.OpenFile(name, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(value)
	return errors.Join(err, f.Close())
}
