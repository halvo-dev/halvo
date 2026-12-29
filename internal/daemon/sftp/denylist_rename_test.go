//go:build linux || darwin

package sftp

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// TestAttackUploadWhileItsFolderIsRenamed: an upload that is open while its
// folder gets a denied name leaves no file there.
// Task: TASK-0694 AC-01 (T-R02)
func TestAttackUploadWhileItsFolderIsRenamed(t *testing.T) {
	h := newHarness(t, 0)
	d, err := fs.CompileDenylist([]string{"/cfg/secret.yml"})
	must(t, err)
	h.deny.Set(d)
	must(t, os.Mkdir(filepath.Join(h.dir, "x"), 0o750))
	_, c := h.sftpClient()
	if _, err := c.Create("/cfg/secret.yml"); err == nil {
		t.Fatal("the name is not denied")
	}
	f, err := c.Create("/x/secret.yml")
	must(t, err)
	_, err = f.Write([]byte("mine"))
	must(t, err)
	must(t, c.Rename("/x", "/cfg"))
	wantCode(t, "close", f.Close(), codeNoSuchFile)
	if _, err := os.Lstat(filepath.Join(h.dir, "cfg", "secret.yml")); !os.IsNotExist(err) {
		t.Errorf("denied file: %v", err)
	}
	h.wantClean()
}
