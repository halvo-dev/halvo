package platform

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/halvo/halvo/internal/daemon/resources"
)

// maxUnmountPasses bounds the unmount loop of --purge: each pass re-reads
// the mount table, so stacked mounts and mounts revealed by an unmount are
// handled by the next pass.
const maxUnmountPasses = 16

// purgeMountPrefixes are the directories below which --purge unmounts
// before it deletes (TASK-0257): the deleted directories and state entries
// and the mount staging directory. Each is resolved through symlinks, as
// mountinfo lists canonical paths; one that does not exist is skipped.
func purgeMountPrefixes(targets []string, stagingDir string) []string {
	var out []string
	for _, p := range append(slices.Clone(targets), stagingDir) {
		if p == "" {
			continue
		}
		real, err := filepath.EvalSymlinks(p)
		if err != nil || real == "/" || !filepath.IsAbs(real) {
			continue
		}
		if real = filepath.Clean(real); !slices.Contains(out, real) {
			out = append(out, real)
		}
	}
	return out
}

// mountsBelow returns the mount points strictly below one of the prefixes,
// deepest first and, for mounts stacked on one point, the topmost first. A
// mount at a prefix itself (a dedicated disk for the servers directory) or
// outside every prefix is never returned.
func mountsBelow(table []resources.Mount, prefixes []string) []string {
	type entry struct {
		path  string
		index int
	}
	var found []entry
	for i, m := range table {
		mp := filepath.Clean(m.MountPoint)
		for _, p := range prefixes {
			if strings.HasPrefix(mp, p+"/") {
				found = append(found, entry{mp, i})
				break
			}
		}
	}
	slices.SortStableFunc(found, func(a, b entry) int {
		if d := strings.Count(b.path, "/") - strings.Count(a.path, "/"); d != 0 {
			return d
		}
		if a.path != b.path {
			return strings.Compare(a.path, b.path)
		}
		return b.index - a.index
	})
	out := make([]string, 0, len(found))
	for _, e := range found {
		out = append(out, e.path)
	}
	return out
}

// readMounts reads and parses the mount table.
func readMounts(open func() (io.ReadCloser, error)) ([]resources.Mount, error) {
	r, err := open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return resources.ParseMountinfo(r)
}

// plannedUnmounts lists the mounts --purge will unmount, for the listing
// before the prompt.
func plannedUnmounts(o UninstallOptions, prefixes []string) ([]string, error) {
	table, err := readMounts(o.Mountinfo)
	if err != nil {
		return nil, err
	}
	return mountsBelow(table, prefixes), nil
}

// unmountBelow unmounts every mount below the prefixes, deepest first,
// re-reading the mount table after each pass until none is left. It
// returns one error per mount point that is still mounted, naming it. A
// mount point whose path is not canonical (a symlink was put in its path
// after the mount) is refused, so an unmount never lands outside the
// prefixes.
func unmountBelow(o UninstallOptions, prefixes []string) (unmounted []string, failed []error) {
	last := map[string]error{}
	for range maxUnmountPasses {
		table, err := readMounts(o.Mountinfo)
		if err != nil {
			return unmounted, []error{fmt.Errorf("reading the mount table: %w", err)}
		}
		points := mountsBelow(table, prefixes)
		if len(points) == 0 {
			return unmounted, nil
		}
		progress := false
		for _, mp := range points {
			if real, err := o.EvalSymlinks(mp); err != nil || real != mp {
				last[mp] = errors.New("its path is no longer canonical (a symlink in the path); not unmounted")
				continue
			}
			if err := o.Unmount(mp); err != nil {
				last[mp] = err
				continue
			}
			delete(last, mp)
			unmounted = append(unmounted, mp)
			progress = true
		}
		if !progress {
			break
		}
	}
	table, err := readMounts(o.Mountinfo)
	if err != nil {
		return unmounted, []error{fmt.Errorf("reading the mount table: %w", err)}
	}
	remaining := mountsBelow(table, prefixes)
	slices.Sort(remaining)
	for _, mp := range slices.Compact(remaining) {
		cause := last[mp]
		if cause == nil {
			cause = errors.New("still mounted")
		}
		failed = append(failed, fmt.Errorf("%s: %w", mp, cause))
	}
	return unmounted, failed
}
