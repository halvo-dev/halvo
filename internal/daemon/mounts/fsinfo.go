package mounts

import (
	"bufio"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
)

// Pseudo filesystem magic numbers (linux/magic.h) refused anywhere on a
// mount source path: kernel interfaces, never operator data (review L1).
var pseudoTypes = []int64{
	0x9fa0,     // PROC_SUPER_MAGIC
	0x62656572, // SYSFS_MAGIC
	0x27e0eb,   // CGROUP_SUPER_MAGIC
	0x63677270, // CGROUP2_SUPER_MAGIC
	0x1cd1,     // DEVPTS_SUPER_MAGIC
	0x64626720, // DEBUGFS_MAGIC
	0x74726163, // TRACEFS_MAGIC
	0x73636673, // SECURITYFS_MAGIC
	0xcafe4a11, // BPF_FS_MAGIC
	0x6e736673, // NSFS_MAGIC
	0x6165676c, // PSTOREFS_MAGIC
	0xde5e81e4, // EFIVARFS_MAGIC
	0x62656570, // CONFIGFS_MAGIC
	0xf97cff8c, // SELINUX_MAGIC
	0x43415d53, // SMACK_MAGIC
	0x65735543, // FUSE_CTL_SUPER_MAGIC
	0x42494e4d, // BINFMTFS_MAGIC
	0x19800202, // MQUEUE_MAGIC
	0x958458f6, // HUGETLBFS_MAGIC
}

func pseudoFilesystem(fsType int64) bool { return slices.Contains(pseudoTypes, fsType) }

// ownerAllowed is the D33 owner rule (review L2): root or one of the
// operator's --mount-owner-uid values.
func ownerAllowed(uid uint32, owners []uint32) bool {
	return uid == 0 || slices.Contains(owners, uid)
}

// fsMount is the part of a /proc/self/mountinfo line that identifies a
// filesystem: the superblock device, the type and the mount source.
type fsMount struct {
	ID       uint64
	MajorMin string // superblock st_dev (shared by btrfs subvolumes)
	Type     string
	Source   string
	// Shared is the peer group of a shared mount, "" without one. The kernel
	// numbers the groups for the whole host: mounts of one group pass their
	// submounts on to each other, also between mount namespaces.
	Shared string
	// Master is the peer group a slave mount receives submounts from, ""
	// without one. It passes none of its own on to that group.
	Master string
}

// maxMountInfo bounds the mountinfo read (S-07).
const maxMountInfo = 16 << 20

// findMount returns the entry with mount ID id.
func findMount(r io.Reader, id uint64) (fsMount, error) {
	scanner := bufio.NewScanner(io.LimitReader(r, maxMountInfo))
	scanner.Buffer(make([]byte, 64<<10), 64<<10)
	for scanner.Scan() {
		m, ok := parseMountLine(scanner.Text())
		if ok && m.ID == id {
			return m, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return fsMount{}, err
	}
	return fsMount{}, errors.New("mounts: mount not in mountinfo")
}

// parseMountLine parses "id parent maj:min root point opts [tags] - type
// source superopts".
func parseMountLine(line string) (fsMount, bool) {
	fields := strings.Fields(line)
	sep := slices.Index(fields, "-")
	if len(fields) < 6 || sep < 6 || len(fields) < sep+3 {
		return fsMount{}, false
	}
	id, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return fsMount{}, false
	}
	m := fsMount{ID: id, MajorMin: fields[2], Type: fields[sep+1], Source: fields[sep+2]}
	for _, tag := range fields[6:sep] {
		if group, ok := strings.CutPrefix(tag, "shared:"); ok {
			m.Shared = group
		}
		if group, ok := strings.CutPrefix(tag, "master:"); ok {
			m.Master = group
		}
	}
	return m, true
}

// sameFilesystem reports whether two mounts share storage (D34, review
// L4): the same superblock, the same backing block device, or datasets of
// the same ZFS pool.
func sameFilesystem(a, b fsMount) bool {
	switch {
	case a.MajorMin == b.MajorMin:
		return true
	case a.Type == "zfs" && b.Type == "zfs":
		pa, _, _ := strings.Cut(a.Source, "/")
		pb, _, _ := strings.Cut(b.Source, "/")
		return pa == pb
	case strings.HasPrefix(a.Source, "/dev/") && a.Source == b.Source:
		return true
	}
	return false
}
