// Package cgroup keeps the cgroup of a container in one state: it belongs to
// root and has no cgroups below it (cgroup v2 only).
package cgroup

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Root is the cgroup v2 mount of the host.
const Root = "/sys/fs/cgroup"

// maxProcFile bounds the files of /proc/<pid>.
const maxProcFile = 64 << 10

var (
	// ErrPath is a process that is not in the cgroup of the container.
	ErrPath = errors.New("cgroup: the process is not in the cgroup of the container")
	// ErrUnsupported is a host without cgroup v2.
	ErrUnsupported = errors.New("cgroup: not supported on this host")
	// ErrOccupied means that there are cgroups below the container's.
	ErrOccupied = errors.New("cgroup: there are cgroups below the one of the container")
)

// Dir is the directory of a container's cgroup, read from the content of
// /proc/<pid>/cgroup of one of its processes. The runtime names it after the
// full container ID; what follows that component is cut off.
func Dir(procCgroup []byte, containerID string) (string, error) {
	if len(procCgroup) > maxProcFile || len(containerID) != 64 || strings.Trim(containerID, "0123456789abcdef") != "" {
		return "", ErrPath
	}
	for line := range strings.Lines(string(procCgroup)) {
		rel, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "0::/")
		if !ok {
			continue
		}
		dir := Root
		for name := range strings.SplitSeq(rel, "/") {
			if name == "" || name == "." || name == ".." {
				return "", ErrPath
			}
			dir = filepath.Join(dir, name)
			if name == containerID || strings.HasSuffix(name, "-"+containerID+".scope") {
				return dir, nil
			}
		}
		return "", ErrPath
	}
	return "", ErrPath
}

// Path is the directory of a container's cgroup, found through one of its
// processes on this host.
func Path(pid int, containerID string) (string, error) {
	if pid <= 0 {
		return "", ErrPath
	}
	// The open directory stays the one of this process.
	proc, err := os.OpenRoot("/proc/" + strconv.Itoa(pid))
	if err != nil {
		return "", err
	}
	defer func() { _ = proc.Close() }()
	return dirFrom(func(name string) ([]byte, error) {
		f, err := proc.Open(name)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		return io.ReadAll(io.LimitReader(f, maxProcFile+1))
	}, containerID)
}

// dirFrom is Dir for a process whose files in /proc read returns.
func dirFrom(read func(name string) ([]byte, error), containerID string) (string, error) {
	b, err := read("cgroup")
	if err == nil {
		return Dir(b, containerID)
	}
	if !errors.Is(err, syscall.ENAMETOOLONG) {
		return "", err
	}
	// Kernels before 6.8 do not show a path of more than 4096 bytes. The
	// container's mount of its cgroup has the same beginning.
	if b, err = read("mountinfo"); err != nil {
		return "", err
	}
	for line := range strings.Lines(string(b)) {
		mount, fs, _ := strings.Cut(line, " - ")
		if f := strings.Fields(mount); len(f) >= 5 && f[4] == Root && strings.HasPrefix(fs, "cgroup2 ") {
			return Dir([]byte("0::"+f[3]+"\n"), containerID)
		}
	}
	return "", ErrPath
}
