//go:build linux

package docker

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// localLogBytes is the disk use of a container's log under Docker's local
// log driver. ContainerInspect reports no LogPath for that driver; its files
// are <DockerRootDir>/containers/<id>/local-logs/container.log and its
// compressed rotations, readable by root only. A directory without
// container.log is an error, so a wrong path never counts as a small log.
func localLogBytes(dockerRoot, id string) (int64, error) {
	if dockerRoot == "" || !filepath.IsAbs(dockerRoot) {
		return 0, fmt.Errorf("docker root dir %q is not absolute", dockerRoot)
	}
	root, err := os.OpenRoot(filepath.Join(dockerRoot, "containers", id, "local-logs"))
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	dir, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return 0, err
	}
	var size int64
	current := false
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "container.log") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return 0, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		current = current || entry.Name() == "container.log"
		size += info.Size()
	}
	if !current {
		return 0, fmt.Errorf("no container.log for container %s under %s", id, dockerRoot)
	}
	return size, nil
}

// TestLocalLogBytes pins where the log rotation test measures: the local log
// driver's directory, its current file and its rotations, nothing else.
func TestLocalLogBytes(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "containers", "c1", "local-logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := localLogBytes(root, "c1"); err == nil {
		t.Fatal("a directory without container.log must be an error")
	}
	for name, size := range map[string]int{"container.log": 3, "container.log.1.gz": 5, "container.log.2.gz": 7, "other": 11} {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "container.log.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := localLogBytes(root, "c1")
	if err != nil || got != 15 {
		t.Fatal(got, err)
	}
	if _, err = localLogBytes(root, "missing"); err == nil {
		t.Fatal("a missing container must be an error")
	}
	if _, err = localLogBytes("", "c1"); err == nil {
		t.Fatal("an empty Docker root (LogPath-style fallback to .) must be an error")
	}
	if _, err = localLogBytes("relative", "c1"); err == nil {
		t.Fatal("a relative Docker root must be an error")
	}
}
