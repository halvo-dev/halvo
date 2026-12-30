// Package idmap is the only place that maps container UIDs/GIDs to host IDs
// (SPEC-0002 § idmap, D37, ADR-0028). Volumes, fs owners, the fixup container
// and SystemInfo.userns_remap use it.
package idmap

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"slices"
	"strconv"
	"strings"
)

var (
	// ErrOutOfRange is a container ID outside the remap range.
	ErrOutOfRange = errors.New("idmap: container ID outside the subordinate range")
	// ErrMapping is a missing, ambiguous or malformed subordinate ID entry.
	ErrMapping = errors.New("idmap: user namespace mapping unavailable")
	// ErrShared is an ID of the containers that belongs to somebody else on the
	// machine.
	ErrShared = errors.New("idmap: the users in the containers are not the only ones with their IDs")
)

// maxID is the largest valid 32-bit Unix ID (-1 means "unchanged").
const maxID = 1<<32 - 2

// IDs is a UID/GID pair.
type IDs struct{ UID, GID int }

// Mapping is the node's container → host ID mapping.
type Mapping struct {
	Remapped         bool // Docker reports name=userns in its security options
	UIDBase, UIDSize int  // the first subordinate range of the remap user
	GIDBase, GIDSize int
	// Rootless: the container's root is the user of a rootless Docker, and the
	// subordinate ranges begin with the container's ID 1.
	Rootless         bool
	RootUID, RootGID int
}

// DockerInfo reports Docker's security options (docker info SecurityOptions).
type DockerInfo interface {
	SecurityOptions(context.Context) ([]string, error)
}

// Detect reads Docker's security options and, if remapped, the range of the
// remap user (--userns-remap-user, default dockremap) in /etc/subuid and
// /etc/subgid. Several ranges or a missing entry fail closed.
func Detect(ctx context.Context, docker DockerInfo, subuidPath, subgidPath, user string) (Mapping, error) {
	options, err := docker.SecurityOptions(ctx)
	if err != nil {
		return Mapping{}, fmt.Errorf("idmap: docker security options: %w", err)
	}
	if !slices.ContainsFunc(options, remapped) {
		return Mapping{}, nil
	}
	m := Mapping{Remapped: true}
	if m.UIDBase, m.UIDSize, err = subordinate(subuidPath, user); err != nil {
		return Mapping{}, fmt.Errorf("idmap: %s: %w", subuidPath, err)
	}
	if m.GIDBase, m.GIDSize, err = subordinate(subgidPath, user); err != nil {
		return Mapping{}, fmt.Errorf("idmap: %s: %w", subgidPath, err)
	}
	return m, nil
}

// remapped matches Docker's "name=userns" option (with or without further
// comma-separated attributes).
func remapped(option string) bool {
	for field := range strings.SplitSeq(option, ",") {
		if field == "name=userns" {
			return true
		}
	}
	return false
}

// subordinate returns the single range of user in a subuid/subgid file. The
// file is bounded (S-07); several ranges, none, or a malformed line of the
// user fail closed.
func subordinate(path, user string) (base, size int, err error) {
	if user == "" || strings.ContainsAny(user, ":\n") {
		return 0, 0, ErrMapping
	}
	f, err := os.Open(path) //nolint:gosec // operator path: /etc/subuid or /etc/subgid
	if err != nil {
		return 0, 0, ErrMapping
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(io.LimitReader(f, 1<<20))
	scanner.Buffer(make([]byte, 4096), 4096)
	found := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) != 3 || fields[0] != user {
			continue
		}
		found++
		b, e1 := strconv.Atoi(fields[1])
		s, e2 := strconv.Atoi(fields[2])
		if e1 != nil || e2 != nil || b < 1 || s < 1 || b > maxID || s > maxID-b+1 {
			return 0, 0, ErrMapping
		}
		base, size = b, s
	}
	if scanner.Err() != nil || found != 1 {
		return 0, 0, ErrMapping
	}
	return base, size, nil
}

// HostIDs maps container IDs to host IDs: identity without remapping,
// base + id with it; an ID ≥ size → ErrOutOfRange.
func (m Mapping) HostIDs(container IDs) (IDs, error) {
	if container.UID < 0 || container.GID < 0 || container.UID > maxID || container.GID > maxID {
		return IDs{}, ErrOutOfRange
	}
	if !m.Remapped {
		return container, nil
	}
	if m.Rootless {
		uid, ok := rootlessID(container.UID, m.RootUID, m.UIDBase, m.UIDSize)
		gid, gok := rootlessID(container.GID, m.RootGID, m.GIDBase, m.GIDSize)
		if !ok || !gok {
			return IDs{}, ErrOutOfRange
		}
		return IDs{UID: uid, GID: gid}, nil
	}
	if container.UID >= m.UIDSize || container.GID >= m.GIDSize || m.UIDBase < 1 || m.GIDBase < 1 {
		return IDs{}, ErrOutOfRange
	}
	return IDs{UID: m.UIDBase + container.UID, GID: m.GIDBase + container.GID}, nil
}

// Rootless reads the mapping of a rootless Docker from the uid_map and gid_map
// of its user namespace: the user itself as root, and one subordinate range.
func Rootless(uidMap, gidMap string) (Mapping, error) {
	m := Mapping{Remapped: true, Rootless: true}
	var err error
	if m.RootUID, m.UIDBase, m.UIDSize, err = rootlessRange(uidMap); err != nil {
		return Mapping{}, fmt.Errorf("idmap: uid_map: %w", err)
	}
	if m.RootGID, m.GIDBase, m.GIDSize, err = rootlessRange(gidMap); err != nil {
		return Mapping{}, fmt.Errorf("idmap: gid_map: %w", err)
	}
	return m, nil
}

// rootlessRange reads "0 <user> 1" and "1 <base> <size>". Neither part may
// contain the host's root, and the user must not be in its own range.
func rootlessRange(file string) (root, base, size int, err error) {
	var n [6]int
	fields := strings.Fields(file)
	if len(fields) != len(n) {
		return 0, 0, 0, ErrMapping
	}
	for i, f := range fields {
		if n[i], err = strconv.Atoi(f); err != nil {
			return 0, 0, 0, ErrMapping
		}
	}
	root, base, size = n[1], n[4], n[5]
	if n[0] != 0 || n[2] != 1 || n[3] != 1 || root < 1 || root > maxID || base < 1 || size < 1 || base > maxID || size > maxID-base+1 || root >= base && root-base < size {
		return 0, 0, 0, ErrMapping
	}
	return root, base, size, nil
}

func rootlessID(id, root, base, size int) (int, bool) {
	if id == 0 {
		return root, root >= 1
	}
	return base + id - 1, id <= size && base >= 1
}

// Accounts are the databases of the machine that give IDs to somebody: passwd
// and group as getent lists them, /etc/subuid and /etc/subgid.
type Accounts struct{ Users, Groups, SubUID, SubGID string }

// Exclusive makes sure that the ranges of a rootless Docker belong to its user
// alone. A server that leaves its container would otherwise be a user of the
// machine or of other containers.
func (m Mapping) Exclusive(a Accounts) error {
	own := map[string]bool{strconv.Itoa(m.RootUID): true}
	for f := range accountLines(a.Users, 4) {
		if uid, ok := accountID(f[2]); ok && uid == m.RootUID {
			own[f[0]] = true
		} else if ok && uid >= m.UIDBase && uid-m.UIDBase < m.UIDSize {
			return fmt.Errorf("%w: %d is the user %s", ErrShared, uid, f[0])
		}
		if gid, ok := accountID(f[3]); ok && gid >= m.GIDBase && gid-m.GIDBase < m.GIDSize {
			return fmt.Errorf("%w: %d is the group of the user %s", ErrShared, gid, f[0])
		}
	}
	for f := range accountLines(a.Groups, 3) {
		if gid, ok := accountID(f[2]); ok && gid >= m.GIDBase && gid-m.GIDBase < m.GIDSize {
			return fmt.Errorf("%w: %d is the group %s", ErrShared, gid, f[0])
		}
	}
	for _, r := range []struct {
		name, file string
		base, size int
	}{{"/etc/subuid", a.SubUID, m.UIDBase, m.UIDSize}, {"/etc/subgid", a.SubGID, m.GIDBase, m.GIDSize}} {
		for f := range accountLines(r.file, 3) {
			first, ok := accountID(f[1])
			count, cok := accountID(f[2])
			if ok && cok && count > 0 && !own[f[0]] && first < r.base+r.size && r.base-first < count {
				return fmt.Errorf("%w: %s has them in %s, too", ErrShared, f[0], r.name)
			}
		}
	}
	return nil
}

// accountLines are the lines of a database with at least n fields.
func accountLines(file string, n int) iter.Seq[[]string] {
	return func(yield func([]string) bool) {
		for line := range strings.Lines(file) {
			if f := strings.Split(strings.TrimSpace(line), ":"); len(f) >= n && !strings.HasPrefix(f[0], "#") && !yield(f) {
				return
			}
		}
	}
}

func accountID(field string) (int, bool) {
	id, err := strconv.ParseUint(field, 10, 32)
	return int(id), err == nil
}
