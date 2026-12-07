//go:build linux && halvo_root

package sftp

import (
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/api"
	"github.com/halvo/halvo/internal/daemon/datadir"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/idmap"
	"github.com/halvo/halvo/internal/daemon/quota"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/roots"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/daemon/testfs"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
	"github.com/pkg/sftp"
	"golang.org/x/sys/unix"
)

// repairServer is the server-manager boundary: the server is already running
// when daemon-start storage verification discovers a deviation.
type repairServer struct{}

func (repairServer) FileServer(context.Context, string) (server.FileServer, error) {
	return server.FileServer{Known: true, Provisioned: true, VolumeReady: true, DiskBytes: 64 << 20, Generation: 1}, nil
}

// The fixture has already provisioned the D50 layout; acquisition must only
// inspect it, without moving entries or changing project attributes.
type repairLayout struct{ volume string }

func (repairLayout) Ensure(context.Context, string) error { return nil }
func (l repairLayout) DataPath(string) string             { return filepath.Join(l.volume, "data") }
func (l repairLayout) RecoveryPath(string) string         { return filepath.Join(l.volume, "recovery") }

// AC: SPEC-0004 AC-58
func TestRepairGateProtocolsRoot(t *testing.T) {
	for _, kind := range []string{testfs.XFS, testfs.Ext4} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			mount := testfs.Filesystem(t, kind, 0)
			servers := filepath.Join(mount, "servers")
			must(t, os.Mkdir(servers, 0700))
			db, err := store.Open(ctx, t.TempDir(), 1)
			must(t, err)
			t.Cleanup(func() { _ = db.Close() })
			var pause atomic.Bool
			var trees atomic.Int64
			entered, resume := make(chan struct{}), make(chan struct{})
			q, report, err := quota.Detect(ctx, quota.Config{ServersDir: servers, FirstID: 1000000, LastID: 1000099,
				Owner: idmap.IDs{UID: 1000, GID: 1000}, Store: db, ProjidPath: filepath.Join(t.TempDir(), "projid"), MinFreeBytes: 1,
				Hook: func(step string) error {
					if step == "attribute" && pause.Load() {
						close(entered)
						select {
						case <-resume:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					if step == "tree" {
						trees.Add(1)
					}
					return nil
				}})
			must(t, err)
			t.Cleanup(func() { _ = q.Close() })
			if report.Mode != quota.ModeProjectQuotaWithoutUserns || report.ProbeError != "" {
				t.Fatal(report)
			}
			id := ids.New(ids.Server)
			must(t, q.Provision(ctx, id, 64<<20))
			wantProject, ok, err := db.Project(ctx, id)
			must(t, err)
			if !ok || wantProject == 0 {
				t.Fatal("missing provisioned project")
			}
			volume := q.Dir(id)
			t.Cleanup(func() { _ = unix.Unmount(volume, unix.MNT_DETACH) })
			layout := repairLayout{volume: volume}
			for _, dir := range []string{layout.DataPath(id), layout.RecoveryPath(id)} {
				must(t, os.Mkdir(dir, 0700))
			}
			must(t, os.Chown(layout.DataPath(id), 1000, 1000))
			storage := datadir.New(datadir.Config{Quota: q, ServersDir: servers, Reserve: 1, Store: db})
			// A changed attribute at daemon start is reported, never repaired in place.
			volumeRoot, err := fs.New(ctx, volume, fs.Config{QuotaBytes: 64 << 20, Options: fs.Options{Owner: fs.Owner{UID: 1000, GID: 1000}, MinFreeBytes: 1}})
			must(t, err)
			must(t, volumeRoot.SetProjectTree(ctx, 0))
			must(t, volumeRoot.Close(ctx))
			must(t, storage.Remount(ctx, id, 64<<20))
			if !storage.RepairPending(id) {
				t.Fatal("missing pending repair")
			}
			pending, err := db.QuotaRepairs(ctx)
			must(t, err)
			if !strings.Contains(pending[id], "attribute_missing") {
				t.Fatal(pending)
			}
			reg := roots.New(roots.Config{Servers: repairServer{}, Storage: storage, Layout: layout,
				Options: fs.Options{Owner: fs.Owner{UID: 1000, GID: 1000}, MinFreeBytes: 1}, Manifest: db.Manifest()})
			t.Cleanup(reg.Close)
			r, release, err := reg.Acquire(ctx, id)
			must(t, err)
			defer release()
			project, err := r.ProjectID()
			must(t, err)
			must(t, r.Create(ctx, "readable", strings.NewReader("read stays available"), 20, 0))
			h := newHarness(t, 0, func(_ *Config, h *harness) {
				must(t, h.roots.root.Close(ctx))
				h.roots.root, h.dir, h.serverID = r, layout.DataPath(id), id
			})
			// Use the production root registry for SFTP login and all File API requests.
			h.srv.roots = reg
			_, client := h.sftpClient()
			status, err := q.Verify(ctx, id, 64<<20)
			must(t, err)
			_, limit, err := q.Usage(ctx, id)
			must(t, err)
			after, err := r.ProjectID()
			must(t, err)
			if status.OK || limit != 64<<20 || after != project || project != 0 || trees.Load() != 0 {
				t.Fatal("Verify/acquisition/login mutated storage", status, limit, after, trees.Load())
			}
			// The stopped server's next start repairs the pending attribute.
			must(t, storage.Prepare(ctx, id, 64<<20))
			if storage.RepairPending(id) || trees.Load() != 1 {
				t.Fatal("next start did not repair")
			}
			// Start a real upload before the next repair takes the gate.
			upload, err := client.Create("/upload")
			must(t, err)
			_, err = upload.Write([]byte("first chunk"))
			must(t, err)
			// pkg/sftp preserves response order within a connection. A second
			// session proves reads proceed independently of the blocked writer.
			_, readClient := h.sftpClient()
			read, err := readClient.Open("/readable")
			must(t, err)
			body := &repairBody{ctx: ctx, ready: make(chan struct{}), next: make(chan struct{}), resumed: make(chan time.Time, 1)}
			files := repairFileAPI(t, db, reg, id, h.userID, body)
			apiDone := make(chan *httptest.ResponseRecorder, 1)
			apiWait := make(chan time.Duration, 1)
			go func() {
				res := files()
				apiDone <- res
				select {
				case at := <-body.resumed:
					apiWait <- time.Since(at)
				case <-ctx.Done():
				}
			}()
			select {
			case <-body.ready: // First HTTP chunk reached fs; the next read waits for the test.
			case res := <-apiDone:
				t.Fatalf("HTTP upload ended before streaming: %d %s", res.Code, res.Body.String())
			}
			// A directory and child created immediately before the gate have a
			// wrong project, even though earlier starts repaired the tree.
			must(t, r.Mkdir(ctx, "late", 0))
			must(t, r.Create(ctx, "late/child", strings.NewReader("x"), 1, 0))
			volumeRoot, err = fs.New(ctx, volume, fs.Config{QuotaBytes: 64 << 20, Options: fs.Options{Owner: fs.Owner{UID: 1000, GID: 1000}, MinFreeBytes: 1}})
			must(t, err)
			must(t, volumeRoot.SetProjectTree(ctx, 0))
			must(t, volumeRoot.Close(ctx))
			must(t, storage.Remount(ctx, id, 64<<20))
			after, err = r.ProjectID()
			must(t, err)
			if !storage.RepairPending(id) || after != 0 || trees.Load() != 1 {
				t.Fatal("daemon-start verification changed the deviating attribute")
			}
			started := time.Now()
			pause.Store(true)
			repaired := make(chan error, 1)
			go func() { repaired <- storage.Prepare(ctx, id, 64<<20) }()
			select {
			case <-entered: // Inside the real exclusive RepairGate, before its tree pass.
			case err := <-repaired:
				t.Fatalf("repair ended before acquiring the test barrier: %v", err)
			}
			defer func() {
				if pause.Swap(false) {
					close(resume)
					if err := <-repaired; err != nil {
						t.Errorf("repair cleanup: %v", err)
					}
				}
			}()
			close(body.next)
			sftpDone := make(chan error, 1)
			go func() {
				// The pipe can acknowledge one chunk before fs checks its result;
				// the following WRITE must observe the same sticky busy failure.
				_, e := upload.Write([]byte("second chunk"))
				if e == nil {
					_, e = upload.Write([]byte("third chunk"))
				}
				sftpDone <- e
			}()
			content, err := io.ReadAll(read)
			must(t, err)
			must(t, read.Close())
			if string(content) != "read stays available" {
				t.Fatal(string(content))
			}
			if time.Since(started) >= 10*time.Second {
				t.Fatal("read waited for repair")
			}
			err = <-sftpDone
			var st *sftp.StatusError
			if !errors.As(err, &st) || st.Code != uint32(sftp.ErrSSHFxFailure) || st.Error() != `sftp: "server_busy" (SSH_FX_FAILURE)` {
				t.Fatalf("SFTP busy response: %v", err)
			}
			if elapsed := time.Since(started); elapsed < 10*time.Second || elapsed > 20*time.Second {
				t.Fatal("SFTP wait", elapsed)
			}
			res := <-apiDone
			if elapsed := <-apiWait; elapsed < 10*time.Second || elapsed > 20*time.Second {
				t.Fatal("File API wait", elapsed)
			}
			if res.Code != http.StatusConflict || res.Header().Get("Retry-After") != "10" || !strings.Contains(res.Body.String(), "urn:halvo:problem:server_busy") {
				t.Fatal("File API busy response", res.Code, res.Header(), res.Body.String())
			}
			_ = upload.Close()
			pause.Store(false)
			close(resume)
			must(t, <-repaired)
			if trees.Load() != 2 {
				t.Fatal("whole-tree pass missing", trees.Load())
			}
			late, err := fs.New(ctx, filepath.Join(layout.DataPath(id), "late"), fs.Config{QuotaBytes: 64 << 20, Options: fs.Options{Owner: fs.Owner{UID: 1000, GID: 1000}, MinFreeBytes: 1}})
			must(t, err)
			lateProject, err := late.ProjectID()
			must(t, err)
			must(t, late.Close(ctx))
			if lateProject != wantProject {
				t.Fatal("late entry not reassigned", lateProject, wantProject)
			}
			// Even with no deviations, every subsequent no-userns start repairs.
			must(t, storage.Prepare(ctx, id, 64<<20))
			if trees.Load() != 3 {
				t.Fatal("unconditional repair missing")
			}
		})
	}
}

// repairBody pauses an active HTTP upload between its first and second bytes.
// The second Read happens only after fs has written the first byte.
type repairBody struct {
	ctx         context.Context
	ready, next chan struct{}
	reads       int
	resumed     chan time.Time
	source      io.ReadCloser
}

func (b *repairBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	b.reads++
	switch b.reads {
	case 1:
		return b.source.Read(p[:1])
	case 2:
		close(b.ready)
		select {
		case <-b.next:
		case <-b.ctx.Done():
			return 0, b.ctx.Err()
		}
		b.resumed <- time.Now()
		return b.source.Read(p[:1])
	default:
		return 0, io.EOF
	}
}

func (b *repairBody) Close() error { return b.source.Close() }

func repairFileAPI(t *testing.T, db *store.Store, reg *roots.Registry, serverID, userID string, body *repairBody) func() *httptest.ResponseRecorder {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	must(t, err)
	nodeID := ids.New(ids.Node)
	verifier, err := tokens.NewDataPathVerifier(nodeID, tokens.KeySet{"test": pub}, nil)
	must(t, err)
	signer, err := tokens.NewDataPathSigner("test", secret.FromBytes(key))
	must(t, err)
	token, _, err := signer.Sign(tokens.DataPathRequest{NodeID: nodeID, ServerID: serverID, UserID: userID,
		Scope: tokens.ScopeFilesWrite, Perms: []string{tokens.PermFilesCreate, tokens.PermFilesUpdate}, AuthVersion: 1, GrantGeneration: 1}, time.Now())
	must(t, err)
	authority, err := revocation.New(t.Context(), db, nil)
	must(t, err)
	authority.HelloApplied()
	t.Cleanup(authority.Close)
	handler := api.Handler(api.NewConsole(verifier, nil, "https://panel.example"), &api.Files{Roots: reg, Authority: authority, Verifier: verifier, Origin: "https://panel.example"})
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body.source, r.Body = r.Body, body
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, httpServer.URL+"/api/servers/"+serverID+"/fs/content?path=api-write&mode=create", strings.NewReader("ab"))
	must(t, err)
	req.Header.Set("Authorization", "Bearer "+token.Reveal())
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Origin", "https://panel.example")
	return func() *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		response, err := httpServer.Client().Do(req)
		if err != nil {
			res.WriteHeader(http.StatusInternalServerError)
			_, _ = res.WriteString(err.Error())
			return res
		}
		defer func() { _ = response.Body.Close() }()
		for key, values := range response.Header {
			res.Header()[key] = values
		}
		res.WriteHeader(response.StatusCode)
		_, _ = io.Copy(res, response.Body)
		return res
	}
}
