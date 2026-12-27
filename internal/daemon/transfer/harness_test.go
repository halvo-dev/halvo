//go:build linux || darwin

package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
	"golang.org/x/sys/unix"
)

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func owner() fs.Owner {
	uid, gid := unix.Geteuid(), unix.Getegid()
	if uid == 0 || gid == 0 {
		return fs.Owner{UID: 1000, GID: 1000}
	}
	return fs.Owner{UID: uid, GID: gid}
}

// node is one daemon's storage: data directories <dir>/<id>/data with the
// recovery area <dir>/<id>/recovery, repositories <dir>/repos/<id>, one
// ledger, gates per identity and the local store.
type node struct {
	t       testing.TB
	dir     string
	db      *store.Store
	ledger  *fs.Ledger
	mu      sync.Mutex
	gates   map[string]*fs.RepairGate
	checks  []string
	checkFn func(id string, password secret.Secret) error
	maxRepo int64
	// repos replaces the fixture repositories (the daemon's backup service).
	repos Repositories
	// repoReserveFn refuses a repository reservation when it returns an
	// error; repoHolds are the repository reservations (D47(3)), repoFunded
	// their sizes, binds the Bind calls.
	repoReserveFn func(bytes int64) error
	repoHolds     []*fs.Reservation
	repoFunded    []int64
	repoReleased  int
	repoLeft      []int64 // a repository reservation's bytes when released
	binds         []string
	// holdFn replaces the granted hold; the counters are of granted and ended holds.
	holdFn                   func(ctx context.Context, id string) (func(), error)
	holdsGranted, holdsEnded int
	// reserveFn refuses a data reservation when it returns an error; holds
	// are the reservations made through storage (D30 re-admission).
	reserveFn func(bytes int64) error
	holds     []*fs.Reservation
	svc       *Service
	peer      func(ctx context.Context, url string, spki []byte) (Doer, error)
}

func newNode(t testing.TB) *node {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), filepath.Join(dir, "state"), 1)
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	n := &node{t: t, dir: dir, db: db, ledger: fs.NewLedger(), gates: map[string]*fs.RepairGate{}, maxRepo: 1 << 30}
	n.restart()
	return n
}

// restart replaces the service (a daemon restart: the store stays).
func (n *node) restart() {
	n.t.Helper()
	if n.svc != nil {
		n.svc.Close()
	}
	n.mu.Lock()
	n.gates = map[string]*fs.RepairGate{}
	n.mu.Unlock()
	var repos Repositories = repositories{n}
	if n.repos != nil {
		repos = n.repos
	}
	svc, err := New(Options{Store: n.db, Storage: storage{n}, Repositories: repos, Peer: func(ctx context.Context, url string, spki []byte) (Doer, error) {
		if n.peer == nil {
			return nil, errors.New("no peer")
		}
		return n.peer(ctx, url, spki)
	}, Limits: fs.RestoreLimits{IdleTimeout: 10 * time.Second}})
	must(n.t, err)
	n.svc = svc
}

func (n *node) dataDir(id string) string { return filepath.Join(n.dir, id, "data") }

func (n *node) gate(id string) *fs.RepairGate {
	n.mu.Lock()
	defer n.mu.Unlock()
	g := n.gates[id]
	if g == nil {
		g = fs.NewRepairGate()
		n.gates[id] = g
	}
	return g
}

func (n *node) open(ctx context.Context, dir, area, id string, limit int64, gate *fs.RepairGate) (*fs.Root, error) {
	cfg := fs.Config{QuotaBytes: limit, Gate: gate, Ledger: n.ledger, HostReserveBytes: 1, Options: fs.Options{MinFreeBytes: 1, Owner: owner()}, TempManifest: n.db.Manifest(), RootID: id, RecoveryDir: area}
	if limit <= 0 {
		cfg.QuotaBytes, cfg.HostAccount = fs.NoQuota, true
	}
	return fs.New(ctx, dir, cfg)
}

type storage struct{ n *node }

func (s storage) Provision(_ context.Context, id string, _ int64) error {
	if err := os.MkdirAll(s.n.dataDir(id), 0700); err != nil {
		return err
	}
	return os.MkdirAll(filepath.Join(s.n.dir, id, "recovery"), 0700)
}
func (s storage) Exists(id string) (bool, error) {
	_, err := os.Lstat(filepath.Join(s.n.dir, id))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
func (s storage) OpenRoot(ctx context.Context, id string, limit int64) (*fs.Root, error) {
	return s.n.open(ctx, s.n.dataDir(id), filepath.Join(s.n.dir, id, "recovery"), id, limit, s.n.gate(id))
}
func (s storage) Gate(id string, _ int64) *fs.RepairGate { return s.n.gate(id) }
func (s storage) Reserve(ctx context.Context, bytes int64) (*fs.Reservation, error) {
	s.n.mu.Lock()
	fn := s.n.reserveFn
	s.n.mu.Unlock()
	if fn != nil {
		if err := fn(bytes); err != nil {
			return nil, err
		}
	}
	r, err := s.n.ledger.Reserve(ctx, s.n.dir, 1, bytes)
	if err == nil {
		s.n.mu.Lock()
		s.n.holds = append(s.n.holds, r)
		s.n.mu.Unlock()
	}
	return r, err
}

// held is the bytes of the data reservations still held.
func (n *node) held() int64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	var sum int64
	for _, r := range n.holds {
		sum += r.Bytes()
	}
	return sum
}

type repositories struct{ n *node }

func (r repositories) path(id string) string { return filepath.Join(r.n.dir, "repos", id) }
func (r repositories) Exists(id string) (bool, error) {
	_, err := os.Lstat(r.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
func (r repositories) MaxBytes(context.Context) (int64, error) { return r.n.maxRepo, nil }
func (r repositories) Provision(_ context.Context, id string, _ int64) error {
	if err := os.MkdirAll(r.path(id), 0700); err != nil {
		return err
	}
	return os.MkdirAll(r.path(id)+".recovery", 0700)
}
func (r repositories) OpenRoot(ctx context.Context, id string, limit int64) (*fs.Root, *fs.RepairGate, error) {
	g := r.n.gate("repo:" + id)
	root, err := r.n.open(ctx, r.path(id), r.path(id)+".recovery", id, limit, g)
	return root, g, err
}

// CheckLayout allows the fixture layout (config, data/…) and refuses any
// other top-level name.
func (r repositories) CheckLayout(_ context.Context, id string) error {
	entries, err := os.ReadDir(r.path(id))
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != "config" && e.Name() != "data" {
			return errors.New("not a restic layout")
		}
	}
	return nil
}
func (r repositories) Check(_ context.Context, _, id string, password secret.Secret) error {
	r.n.mu.Lock()
	r.n.checks = append(r.n.checks, id+":"+password.Reveal())
	fn := r.n.checkFn
	r.n.mu.Unlock()
	if fn != nil {
		return fn(id, password)
	}
	return nil
}
func (r repositories) Reserve(ctx context.Context, bytes int64) (*fs.Reservation, func(), error) {
	r.n.mu.Lock()
	fn := r.n.repoReserveFn
	r.n.mu.Unlock()
	if fn != nil {
		if err := fn(bytes); err != nil {
			return nil, nil, err
		}
	}
	h, err := r.n.ledger.Reserve(ctx, filepath.Join(r.n.dir, "repos"), 1, bytes)
	if err != nil {
		return nil, nil, err
	}
	r.n.mu.Lock()
	r.n.repoHolds, r.n.repoFunded = append(r.n.repoHolds, h), append(r.n.repoFunded, bytes)
	r.n.mu.Unlock()
	return h, sync.OnceFunc(func() {
		left := h.Bytes()
		h.Release()
		r.n.mu.Lock()
		r.n.repoReleased++
		r.n.repoLeft = append(r.n.repoLeft, left)
		r.n.mu.Unlock()
	}), nil
}

// Hold grants the repository hold, or asks holdFn.
func (r repositories) Hold(ctx context.Context, id string) (func(), error) {
	r.n.mu.Lock()
	fn := r.n.holdFn
	r.n.mu.Unlock()
	release := func() {}
	if fn != nil {
		var err error
		if release, err = fn(ctx, id); err != nil {
			return nil, err
		}
	}
	r.n.mu.Lock()
	r.n.holdsGranted++
	r.n.mu.Unlock()
	return func() {
		release()
		r.n.mu.Lock()
		r.n.holdsEnded++
		r.n.mu.Unlock()
	}, nil
}

// repoHoldState is the number of granted and of ended repository holds.
func (n *node) repoHoldState() [2]int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return [2]int{n.holdsGranted, n.holdsEnded}
}

func (r repositories) Bind(_ context.Context, id string, limit int64) error {
	r.n.mu.Lock()
	r.n.binds = append(r.n.binds, fmt.Sprintf("%s:%d", id, limit))
	r.n.mu.Unlock()
	return nil
}

// repoHeld is the bytes of the repository reservations still held.
func (n *node) repoHeld() int64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	var sum int64
	for _, r := range n.repoHolds {
		sum += r.Bytes()
	}
	return sum
}

func (r repositories) Remove(_ context.Context, id string) error {
	_ = os.RemoveAll(r.path(id) + ".recovery")
	return os.RemoveAll(r.path(id))
}

// peerServer is the target's data path: a TLS server whose handler hands the
// body to the target service, as the streamTransfer endpoint does after the
// token check.
type peerServer struct {
	srv      *httptest.Server
	spki     []byte
	requests int
	mu       sync.Mutex
}

func newPeerServer(t testing.TB, target *node) *peerServer {
	t.Helper()
	p := &peerServer{}
	p.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.requests++
		p.mu.Unlock()
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/transfers/"), "/stream")
		if err := target.svc.Receive(r.Context(), id, r.Body, nil); err != nil {
			var se StreamError
			code := "internal"
			if errors.As(err, &se) {
				code = se.Code
			}
			status := map[string]int{"validation_failed": 422, "transfer_verification_failed": 422, "transfer_target_insufficient": 507, "conflict": 409, "token_invalid": 401}[code]
			if status == 0 {
				status = 422
			}
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"code":%q}`, code)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	p.srv.StartTLS()
	t.Cleanup(p.srv.Close)
	p.spki = spkiOf(p.srv.Certificate())
	return p
}

func spkiOf(c *x509.Certificate) []byte {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return sum[:]
}

// pinnedClient is the test stand-in for safehttp.PinnedPeer (which refuses
// loopback): it trusts no CA and accepts exactly the pinned leaf key before
// any request byte is sent.
type pinnedClient struct{ c *http.Client }

func (p pinnedClient) Do(r *http.Request) (*http.Response, error) { return p.c.Do(r) }
func (p pinnedClient) CloseIdleConnections()                      { p.c.CloseIdleConnections() }

func pinnedPeer(_ context.Context, _ string, spki []byte) (Doer, error) {
	pin := bytes.Clone(spki)
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error { //nolint:gosec // the pin is the identity, as safehttp.PinnedPeer
		if len(cs.PeerCertificates) == 0 || !bytes.Equal(spkiOf(cs.PeerCertificates[0]), pin) {
			return safehttp.ErrPeerKeyMismatch
		}
		return nil
	}}}
	return pinnedClient{c: &http.Client{Transport: tr}}, nil
}

// fixture is a source and a target node with one server.
type fixture struct {
	src, dst   *node
	peer       *peerServer
	serverID   string
	transferID string
	repoID     string
	limit      int64
}

func newFixture(t testing.TB) *fixture {
	t.Helper()
	f := &fixture{src: newNode(t), dst: newNode(t), serverID: ids.New(ids.Server), transferID: ids.New(ids.Transfer), repoID: ids.New(ids.BackupRepository), limit: 256 << 20}
	f.peer = newPeerServer(t, f.dst)
	f.src.peer = pinnedPeer
	must(t, storage{f.src}.Provision(context.Background(), f.serverID, f.limit))
	return f
}

// tree writes a server tree on the source.
func (f *fixture) tree(t testing.TB) {
	t.Helper()
	dir := f.src.dataDir(f.serverID)
	must(t, os.MkdirAll(filepath.Join(dir, "world/region"), 0750))
	must(t, os.WriteFile(filepath.Join(dir, "world/region/r.0.0.mca"), bytes.Repeat([]byte("chunk"), 100000), 0640)) //nolint:gosec // fixture
	must(t, os.WriteFile(filepath.Join(dir, "server.properties"), []byte("motd=hello\n"), 0600))
	must(t, os.Symlink("region/r.0.0.mca", filepath.Join(dir, "world/latest")))
	must(t, os.Symlink("/etc/passwd", filepath.Join(dir, "absolute")))
	must(t, unix.Mkfifo(filepath.Join(dir, "fifo"), 0600))
}

// repository writes a node-local repository on the source.
func (f *fixture) repository(t testing.TB, size int) {
	t.Helper()
	dir := repositories{f.src}.path(f.repoID)
	must(t, os.MkdirAll(filepath.Join(dir, "data/00"), 0700))
	must(t, os.MkdirAll(dir+".recovery", 0700))
	must(t, os.WriteFile(filepath.Join(dir, "config"), []byte("restic-config"), 0600))
	must(t, os.WriteFile(filepath.Join(dir, "data/00/pack"), bytes.Repeat([]byte{7}, size), 0600))
}

func (f *fixture) prepare(attempt uint32, expected uint64, repo bool) *daemonv1.PrepareTransferIn {
	p := &daemonv1.PrepareTransferIn{TransferId: f.transferID, Attempt: attempt, ExpectedBytes: expected, SourceNodeId: ids.New(ids.Node), TokenJti: fmt.Sprintf("jti-%d", attempt),
		ServerSpec: &daemonv1.ServerSpec{ServerId: f.serverID, Generation: 3, Limits: &daemonv1.ServerLimits{DiskBytes: uint64(f.limit)}}} //nolint:gosec // positive fixture limit
	if repo {
		p.TakeNodeLocalRepository, p.RepositoryId, p.ExpectedRepositoryBytes = true, f.repoID, 1<<20
		p.Repository = &daemonv1.RepositoryAccess{RepositoryId: f.repoID, Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL, Password: "repo-key"}
	}
	return p
}

func (f *fixture) out(attempt uint32, spki []byte, repo bool) *daemonv1.TransferOut {
	o := &daemonv1.TransferOut{TransferId: f.transferID, Attempt: attempt, ServerId: f.serverID, TargetNodeId: ids.New(ids.Node), TargetUrl: f.peer.srv.URL, TargetSpkiSha256: spki, Token: "token"}
	if repo {
		o.TakeNodeLocalRepository, o.RepositoryId = true, f.repoID
	}
	return o
}

func command(action string, deadline time.Duration) *store.Command {
	now := time.Now()
	return &store.Command{ID: ids.New(ids.Command), Action: action, ReceivedAt: now, ExecutionDeadline: now.Add(deadline)}
}

// claim claims attempt on the target and starts waiting for its stream.
func (f *fixture) claim(t testing.TB, p *daemonv1.PrepareTransferIn) (<-chan awaited, error) {
	t.Helper()
	c := command("transfer-in", time.Hour)
	if err := f.dst.svc.Claim(context.Background(), c, p); err != nil {
		return nil, err
	}
	ch := make(chan awaited, 1)
	svc := f.dst.svc
	go func() {
		o, err := svc.AwaitStream(context.Background(), p.GetServerSpec().GetServerId(), p.GetTransferId(), p.GetAttempt())
		ch <- awaited{o, err}
	}()
	return ch, nil
}

type awaited struct {
	outcome *daemonv1.PrepareTransferInOutcome
	err     error
}

// tree snapshot of a host directory: relative name → kind, mode, content.
func snapshot(t testing.TB, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	must(t, filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			out[rel] = "link:" + target
		case info.IsDir():
			out[rel] = fmt.Sprintf("dir:%o", info.Mode().Perm())
		case info.Mode().IsRegular():
			b, e := os.ReadFile(path) //nolint:gosec // test temp dir
			if e != nil {
				return e
			}
			out[rel] = fmt.Sprintf("file:%o:%x", info.Mode().Perm(), sha256.Sum256(b))
		default:
			out[rel] = "special"
		}
		return nil
	}))
	return out
}

func codeOf(err error) string {
	var se StreamError
	if errors.As(err, &se) {
		return se.Code
	}
	if err == nil {
		return ""
	}
	return strings.TrimSpace(err.Error())
}

var _ io.Reader = (*countingReader)(nil)

func commitOf(f *fixture, attempt uint32) *daemonv1.CommitTransferIn {
	return &daemonv1.CommitTransferIn{TransferId: f.transferID, Attempt: attempt, ServerId: f.serverID}
}
