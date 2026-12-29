package platform

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// The probe follows symlinks and reads a real file system.
//
// Task: TASK-0580 AC-01
func TestUseOf(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	use, err := useOf(alias)
	if err != nil || use.path != dir || use.total == 0 || use.used > use.total {
		t.Fatalf("use of %s = %+v, %v", alias, use, err)
	}
	if _, err := useOf(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing directory has a file system")
	}
}

// In the Docker image the root directory of the host counts, and a directory
// that the container does not have from the host is none of the node's disks.
//
// Task: TASK-0584 AC-02
// SPEC-0017 D14
func TestUseOnHost(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	own := hostRoot(true, os.Getpid())
	for _, path := range []string{"/", dir} {
		if use, err := useOnHost(own)(path); err != nil || use.path != path || use.total == 0 {
			t.Errorf("%s = %+v, %v", path, use, err)
		}
	}
	host := t.TempDir()
	if use, err := useOnHost(host)(dir); err == nil {
		t.Errorf("a directory the host does not have: %+v", use)
	}
	if err := os.MkdirAll(host+dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if use, err := useOnHost(host)(dir); err == nil {
		t.Errorf("another directory of this name: %+v", use)
	}
	if use, err := useOnHost(host)("/"); err != nil || use.path != "/" {
		t.Errorf("the root directory of the host: %+v, %v", use, err)
	}
}

// The mount table is the one of Docker's process. When it is gone, the disks are
// unknown and not those of the container.
//
// Task: TASK-0584 AC-02
// SPEC-0017 D14
func TestHostCollectorInTheImage(t *testing.T) {
	const none = 1 << 30 // above every PID
	f := newFakeHost(t)
	f.hostCollector = newHostCollector(config.Config{ServersDir: t.TempDir()}, "", true, func() {}, f.logger)
	f.fromContainer(os.Getpid())
	f.refreshDisks(t.Context())
	if len(f.node(t).GetDisks()) == 0 {
		t.Error("no disks")
	}
	f.hostCollector = newHostCollector(config.Config{ServersDir: t.TempDir()}, "", true, func() {}, f.logger)
	f.fromContainer(none)
	f.refreshDisks(t.Context())
	if got := disks(f.node(t)); len(got) != 0 {
		t.Errorf("disks without Docker's process: %q", got)
	}
	if m, err := f.mountinfo(); err == nil {
		_ = m.Close()
		t.Error("the mount table is not that of Docker's process")
	}
}
