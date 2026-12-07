//go:build linux || darwin

package sftp

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// TestAttackDenylistSFTP: every SFTP operation on a denied path is refused
// with "permission denied", and SFTP never bypasses the list, even when the
// daemon's context carries the File API bypass (SPEC-0014 D15, D36, AC-03;
// T-R02).
// AC: SPEC-0014 AC-03
func TestAttackDenylistSFTP(t *testing.T) {
	for name, opts := range map[string][]option{
		"plain": nil,
		// A bypass context reaching Serve must not lift the list.
		"bypass context": {withServeContext(fs.BypassDenylist)},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 0, opts...)
			for _, d := range []string{"config", "keys", "data", "data/inner", "empty-locked"} {
				must(t, os.Mkdir(filepath.Join(h.dir, d), 0o700))
			}
			h.put("config/secret.yml", "secret")
			h.put("config/ok.yml", "ok")
			h.put("keys/id", "key")
			h.put("data/inner/token.txt", "token")
			d, err := fs.CompileDenylist([]string{"config/secret.yml", "keys/", "token.txt", "/empty-locked/", "*.jar"})
			must(t, err)
			h.deny.Set(d)
			_, c := h.sftpClient()

			_, err = c.Open("/config/secret.yml")
			wantCode(t, "open read", err, codePermission)
			_, err = c.Open("/keys/id")
			wantCode(t, "open below a denied directory", err, codePermission)
			_, err = c.OpenFile("/config/secret.yml", os.O_WRONLY|os.O_TRUNC)
			wantCode(t, "open write existing", err, codePermission)
			_, err = c.OpenFile("/config/secret.yml", os.O_WRONLY|os.O_APPEND)
			wantCode(t, "open append", err, codePermission)
			_, err = c.Create("/plugins.jar")
			wantCode(t, "create", err, codePermission)
			_, err = c.ReadDir("/keys")
			wantCode(t, "readdir", err, codePermission)
			wantCode(t, "mkdir", c.Mkdir("/keys/sub"), codePermission)
			wantCode(t, "rename source", c.Rename("/config/secret.yml", "/config/x.yml"), codePermission)
			wantCode(t, "rename target", c.Rename("/config/ok.yml", "/data/token.txt"), codePermission)
			wantCode(t, "rename a directory holding a denied file", c.Rename("/config", "/settings"), codePermission)
			wantCode(t, "rename a denied directory", c.Rename("/keys", "/public"), codePermission)
			wantCode(t, "posix-rename", c.PosixRename("/data", "/archive"), codePermission)
			wantCode(t, "remove", c.Remove("/config/secret.yml"), codePermission)
			wantCode(t, "rmdir", c.RemoveDirectory("/empty-locked"), codePermission)
			wantCode(t, "chmod", c.Chmod("/config/secret.yml", 0o644), codePermission)
			wantCode(t, "chmod directory", c.Chmod("/keys", 0o755), codePermission)
			if h.read("config/secret.yml") != "secret" || h.read("keys/id") != "key" || h.read("data/inner/token.txt") != "token" {
				t.Fatal("a denied file changed")
			}
			for _, p := range []string{"config/x.yml", "settings", "public", "archive", "plugins.jar", "keys/sub"} {
				if _, err := os.Lstat(filepath.Join(h.dir, p)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal(p, "exists:", err)
				}
			}
			// Metadata stays visible; allowed neighbors work.
			if _, err := c.Stat("/config/secret.yml"); err != nil {
				t.Fatal(err)
			}
			f, err := c.Open("/config/ok.yml")
			must(t, err)
			b, err := io.ReadAll(f)
			must(t, err)
			must(t, f.Close())
			if string(b) != "ok" {
				t.Fatal(string(b))
			}
			w, err := c.Create("/notes.txt")
			must(t, err)
			_, err = w.Write([]byte("fine"))
			must(t, err)
			must(t, w.Close())
			if h.read("notes.txt") != "fine" {
				t.Fatal(h.read("notes.txt"))
			}
			// A live swap applies to the next operation (D16).
			h.deny.Set(nil)
			f, err = c.Open("/config/secret.yml")
			must(t, err)
			must(t, f.Close())
			h.deny.Set(d)
			_, err = c.Open("/config/secret.yml")
			wantCode(t, "open after the swap", err, codePermission)
		})
	}
}

// TestAttackDenylistSFTPReopen (review H1): a root the registry re-opens for
// the server shares the server's DenylistSource, so SFTP keeps refusing;
// a root whose source is still pending refuses every open.
func TestAttackDenylistSFTPReopen(t *testing.T) {
	h := newHarness(t, 0)
	h.put("secret.yml", "secret")
	h.put("ok.yml", "ok")
	d, err := fs.CompileDenylist([]string{"secret.yml"})
	must(t, err)
	h.deny.Set(d)
	reopen := func(src *fs.DenylistSource) {
		t.Helper()
		h.roots.mu.Lock()
		defer h.roots.mu.Unlock()
		must(t, h.roots.root.Close(context.Background()))
		root, err := fs.New(context.Background(), h.dir, fs.Config{QuotaBytes: 64 << 20, Options: fs.Options{MinFreeBytes: 1, Owner: owner()}, TempManifest: h.man, RootID: h.serverID, RecoveryDir: h.area, Denylist: src})
		must(t, err)
		h.roots.root = root
	}
	reopen(h.deny) // an idle close or a generation retire, then a new session
	_, c := h.sftpClient()
	_, err = c.Open("/secret.yml")
	wantCode(t, "open on the re-opened root", err, codePermission)
	f, err := c.Open("/ok.yml")
	must(t, err)
	must(t, f.Close())

	reopen(fs.NewDenylistSource()) // the daemon restarted, the list is not loaded yet
	_, c = h.sftpClient()
	_, err = c.Open("/ok.yml")
	wantCode(t, "open while the list is pending", err, codePermission)
	_, err = c.Create("/new.txt")
	wantCode(t, "create while the list is pending", err, codePermission)
	if _, err := os.Lstat(filepath.Join(h.dir, "new.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a pending root created a file:", err)
	}
}
