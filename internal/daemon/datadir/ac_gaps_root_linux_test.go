//go:build linux && halvo_root

package datadir_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/roots"
	"github.com/halvo/halvo/internal/daemon/server"
	daemonsftp "github.com/halvo/halvo/internal/daemon/sftp"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
	clientsftp "github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

type gapNode struct {
	m        *datadir.Manager
	q        *quota.Manager
	db       *store.Store
	reg      *roots.Registry
	id, base string
	root     *fs.Root
}

type gapServers struct{ n *gapNode }

func (s gapServers) FileServer(context.Context, string) (server.FileServer, error) {
	return server.FileServer{Known: true, Provisioned: true, VolumeReady: true, DiskBytes: s.n.m.Applied(s.n.id), Generation: 1}, nil
}

type gapLayout struct{ base string }

func (l gapLayout) Ensure(context.Context, string) error { return nil }
func (l gapLayout) DataPath(id string) string            { return filepath.Join(l.base, id, "data") }
func (l gapLayout) RecoveryPath(id string) string        { return filepath.Join(l.base, id, "recovery") }

func gapMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newGapNode(t *testing.T, kind string, remap bool, limit int64, hook func(string) error) *gapNode {
	t.Helper()
	n := &gapNode{id: ids.New(ids.Server), base: filepath.Join(testfs.Filesystem(t, kind, 2<<30), "servers")}
	gapMust(t, os.Mkdir(n.base, 0o700))
	var err error
	n.db, err = store.Open(t.Context(), t.TempDir(), 1)
	gapMust(t, err)
	t.Cleanup(func() { _ = n.db.Close() })
	owner := idmap.IDs{UID: 100988, GID: 100988}
	n.q, _, err = quota.Detect(t.Context(), quota.Config{ServersDir: n.base, Store: n.db, Owner: owner, UsernsRemap: remap, ProjidPath: filepath.Join(t.TempDir(), "projid"), MinFreeBytes: 64 << 20, Hook: hook})
	gapMust(t, err)
	t.Cleanup(func() { _ = n.q.Close() })
	wantMode := quota.ModeProjectQuota
	if kind == testfs.Ext4NoProject {
		wantMode = quota.ModeMeasured
	} else if !remap {
		wantMode = quota.ModeProjectQuotaWithoutUserns
	}
	if n.q.Mode() != wantMode {
		t.Fatalf("fixture quota mode %v, want %v", n.q.Mode(), wantMode)
	}
	ledger := fs.NewLedger()
	n.m = datadir.New(datadir.Config{Quota: n.q, Store: n.db, ServersDir: n.base, Reserve: 64 << 20, Ledger: ledger})
	ledger.SetCommitments(n.base, n.m.Provider)
	gapMust(t, n.m.Create(t.Context(), n.id, limit, func() error { return nil }))
	t.Cleanup(func() { _ = unix.Unmount(n.q.Dir(n.id), unix.MNT_DETACH) })
	layout := gapLayout{n.base}
	gapMust(t, os.Mkdir(layout.DataPath(n.id), 0o750))
	gapMust(t, os.Chown(layout.DataPath(n.id), owner.UID, owner.GID))
	gapMust(t, os.Mkdir(layout.RecoveryPath(n.id), 0o700))
	n.reg = roots.New(roots.Config{Servers: gapServers{n}, Storage: n.m, Layout: layout, Manifest: n.db.Manifest(), Ledger: ledger, HostReserve: 64 << 20, Options: fs.Options{Owner: fs.Owner{UID: owner.UID, GID: owner.GID}, MinFreeBytes: 1}})
	t.Cleanup(n.reg.Close)
	var release func()
	n.root, release, err = n.reg.Acquire(t.Context(), n.id)
	gapMust(t, err)
	t.Cleanup(release)
	return n
}

type gapAuth struct{ id string }

func (a gapAuth) Authenticate(context.Context, daemonsftp.Credentials) (daemonsftp.Grant, error) {
	return daemonsftp.Grant{UserID: ids.New(ids.User), ServerID: a.id, Perms: daemonsftp.Perms{Read: true, ReadContent: true, Create: true, Update: true, Delete: true}, AuthenticatedAt: time.Now(), LeaseExpiresAt: time.Now().Add(time.Hour), AuthVersion: 1, GrantGeneration: 1, AuthMethod: daemonsftp.AuthPassword}, nil
}
func (a gapAuth) AuthenticateKey(context.Context, daemonsftp.KeyCredentials) (daemonsftp.Grant, error) {
	return daemonsftp.Grant{}, daemonsftp.ErrAuthFailed
}
func (a gapAuth) Renew(_ context.Context, leases []daemonsftp.Lease) ([]daemonsftp.Renewal, error) {
	var out []daemonsftp.Renewal
	for _, l := range leases {
		out = append(out, daemonsftp.Renewal{SessionID: l.SessionID, Valid: true, Perms: daemonsftp.Perms{Read: true, ReadContent: true, Create: true, Update: true, Delete: true}, LeaseExpiresAt: time.Now().Add(time.Hour)})
	}
	return out, nil
}
func (a gapAuth) Register(daemonsftp.SessionInfo) func() { return func() {} }
func (a gapAuth) Check(daemonsftp.SessionInfo) error     { return nil }

func gapSFTP(t *testing.T, n *gapNode) *clientsftp.Client {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	gapMust(t, err)
	signer, err := ssh.NewSignerFromKey(key)
	gapMust(t, err)
	a := gapAuth{n.id}
	srv, err := daemonsftp.New(daemonsftp.Config{HostKey: signer}, a, n.reg, n.reg, a)
	gapMust(t, err)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	gapMust(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() { cancel(); gapMust(t, <-done) })
	conn, err := ssh.Dial("tcp", ln.Addr().String(), &ssh.ClientConfig{User: "alice." + n.id, Auth: []ssh.AuthMethod{ssh.Password("disposable-test-password")}, HostKeyCallback: ssh.FixedHostKey(signer.PublicKey()), Timeout: time.Minute})
	gapMust(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	c, err := clientsftp.NewClient(conn)
	gapMust(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// AC: SPEC-0004 AC-57
func TestACLiveQuotaPolicyAcrossSFTPUpload(t *testing.T) {
	for _, initial := range []int64{datadir.Unlimited, 128 << 20} {
		t.Run(map[bool]string{true: "unlimited to limited", false: "finite shrink"}[initial == datadir.Unlimited], func(t *testing.T) {
			n := newGapNode(t, testfs.Ext4, true, initial, nil)
			c := gapSFTP(t, n)
			f, err := c.OpenFile("/upload", os.O_CREATE|os.O_WRONLY|os.O_TRUNC)
			gapMust(t, err)
			chunk := bytes.Repeat([]byte("x"), 1<<20)
			_, err = f.Write(chunk)
			gapMust(t, err)
			identity := n.m.Identity(n.id, initial)
			opens := n.reg.Opens.Load()
			gapMust(t, n.m.SetLimit(t.Context(), n.id, 16<<20))
			_, err = f.Write(chunk)
			gapMust(t, err) // the same active handle continues after the change
			// The active writer already reserved one 8 MiB window. Shrinking
			// below that window forces the next write's policy re-admission,
			// rather than depending on ext4's delayed-allocation heuristics.
			gapMust(t, n.m.SetLimit(t.Context(), n.id, 4<<20))
			if identity.Policy != n.m.Identity(n.id, 4<<20).Policy {
				t.Fatal("policy identity changed")
			}
			for range 32 {
				if _, err = f.Write(chunk); err != nil {
					break
				}
			}
			closeErr := f.Close()
			if err == nil {
				err = closeErr
			}
			if err == nil || !strings.Contains(err.Error(), "quota exceeded") {
				t.Fatalf("upload did not hit the live limit: %v", err)
			}
			if _, err = c.Stat("/upload"); !os.IsNotExist(err) {
				t.Fatalf("partial upload was published: %v", err)
			}
			if _, err = c.Stat("/"); err != nil {
				t.Fatalf("quota failure closed the SFTP session: %v", err)
			}
			if n.reg.Opens.Load() != opens {
				t.Fatal("quota update reopened the root")
			}
		})
	}
}

// AC: SPEC-0004 AC-11
func TestMeasuredReserveRejectsFileAndSFTPWrites(t *testing.T) {
	n := newGapNode(t, testfs.Ext4NoProject, true, 256<<20, nil)
	c := gapSFTP(t, n)
	var st unix.Statfs_t
	gapMust(t, unix.Statfs(n.base, &st))
	// Leave 32 MiB free, below the configured 64 MiB reserve. This file
	// models the container's residual ability to bypass daemon reservations.
	f, err := os.Create(filepath.Join(n.q.Dir(n.id), "container-fill"))
	gapMust(t, err)
	available := int64(st.Bavail) * st.Bsize //nolint:gosec // Bavail of the 256 MiB test filesystem fits int64
	_, err = io.CopyN(f, zeroReader{}, available-32<<20)
	gapMust(t, err)
	gapMust(t, f.Sync())
	gapMust(t, f.Close())
	err = n.root.Create(t.Context(), "api-upload", strings.NewReader("payload"), 7, 0)
	if !errors.Is(err, fs.ErrNoSpace) {
		t.Fatalf("File API stream ignored reserve: %v", err)
	}
	upload, err := c.OpenFile("/sftp-upload", os.O_CREATE|os.O_WRONLY|os.O_TRUNC)
	if err == nil {
		_, err = upload.Write([]byte("payload"))
		closeErr := upload.Close()
		if err == nil {
			err = closeErr
		}
	}
	if err == nil || !strings.Contains(err.Error(), "disk reserve exceeded") {
		t.Fatalf("SFTP ignored reserve: %v", err)
	}
	// A container still has free blocks: the residual is not represented as
	// a false hard quota guarantee for measured mode.
	gapMust(t, os.WriteFile(filepath.Join(n.q.Dir(n.id), "container-still-writes"), []byte("residual"), 0o600))
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// Partial evidence for SPEC-0004's repair criterion; TASK-0206 owns the
// missing SFTP server_busy mapping, so this is deliberately no AC reference.
func TestRepairGateReadOnlyAcquisitionAndWholeTree(t *testing.T) {
	entered, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	armed := false
	n := newGapNode(t, testfs.Ext4, false, 128<<20, func(step string) error {
		if armed && step == "attribute" {
			once.Do(func() { close(entered); <-proceed })
		}
		return nil
	})
	if n.m.Mode() != quota.ModeProjectQuotaWithoutUserns {
		t.Fatal("wrong quota mode", n.m.Mode())
	}
	gapMust(t, n.root.Create(t.Context(), "readable", strings.NewReader("read succeeds"), 13, 0))
	// Simulate a tenant's changed project attributes, including an entry
	// created immediately before the repair starts.
	gapMust(t, n.root.Mkdir(t.Context(), "late-entry", 0o750))
	gapMust(t, n.root.Create(t.Context(), "late-entry/file", strings.NewReader("late"), 4, 0))
	volume, err := fs.New(t.Context(), n.q.Dir(n.id), fs.Config{QuotaBytes: 128 << 20, Options: fs.Options{Owner: fs.Owner{UID: 100988, GID: 100988}, MinFreeBytes: 1}})
	gapMust(t, err)
	gapMust(t, volume.SetProjectTree(t.Context(), 0))
	gapMust(t, volume.Close(t.Context()))
	_, beforeLimit, err := n.q.Usage(t.Context(), n.id)
	gapMust(t, err)
	gapMust(t, n.m.Remount(t.Context(), n.id, 128<<20))
	if !n.m.RepairPending(n.id) {
		t.Fatal("startup did not record pending repair")
	}
	project, err := n.root.ProjectID()
	gapMust(t, err)
	if project != 0 {
		t.Fatal("Verify mutated project attributes")
	}
	_, limit, err := n.q.Usage(t.Context(), n.id)
	gapMust(t, err)
	if limit != beforeLimit {
		t.Fatal("Verify changed quota limit")
	}
	// A new acquisition and an SFTP login also leave IDs and limits alone.
	other, release, err := n.reg.Acquire(t.Context(), n.id)
	gapMust(t, err)
	release()
	_ = gapSFTP(t, n)
	project, err = other.ProjectID()
	gapMust(t, err)
	if project != 0 {
		t.Fatal("registry acquisition or SFTP login repaired the project")
	}
	armed = true
	repaired := make(chan error, 1)
	go func() { repaired <- n.m.Prepare(t.Context(), n.id, 128<<20) }()
	<-entered
	t.Cleanup(func() {
		select {
		case <-proceed:
		default:
			close(proceed)
		}
	})
	started := time.Now()
	fileErr := make(chan error, 1)
	go func() { fileErr <- n.root.Create(t.Context(), "api-upload", strings.NewReader("payload"), 7, 0) }()
	r, err := n.root.Open(t.Context(), "readable", 64)
	gapMust(t, err)
	data, err := io.ReadAll(r)
	gapMust(t, err)
	gapMust(t, r.Close())
	if string(data) != "read succeeds" {
		t.Fatal("read failed while repair gate held")
	}
	if err := <-fileErr; !errors.Is(err, fs.ErrBusy) {
		t.Fatalf("File API fs stream did not fail server_busy: %v", err)
	}
	if time.Since(started) < 10*time.Second {
		t.Fatal("writers did not wait the required ten seconds")
	}
	close(proceed)
	gapMust(t, <-repaired)
	if n.m.RepairPending(n.id) {
		t.Fatal("successful next start kept pending repair")
	}
	late, err := fs.New(t.Context(), filepath.Join(n.q.Dir(n.id), "data", "late-entry"), fs.Config{QuotaBytes: 128 << 20, Options: fs.Options{Owner: fs.Owner{UID: 100988, GID: 100988}, MinFreeBytes: 1}})
	gapMust(t, err)
	defer func() { _ = late.Close(context.Background()) }()
	project, err = late.ProjectID()
	gapMust(t, err)
	want, ok, err := n.db.Project(t.Context(), n.id)
	gapMust(t, err)
	if !ok || project != want {
		t.Fatal("whole-tree repair missed data directory", project, want)
	}
	// Starting again must repair even though the root itself verifies OK.
	gapMust(t, late.SetProjectTree(t.Context(), 0))
	gapMust(t, n.m.Prepare(t.Context(), n.id, 128<<20))
	project, err = late.ProjectID()
	gapMust(t, err)
	if project != want {
		t.Fatal("subsequent start did not reassign the whole tree")
	}
}
