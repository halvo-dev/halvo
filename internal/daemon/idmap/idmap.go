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
	if container.UID >= m.UIDSize || container.GID >= m.GIDSize || m.UIDBase < 1 || m.GIDBase < 1 {
		return IDs{}, ErrOutOfRange
	}
	return IDs{UID: m.UIDBase + container.UID, GID: m.GIDBase + container.GID}, nil
}
