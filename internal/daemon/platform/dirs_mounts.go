package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/resources"
)

// openMountTable reads the mounts of this process; tests replace it.
var openMountTable = hostMountinfo

// checkMounts is checkSeparate on the directories themselves: a bind mount
// shows the same directory below another path, which a comparison of paths
// does not see.
func (d *Dirs) checkMounts(c config.Config) error {
	table, err := readMounts(openMountTable)
	if err != nil {
		return fmt.Errorf("the mount table cannot be read: %w", err)
	}
	if len(table) == 0 {
		return nil // not Linux
	}
	places := map[string]place{}
	find := func(path string) place {
		p, ok := places[path]
		if !ok {
			p = d.place(path, table)
			places[path] = p
		}
		return p
	}
	err = checkSeparate(c, func(path, dir string) bool {
		return path != "" && dir != "" && find(path).within(find(dir))
	})
	if err != nil {
		return errors.New(err.Error() + " (the paths differ, but a mount shows the same directory: findmnt)")
	}
	return nil
}

// place is where a directory lies in its file system, whatever mount shows
// it. A missing directory is described by its nearest existing parent.
type place struct {
	path   string // that exists
	info   os.FileInfo
	absent string // the rest of a missing directory's path
	device string // of the file system
	inside string // path below the root of the file system
}

func (d *Dirs) place(path string, table []resources.Mount) place {
	p := place{path: filepath.Clean(path)}
	for {
		info, err := d.stat(p.path)
		if err == nil {
			p.info = info
			break
		}
		if p.path == "/" || p.path == "." {
			return place{}
		}
		p.absent = filepath.Join(filepath.Base(p.path), p.absent)
		p.path = filepath.Dir(p.path)
	}
	// The mount with the longest mount point shows the directory; of several
	// at one mount point it is the last one.
	longest := -1
	for _, m := range table {
		if len(m.MountPoint) >= longest && within(p.path, m.MountPoint) {
			longest = len(m.MountPoint)
			p.device = fmt.Sprintf("%d:%d", m.Major, m.Minor)
			p.inside = filepath.Join(m.Root, strings.TrimPrefix(p.path, m.MountPoint))
		}
	}
	return p
}

// within reports whether p is the directory dir or lies below it. The mount
// table says where p would be below dir; that it is there is then read from
// the directories, because some file systems (NFS) give every mount the root /.
func (p place) within(dir place) bool {
	if p.info == nil || dir.info == nil || p.device != dir.device {
		return false
	}
	if dir.absent != "" {
		return within(p.absent, dir.absent) && os.SameFile(p.info, dir.info)
	}
	if !within(p.inside, dir.inside) {
		return false
	}
	there, err := os.Lstat(filepath.Join(dir.path, strings.TrimPrefix(p.inside, dir.inside)))
	return err == nil && os.SameFile(p.info, there)
}
