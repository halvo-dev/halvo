//go:build halvo_restic

package backups_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/recovery"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

func pinned(t *testing.T, name string) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Fatal("halvo_restic requires Linux")
	}
	bin := os.Getenv("HALVO_RESTIC_PATH")
	if bin == "" {
		bin = "../../../.cache/binaries/restic"
	}
	path, err := filepath.Abs(filepath.Join(filepath.Dir(bin), name))
	if err != nil {
		t.Fatal(err)
	}
	if binaries.Verify(name, path) != nil {
		t.Fatal("unverified " + name)
	}
	return path
}
func jsonFile(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePanelFile(path, data); err != nil {
		t.Fatal(err)
	}
}
func waitSocket(t *testing.T, path string, done chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
		if err == nil {
			_ = conn.Close()
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("gateway socket readiness timed out")
		case err := <-done:
			done <- err
			t.Fatal("verified gateway exited before listening")
		default:
			runtime.Gosched()
		}
	}
}

// The fake public DNS and peer identity are test seams only. The actual TLS and
// S3 server are real, while production continues to reject loopback endpoints.
type publicResolver struct{}

func (publicResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
}

type publicConn struct{ net.Conn }

func (publicConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(93, 184, 216, 34), Port: 443}
}

type fixtureDialer struct{ address string }

func (d fixtureDialer) DialContext(ctx context.Context, network, _ string) (net.Conn, error) {
	c, e := (&net.Dialer{}).DialContext(ctx, network, d.address)
	if e != nil {
		return nil, e
	}
	return publicConn{c}, nil
}

type realGateway struct {
	kind        string
	network     backups.RuntimeOptions
	target      backups.Target
	files       *backups.GatewayFiles
	proxy       *gatewayproxy.Proxy
	server      *httptest.Server
	id, dir     string
	credential  secret.Secret
	full        restic.Repo
	runner      *restic.Runner
	backendRoot string
	backend     backups.Backend
	stop        func()
}

func newRealGateway(t *testing.T, kind string, requestedID ...string) *realGateway {
	t.Helper()
	dir, err := os.MkdirTemp("", "hbg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	id := ids.New(ids.BackupRepository)
	targetID := ids.New(ids.BackupTarget)
	if len(requestedID) > 0 {
		targetID = requestedID[0]
	}
	g := &realGateway{kind: kind, id: id, dir: dir, credential: secret.New("gateway-test-credential"), backendRoot: filepath.Join(dir, "backend")}
	if err := os.MkdirAll(g.backendRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	g.full = restic.Repo{Location: filepath.Join(g.backendRoot, id), Password: secret.New("repository-test-password")}
	g.target = backups.Target{View: openapi.BackupTarget{Id: targetID, Kind: openapi.GatewayDisk, Root: &g.backendRoot}, Revision: 1}
	network := backups.RuntimeOptions{}
	var caFile string
	if kind == "rclone" {
		// httptest supplies a real, trusted CA and certificate accepted by rclone.
		tlsFixture := httptest.NewTLSServer(http.NotFoundHandler())
		cert := tlsFixture.Certificate()
		tlsPair := tlsFixture.TLS.Certificates[0]
		tlsFixture.Close()
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
		keyDER, err := x509.MarshalPKCS8PrivateKey(tlsPair.PrivateKey)
		if err != nil {
			t.Fatal(err)
		}
		caFile = filepath.Join(dir, "s3-cert.pem")
		keyFile := filepath.Join(dir, "s3-key.pem")
		if writePanelFile(caFile, certPEM) != nil || writePanelFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})) != nil {
			t.Fatal("TLS fixture")
		}
		listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address := listener.Addr().String()
		_ = listener.Close()
		// httptest's certificate includes example.com and 127.0.0.1. CONNECT pins the
		// public test name; TLS still validates that certificate's example.com name.
		_, port, _ := net.SplitHostPort(address)
		endpoint := "https://example.com:" + port
		if err := os.MkdirAll(filepath.Join(g.backendRoot, "bucket"), 0o700); err != nil {
			t.Fatal(err)
		}
		binary, err := binaries.Open("rclone", pinned(t, "rclone"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = binary.Close() }()
		s3ctx, s3cancel := context.WithCancel(t.Context())
		command := exec.CommandContext(s3ctx, "/proc/self/fd/3")
		command.Args = append(command.Args, "serve", "s3", "--addr="+address, "--cert="+caFile, "--key="+keyFile, "--", g.backendRoot)
		command.ExtraFiles = []*os.File{binary}
		command.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", `RCLONE_AUTH_KEY="fixture-access,fixture-secret"`}
		if command.Start() != nil {
			t.Fatal("S3 start")
		}
		t.Cleanup(func() { s3cancel(); _ = command.Wait() })
		ready, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		for {
			c, e := (&net.Dialer{}).DialContext(ready, "tcp", address)
			if e == nil {
				_ = c.Close()
				break
			}
			if ready.Err() != nil {
				t.Fatal("S3 readiness")
			}
			runtime.Gosched()
		}
		roots := x509.NewCertPool()
		roots.AddCert(cert)
		network = backups.RuntimeOptions{Resolver: publicResolver{}, Dialer: fixtureDialer{address}, RootCAs: roots, CACert: certPEM}
		s3 := &openapi.BackupTargetS3{Endpoint: endpoint, Region: "us-east-1", Bucket: "bucket", Prefix: "prefix", PathStyle: true, AccessKeyId: "fixture-access"}
		g.target.View.Kind = openapi.GatewayS3
		g.target.View.Root = nil
		g.target.View.S3 = s3
		g.target.SavedAddresses = []string{"93.184.216.34"}
		proxy, err := safehttp.StartProxy(t.Context(), safehttp.ProxyConfig{Endpoint: endpoint, Resolver: network.Resolver, Dialer: network.Dialer})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = proxy.Close() })
		g.full = restic.Repo{Location: "s3:" + endpoint + "/bucket/prefix/" + id, Password: g.full.Password, CACert: certPEM, Proxy: proxy.URL(), S3AccessKey: secret.New("fixture-access"), S3SecretKey: secret.New("fixture-secret"), S3Region: "us-east-1", S3BucketLookup: "path"}
		master := secret.New(strings.Repeat("m", 32))
		sealed, err := keys.Seal(master, "target/"+targetID, secret.New("fixture-secret"))
		if err != nil {
			t.Fatal(err)
		}
		g.target.Credential = sealed
		svc := &backups.Service{Deps: backups.Deps{Master: master, Clock: clock.System{}}}
		svc.ConfigureRuntime(network)
		b := svc.Backend.(backups.TargetBackend).S3
		open := b.Open
		b.Open = func(ctx context.Context, target backups.Target) (backups.HTTPDoer, func(), error) {
			d, c, e := open(ctx, target)
			return s3Trace{d, t}, c, e
		}
		// This uses the production SigV4 signer and guarded CONNECT adapter, not the
		// S3 test server's HTTP client. A bad signature is refused by rclone.
		g.backend = svc.Backend
	}
	g.network = network
	g.runner, err = restic.New(restic.Config{BinaryPath: pinned(t, "restic"), Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.runner.Init(t.Context(), g.full); err != nil {
		t.Fatalf("real %s repository init: %v", kind, err)
	}
	if g.backend != nil {
		used, _, e := g.backend.Measure(t.Context(), g.target, backups.Repository{ID: id})
		if e != nil || used <= 0 {
			t.Fatalf("real S3 measurement: bytes=%d error=%v", used, e)
		}
	}
	configDir := filepath.Join(dir, targetID)
	budgets := filepath.Join(configDir, "budgets.json")
	jsonFile(t, budgets, gatewayproxy.Budgets{Revision: 1, Repositories: map[string]gatewayproxy.Budget{id: {Bound: 1 << 30}}})
	hash, err := bcrypt.GenerateFromPassword(g.credential.RevealBytes(), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePanelFile(filepath.Join(configDir, "htpasswd"), append(append([]byte(id+":"), hash...), '\n')); err != nil {
		t.Fatal(err)
	}
	cfg := gatewayproxy.Config{Network: "unix", Upstream: filepath.Join(configDir, "upstream.sock"), BudgetsFile: budgets, StateFile: filepath.Join(dir, targetID+".json"), PathPrefix: "/restic"}
	g.proxy, err = gatewayproxy.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(g.proxy)
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	g.server = server
	gatewayURL := server.URL + "/restic"
	g.target.View.GatewayUrl = &gatewayURL
	g.target.CA = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	var cancel context.CancelFunc
	var done chan error
	var hup chan os.Signal
	g.stop = func() {
		if cancel != nil {
			cancel()
			if err := <-done; err != nil {
				t.Error("gateway process did not stop cleanly")
			}
			cancel = nil
		}
	}
	t.Cleanup(g.stop)
	g.files = &backups.GatewayFiles{Directory: dir, StateDirectory: dir, ProbeCredential: backups.CredentialProbe(true), TargetSecret: func(backups.Target) (secret.Secret, error) { return secret.New("fixture-secret"), nil }}
	g.files.Reload = func(ctx context.Context, _ string, restart bool) error {
		if cancel != nil && !restart {
			hup <- syscall.SIGHUP
			return g.proxy.Reload()
		}
		g.stop()
		var plan backups.GatewayPlan
		data, err := fixtureRead(configDir, "upstream.json")
		if err != nil {
			return err
		}
		if json.Unmarshal(data, &plan) != nil {
			return errors.New("plan")
		}
		plan.BinaryPath = pinned(t, kind)
		plan.CAFile = caFile
		child, stop := context.WithCancel(t.Context())
		t.Cleanup(stop)
		cancel = stop
		done = make(chan error, 1)
		hup = make(chan os.Signal, 1)
		go func() { done <- backups.RunGatewayUpstream(child, plan, hup, network) }()
		waitSocket(t, plan.Socket, done)
		return g.proxy.Reload()
	}
	g.sync(t, secret.Secret{})
	for _, name := range []string{"htpasswd", "budgets.json", "upstream.json"} {
		info, err := os.Stat(filepath.Join(configDir, name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatal("private gateway file mode")
		}
	}
	return g
}
func (g *realGateway) sync(t *testing.T, previous secret.Secret) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for {
		err := g.files.Sync(ctx, g.target, []backups.Credential{{RepositoryID: g.id, Password: g.credential, Previous: previous, Bound: 1 << 30}})
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			t.Fatalf("credential sync: %v", err)
		}
	}
}
func (g *realGateway) request(t *testing.T, method, path string, body []byte, password secret.Secret) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, g.server.URL+"/restic"+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(g.id, password.Reveal())
	res, err := g.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	return res.StatusCode
}
func hashID(value []byte) string { h := sha256.Sum256(value); return hex.EncodeToString(h[:]) }

func (g *realGateway) fetch(t *testing.T, path string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, g.server.URL+"/restic"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(g.id, g.credential.Reveal())
	res, err := g.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, body
}

// objectDir is the directory in which the gateway's backend stores objects of
// one type of the repository: rest-server's repository directory, or for
// rclone the directory behind the S3 fixture's bucket. Packs are sharded.
func (g *realGateway) objectDir(kind, id string) string {
	root := g.full.Location
	if g.kind == "rclone" {
		root = filepath.Join(g.backendRoot, "bucket", "prefix", g.id)
	}
	if kind == "data" {
		return filepath.Join(root, "data", id[:2])
	}
	return filepath.Join(root, kind)
}

// stored reads an object from the backend's storage, not through the gateway.
func (g *realGateway) stored(t *testing.T, kind, id string) ([]byte, bool) {
	t.Helper()
	data, err := fixtureRead(g.objectDir(kind, id), id)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return data, true
}

// post sends a POST through the gateway in the background. The returned
// function waits for its status and returns the same status on later calls.
func (g *realGateway) post(ctx context.Context, t *testing.T, path string, body []byte) func() int {
	t.Helper()
	type result struct {
		status int
		err    error
	}
	done := make(chan result, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.server.URL+"/restic"+path, bytes.NewReader(body))
		if err != nil {
			done <- result{err: err}
			return
		}
		req.SetBasicAuth(g.id, g.credential.Reveal())
		res, err := g.server.Client().Do(req)
		if err != nil {
			done <- result{err: err}
			return
		}
		_, err = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		done <- result{status: res.StatusCode, err: err}
	}()
	var r *result
	return func() int {
		t.Helper()
		if r == nil {
			got := <-done
			r = &got
		}
		if r.err != nil {
			t.Fatal(r.err)
		}
		return r.status
	}
}

// stagedPack starts a pack POST through the gateway and holds back the last
// byte of its body until the backend has passed its existence check and is
// writing the pack: rest-server has created its temporary file (rest-server
// v0.14.0 repo/repo.go:562-573); rclone holds its per-object upload lock
// (rclone v1.76.0 cmd/serve/restic/restic.go:461-479) and streams the body
// into the S3 fixture's temporary object (cmd/serve/s3/backend.go:632-640;
// the fixture starts writing after 100 KiB, so bodies are larger). The
// returned function sends the last byte and returns the upload's status.
func (g *realGateway) stagedPack(ctx context.Context, t *testing.T, id string, body []byte) func() int {
	t.Helper()
	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.server.URL+"/restic/"+g.id+"/data/"+id, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(len(body))
	req.SetBasicAuth(g.id, g.credential.Reveal())
	type result struct {
		status int
		err    error
	}
	done := make(chan result, 1)
	go func() {
		res, err := g.server.Client().Do(req)
		if err != nil {
			done <- result{err: err}
			return
		}
		_, err = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		done <- result{status: res.StatusCode, err: err}
	}()
	written := make(chan error, 1)
	go func() {
		_, err := writer.Write(body[:len(body)-1])
		written <- err
	}()
	staging := id + ".rest-server-temp"
	if g.kind == "rclone" {
		staging = ".rclone_temp_put_"
	}
	for {
		entries, err := os.ReadDir(g.objectDir("data", id))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		if slices.ContainsFunc(entries, func(entry fs.DirEntry) bool {
			return strings.HasPrefix(entry.Name(), staging)
		}) {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("%s did not stage the pack", g.kind)
		}
		runtime.Gosched()
	}
	return func() int {
		t.Helper()
		if err := <-written; err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(body[len(body)-1:]); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		r := <-done
		if r.err != nil {
			t.Fatal(r.err)
		}
		return r.status
	}
}

// testPack is a deterministic 1 MiB pack body.
func testPack(seed string) []byte {
	return bytes.Repeat([]byte(seed), (1<<20)/len(seed)+1)[:1<<20]
}

// concurrentPackUploadsKeepContent runs the overlapping-writer cases of
// TASK-0471 and TASK-0472 against one pinned gateway. Whichever writer
// finishes first, the stored pack keeps the bytes that hash to its ID, and a
// writer with other bytes gets 400 and stores nothing.
func concurrentPackUploadsKeepContent(t *testing.T, kind string) {
	g := newRealGateway(t, kind)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	stored := func(id string) []byte {
		t.Helper()
		data, ok := g.stored(t, "data", id)
		if !ok {
			t.Error("pack missing")
		}
		return data
	}
	path := func(id string) string { return "/" + g.id + "/data/" + id }

	// rest-server can accept both identical writers (TASK-0471); rclone
	// serializes them and refuses the later one with 403. Either is correct;
	// only the content matters here.
	same := testPack("identical overlapping packs ")
	id := hashID(same)
	finish := g.stagedPack(ctx, t, id, same)
	second := g.post(ctx, t, path(id), same)
	if first, second := finish(), second(); first != http.StatusOK || (second != http.StatusOK && second < 400) {
		t.Errorf("overlapping identical POSTs = %d, %d", first, second)
	}
	if !bytes.Equal(stored(id), same) {
		t.Error("identical overlapping POSTs changed the pack")
	}

	valid := testPack("pack with a forged writer inside its upload ")
	id = hashID(valid)
	finish = g.stagedPack(ctx, t, id, valid)
	forged := g.post(ctx, t, path(id), []byte("forged bytes"))
	if kind == "rest-server" {
		// rest-server does not serialize writers: it answers while the valid
		// upload is open. rclone would hold the forged writer until the valid
		// one ends, so its status is read afterwards.
		forged()
	}
	if got := finish(); got != http.StatusOK {
		t.Errorf("valid upload = %d", got)
	}
	// rclone may only reach the forged writer after the valid pack exists
	// and then refuses it as an existing object (403) instead of 400.
	if got := forged(); got != http.StatusBadRequest && (kind == "rest-server" || got != http.StatusForbidden) {
		t.Errorf("forged POST during a valid upload = %d", got)
	}
	if !bytes.Equal(stored(id), valid) {
		t.Error("forged POST replaced the pack")
	}

	valid = testPack("pack published while a forged writer is open ")
	id = hashID(valid)
	finish = g.stagedPack(ctx, t, id, bytes.ToUpper(valid))
	second = g.post(ctx, t, path(id), valid)
	if kind == "rest-server" {
		// The valid writer is published while the forged one is still open.
		// rclone makes it wait until the forged writer has ended.
		second()
	}
	if got := finish(); got != http.StatusBadRequest {
		t.Errorf("forged upload finishing last = %d", got)
	}
	if got := second(); got != http.StatusOK {
		t.Errorf("valid POST during a forged upload = %d", got)
	}
	if !bytes.Equal(stored(id), valid) {
		t.Error("forged upload replaced the pack")
	}

	// TASK-0472: a forged writer cannot claim the ID of a pack that does not
	// exist yet; the valid pack can still be uploaded afterwards.
	valid = testPack("pack whose ID a forged writer tries to claim ")
	id = hashID(valid)
	if got := g.post(ctx, t, path(id), bytes.ToUpper(valid))(); got != http.StatusBadRequest {
		t.Errorf("forged POST of a new pack = %d", got)
	}
	if _, ok := g.stored(t, "data", id); ok {
		t.Error("forged POST stored a pack")
	}
	if got := g.post(ctx, t, path(id), valid)(); got != http.StatusOK {
		t.Errorf("valid POST after a forged one = %d", got)
	}
	if !bytes.Equal(stored(id), valid) {
		t.Error("forged POST claimed the pack")
	}
}

// TASK-0471: rest-server checks that a pack is absent before it writes, so two
// overlapping POSTs of one pack can both succeed (CI run 48027917597). It also
// verifies that the bytes hash to the pack ID before the atomic rename, so the
// later rename can only put identical bytes in place, and a writer with other
// bytes never publishes, whether it overlaps a valid upload or outlasts it.
// Since TASK-0472 the gateway proxy refuses such a writer first.
func TestRestServerConcurrentPackUploadsKeepContent(t *testing.T) {
	concurrentPackUploadsKeepContent(t, "rest-server")
}

// TASK-0472: rclone serializes POSTs of one object but does not verify their
// content (rclone v1.76.0 cmd/serve/restic/restic.go:328-350, 461-489). The
// gateway proxy withholds the last byte of a body that does not hash to its
// ID, so rclone never completes the S3 upload and stores nothing.
func TestRcloneConcurrentPackUploadsKeepContent(t *testing.T) {
	concurrentPackUploadsKeepContent(t, "rclone")
}

// zeros is an endless reader of zero bytes, for bodies too large to hold.
type zeros struct{}

func (zeros) Read(b []byte) (int, error) {
	clear(b)
	return len(b), nil
}

// TASK-0472: from 200 MiB on, rclone uploads to S3 in parts (rclone v1.76.0
// backend/s3/s3.go:977, 5240). When the gateway proxy withholds the end of a
// forged body, rclone's read fails and it aborts the multipart upload instead
// of completing it (lib/multipart/multipart.go:50-60, 97-104, 121-129).
func TestRcloneForgedMultipartUploadStoresNothing(t *testing.T) {
	g := newRealGateway(t, "rclone")
	const size = 200<<20 + 1<<10
	digest := sha256.New()
	if _, err := io.Copy(digest, io.LimitReader(zeros{}, size-1)); err != nil {
		t.Fatal(err)
	}
	digest.Write([]byte{1})
	id := hex.EncodeToString(digest.Sum(nil))
	path := "/" + g.id + "/data/" + id
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, g.server.URL+"/restic"+path, io.LimitReader(zeros{}, size))
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = size
	req.SetBasicAuth(g.id, g.credential.Reveal())
	res, err := g.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("forged multipart upload = %d", res.StatusCode)
	}
	if _, ok := g.stored(t, "data", id); ok {
		t.Fatal("forged multipart upload stored a pack")
	}
	if got, _ := g.fetch(t, path); got != http.StatusNotFound {
		t.Fatalf("forged multipart pack read back %d", got)
	}
}

// TASK-0472: on both gateways an object of every content-addressed type
// (restic 0.19.1 names data, index, snapshots, keys and locks by the SHA-256
// of their bytes) is stored only when its body hashes to its ID, and real
// restic uploads of every such type pass.
func TestPinnedGatewaysRefuseContentNotMatchingID(t *testing.T) {
	for _, kind := range []string{"rest-server", "rclone"} {
		t.Run(kind, func(t *testing.T) {
			g := newRealGateway(t, kind)
			ctx := t.Context()
			// restic's own uploads through the gateway: a backup writes a lock,
			// packs, an index and a snapshot; key add writes a key. They come
			// first: the raw objects below are not valid restic files.
			remote := restic.Repo{Location: "rest:" + g.server.URL + "/restic/" + g.id, User: secret.New(g.id), Pass: g.credential, Password: g.full.Password, CACert: []byte(g.target.CA)}
			source := filepath.Join(g.dir, "content-verified")
			noise := make([]byte, 256<<10)
			if _, err := rand.Read(noise); err != nil {
				t.Fatal(err)
			}
			if os.WriteFile(source, noise, 0o600) != nil {
				t.Fatal("source")
			}
			summary, err := g.runner.Backup(ctx, remote, restic.BackupOptions{Paths: []string{source}, AttemptTag: "halvo:attempt=content-verified"}, nil)
			if err != nil {
				t.Fatalf("backup through the %s gateway: %v", kind, err)
			}
			if _, err := g.runner.KeyAdd(ctx, remote, secret.New("second-repository-password"), "halvo-rot-"+ids.New(ids.RecoveryRotation)); err != nil {
				t.Fatalf("key add through the %s gateway: %v", kind, err)
			}
			if err := g.runner.Check(ctx, remote, restic.CheckAllData); err != nil {
				t.Fatalf("check through the %s gateway: %v", kind, err)
			}
			var restored bytes.Buffer
			if err := g.runner.Dump(ctx, remote, summary.SnapshotID, source, &restored); err != nil || !bytes.Equal(restored.Bytes(), noise) {
				t.Fatalf("restore through the %s gateway: %v", kind, err)
			}
			for _, typ := range []string{"data", "index", "snapshots", "keys", "locks"} {
				// Long enough for the proxy not to refuse them by their size.
				valid := bytes.Repeat([]byte(kind+" "+typ+" object "), 5)
				id := hashID(valid)
				path := "/" + g.id + "/" + typ + "/" + id
				for _, forged := range [][]byte{bytes.Repeat([]byte("forged "+typ+" "), 8), nil} {
					if got := g.request(t, http.MethodPost, path, forged, g.credential); got != http.StatusBadRequest {
						t.Errorf("%s POST with %d forged bytes = %d", typ, len(forged), got)
					}
				}
				if _, ok := g.stored(t, typ, id); ok {
					t.Errorf("forged %s object stored", typ)
				}
				if got := g.request(t, http.MethodPost, path, valid, g.credential); got != http.StatusOK {
					t.Errorf("valid %s POST = %d", typ, got)
				}
				if data, ok := g.stored(t, typ, id); !ok || !bytes.Equal(data, valid) {
					t.Errorf("valid %s object not stored", typ)
				}
				if got, data := g.fetch(t, path); got != http.StatusOK || !bytes.Equal(data, valid) {
					t.Errorf("valid %s object read back %d", typ, got)
				}
			}
		})
	}
}

func TestPinnedGatewaysAdmissionRevocationAndLayout(t *testing.T) {
	for _, kind := range []string{"rest-server", "rclone"} {
		t.Run(kind, func(t *testing.T) {
			g := newRealGateway(t, kind)
			ctx := t.Context()
			if got := g.request(t, "GET", "/"+g.id+"/config", nil, g.credential); got != 200 {
				t.Fatal(got)
			}
			old := g.credential
			g.credential = secret.New("rotated-gateway-credential")
			g.sync(t, old)
			if got := g.request(t, "GET", "/"+g.id+"/config", nil, old); got != 401 {
				t.Fatalf("old credential status %d", got)
			}
			data := filepath.Join(g.dir, "sample-data")
			if os.WriteFile(data, []byte("restore-verification"), 0o600) != nil {
				t.Fatal("sample")
			}
			summary, err := g.runner.Backup(ctx, g.full, restic.BackupOptions{Paths: []string{data}, AttemptTag: "halvo:attempt=attempt-test", Tags: []string{"halvo:backup=known"}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.runner.VerifySample(ctx, g.full, summary.SnapshotID, restic.SampleSelection{MaxFiles: 64, MaxBytes: 256 << 20}); err != nil {
				t.Fatal(err)
			}
			unknown, err := g.runner.Backup(ctx, g.full, restic.BackupOptions{Paths: []string{data}, AttemptTag: "halvo:attempt=unowned", Tags: []string{"operator-created"}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if g.runner.Forget(ctx, g.full, []string{summary.SnapshotID}) != nil || g.runner.Prune(ctx, g.full) != nil {
				t.Fatal("known-ID forget/prune")
			}
			snapshots, err := g.runner.Snapshots(ctx, g.full, "")
			if err != nil || len(snapshots) != 1 || snapshots[0].ID != unknown.SnapshotID {
				t.Fatal("unknown snapshot lost")
			}
			payload := []byte("append-only-pack")
			id := hashID(payload)
			pack := "/" + g.id + "/data/" + id
			if got := g.request(t, "POST", pack, payload, g.credential); got != 200 {
				t.Fatalf("pack POST %d", got)
			}
			if got := g.request(t, "POST", pack, []byte("replacement"), g.credential); got == 200 {
				t.Fatal("existing pack overwritten")
			}
			// The pinned rclone serializes POSTs of one object and refuses the
			// later one. The pinned rest-server can accept both (TASK-0471).
			// Neither stores other bytes under the ID: the gateway proxy, and
			// rest-server itself, refuse a body that does not hash to it
			// (TASK-0472, TestRestServerConcurrentPackUploadsKeepContent,
			// TestRcloneConcurrentPackUploadsKeepContent). Either way the
			// stored object keeps the uploaded content.
			parallel := []byte("parallel-object")
			pid := hashID(parallel)
			path := "/" + g.id + "/data/" + pid
			var wg sync.WaitGroup
			statuses := make(chan int, 2)
			for range 2 {
				wg.Go(func() { statuses <- g.request(t, "POST", path, parallel, g.credential) })
			}
			wg.Wait()
			close(statuses)
			successes := 0
			for status := range statuses {
				switch status {
				case 200:
					successes++
				case 403:
				default:
					t.Fatalf("parallel POST status %d", status)
				}
			}
			if successes == 0 || kind == "rclone" && successes != 1 {
				t.Fatalf("parallel POST accepted %d writers", successes)
			}
			if got, stored := g.fetch(t, path); got != 200 || !bytes.Equal(stored, parallel) {
				t.Fatalf("parallel POST left status %d, %d bytes", got, len(stored))
			}
			lock := bytes.Repeat([]byte("lock"), 16)
			lockPath := "/" + g.id + "/locks/" + hashID(lock)
			if g.request(t, "POST", lockPath, lock, g.credential) != 200 || g.request(t, "DELETE", lockPath, nil, g.credential) != 200 {
				t.Fatal("lock deletion refused")
			}
			for _, path := range []string{pack, "/" + g.id + "/config", "/" + g.id + "/keys/" + strings.Repeat("a", 64)} {
				if got := g.request(t, "DELETE", path, nil, g.credential); got != 403 {
					t.Fatalf("delete %s: %d", path, got)
				}
			}
			for _, path := range []string{"/" + g.id + "/nested/config", "/" + g.id + "/../config", "/" + g.id + "/%2e%2e/config", "/" + ids.New(ids.BackupRepository) + "/config"} {
				if got := g.request(t, "POST", path, payload, g.credential); got != 403 {
					t.Fatalf("layout %s: %d", path, got)
				}
			}
			// No Halvo job is involved in any of the direct credential uploads above.
			used := g.proxy.Usage()[g.id].Used
			jsonFile(t, filepath.Join(g.dir, g.target.View.Id, "budgets.json"), gatewayproxy.Budgets{Revision: 1, Repositories: map[string]gatewayproxy.Budget{g.id: {Bound: used + 1}}})
			if g.proxy.Reload() != nil {
				t.Fatal("budget reload")
			}
			index := bytes.Repeat(payload, 4)
			if got := g.request(t, "POST", "/"+g.id+"/index/"+hashID(index), index, g.credential); got != 507 {
				t.Fatalf("hard budget %d", got)
			}
			// Permit the attempt's lock, then refuse its new incompressible pack.
			// This exercises a running upload sequence rather than start admission.
			jsonFile(t, filepath.Join(g.dir, g.target.View.Id, "budgets.json"), gatewayproxy.Budgets{Revision: 1, Repositories: map[string]gatewayproxy.Budget{g.id: {Bound: used + 1024}}})
			if g.proxy.Reload() != nil {
				t.Fatal("mid-backup budget")
			}
			noise := make([]byte, 64<<10)
			if _, err := rand.Read(noise); err != nil {
				t.Fatal("incompressible fixture")
			}
			if os.WriteFile(data, noise, 0o600) != nil {
				t.Fatal("new backup contents")
			}
			before := g.proxy.Usage()[g.id].Uploaded
			// 507 is permanent in pinned restic's REST backend. It exits on refusal;
			// the one-minute context remains live, proving this is not a cancel command.
			remote := restic.Repo{Location: "rest:" + g.server.URL + "/restic/" + g.id, User: secret.New(g.id), Pass: g.credential, Password: g.full.Password, CACert: []byte(g.target.CA)}
			deadline, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			start := time.Now()
			_, err = g.runner.Backup(deadline, remote, restic.BackupOptions{Paths: []string{data}, AttemptTag: "halvo:attempt=over-budget"}, nil)
			if g.proxy.Usage()[g.id].Uploaded <= before {
				t.Fatal("backup was refused before any upload succeeded")
			}
			if err == nil || deadline.Err() != nil || time.Since(start) > 30*time.Second {
				t.Fatalf("over-budget exit: %v", err)
			}
			journal, readErr := gatewayproxy.ReadRefusals(filepath.Join(g.dir, g.target.View.Id+".json"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			if got := backups.ClassifyGatewayFailure(journal.Events, g.id, start, time.Now(), apierrors.BackupFailed); got != apierrors.BackupStorageLimit {
				t.Fatal("panel did not classify the native mid-upload failure")
			}

		})
	}
}

type s3Trace struct {
	next backups.HTTPDoer
	t    *testing.T
}

func (s s3Trace) Do(req *http.Request) (*http.Response, error) {
	res, err := s.next.Do(req)
	if err != nil {
		s.t.Logf("S3 %s %s transport failed", req.Method, req.URL.EscapedPath())
		return res, err
	}
	if res.StatusCode >= 400 {
		data, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		_ = res.Body.Close()
		res.Body = io.NopCloser(bytes.NewReader(data))
		var failure struct {
			Code string `xml:"Code"`
		}
		_ = xml.Unmarshal(data, &failure)
		s.t.Logf("S3 error code=%s", failure.Code)
	}
	s.t.Logf("S3 %s %s status=%d", req.Method, req.URL.EscapedPath()+"?"+req.URL.RawQuery, res.StatusCode)
	return res, nil
}

// AC: SPEC-0006 AC-18
func TestPinnedRecoveryAfterDatabaseDrop(t *testing.T) {
	w := setup(t)
	ctx := t.Context()
	w.s.Recovery = backups.RecoveryAdapter{}
	w.s.Runner = backups.SharedRunner{BinaryPath: pinned(t, "restic")}
	env := func(name string) string {
		switch name {
		case "HALVO_DATABASE_URL":
			return w.p.DBURL.Reveal()
		case "HALVO_MASTER_KEY_FILE":
			return w.p.KeyPath
		}
		return ""
	}
	var words, diagnostics bytes.Buffer
	runCLI := func(command string) []string {
		t.Helper()
		words.Reset()
		diagnostics.Reset()
		code := cli.Main(ctx, []string{"recovery", command, "--accept-risk"}, cli.IO{Stdin: strings.NewReader(""), Stdout: &words, Stderr: &diagnostics, Env: env, Clock: w.p.Clock})
		if code != 0 {
			t.Fatalf("recovery %s failed", command)
		}
		value := strings.Fields(words.String())
		if len(value) != 24 {
			t.Fatal("CLI did not print exactly 24 words")
		}
		return value
	}
	oldWords := runCLI("init")
	oldSecret, err := recovery.ParseWords(oldWords)
	if err != nil {
		t.Fatal(err)
	}
	oldPriv, oldPub, err := oldSecret.KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	var stored []byte
	if w.p.Pool.QueryRow(ctx, `SELECT public_key FROM backups.recovery_config`).Scan(&stored) != nil || !bytes.Equal(stored, oldPub) {
		t.Fatal("public-only recovery configuration")
	}
	words.Reset()
	if cli.Main(ctx, []string{"recovery", "init", "--accept-risk"}, cli.IO{Stdin: strings.NewReader(""), Stdout: &words, Stderr: &diagnostics, Env: env, Clock: w.p.Clock}) == 0 || words.Len() != 0 {
		t.Fatal("second init displayed words")
	}
	r := w.repository(t)
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	full, err := w.s.FullAccess(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	defer full.Close()
	native, err := restic.New(restic.Config{BinaryPath: pinned(t, "restic"), Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "restore.txt")
	payload := []byte("recover this exact file after dropping PostgreSQL")
	if os.WriteFile(source, payload, 0o600) != nil {
		t.Fatal("source")
	}
	repo := restic.Repo{Location: full.Location, Password: full.Password}
	summary, err := native.Backup(ctx, repo, restic.BackupOptions{Paths: []string{source}, AttemptTag: "halvo:attempt=offline-recovery"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	oldFilePath := filepath.Join(w.root, ".halvo-recovery", r.ID+"."+oldPub.Fingerprint()+".json")
	data, err := fixtureRead(filepath.Dir(oldFilePath), filepath.Base(oldFilePath))
	if err != nil {
		t.Fatal(err)
	}
	var oldFile recovery.File
	if json.Unmarshal(data, &oldFile) != nil {
		t.Fatal("old recovery file")
	}
	oldPassword, err := recovery.Unwrap(oldPriv, oldFile)
	if err != nil {
		t.Fatal(err)
	}
	newWords := runCLI("rotate")
	if err := w.s.Work(ctx, backups.JobArgs{Operation: "recovery", RepositoryID: r.ID}); err != nil {
		t.Fatal(err)
	}
	newSecret, err := recovery.ParseWords(newWords)
	if err != nil {
		t.Fatal(err)
	}
	_, newPub, err := newSecret.KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(w.root, ".halvo-recovery", r.ID+"."+newPub.Fingerprint()+".json")
	if _, err := os.Stat(oldFilePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old sidecar survived completed rotation")
	}
	if _, err := native.Snapshots(ctx, restic.Repo{Location: repo.Location, Password: oldPassword}, ""); err == nil {
		t.Fatal("old recovery password still opens repository")
	}
	config := w.p.Pool.Config().ConnConfig.Copy()
	name := config.Database
	config.Database = "postgres"
	admin, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal("database admin connection")
	}
	defer func() { _ = admin.Close(context.WithoutCancel(ctx)) }()
	w.p.Pool.Close()
	if _, err := admin.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
		t.Fatal("drop isolated panel database")
	}
	var output, logs bytes.Buffer
	code := cli.Main(ctx, []string{"recover", "--repository", repo.Location, "--recovery-file", file, "--password-fd", "1"}, cli.IO{Stdin: strings.NewReader(strings.Join(newWords, " ")), Stdout: &output, Stderr: &logs, Env: func(string) string { t.Error("offline recovery read database environment"); return "" }})
	if code != 0 {
		t.Fatal("offline recover failed after database drop")
	}
	recovered := secret.New(strings.TrimSpace(output.String()))
	var restored bytes.Buffer
	if err := native.Dump(ctx, restic.Repo{Location: repo.Location, Password: recovered}, summary.SnapshotID, source, &restored); err != nil || !bytes.Equal(restored.Bytes(), payload) {
		t.Fatal("offline recovered key did not restore exact contents")
	}
	if strings.Contains(logs.String(), recovered.Reveal()) {
		t.Fatal("password escaped explicit descriptor")
	}
}

// AC: SPEC-0006 AC-56
func TestPinnedSampleRejectsSameSizePackTamper(t *testing.T) {
	native, err := restic.New(restic.Config{BinaryPath: pinned(t, "restic"), Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	repo := restic.Repo{Location: filepath.Join(dir, "repository"), Password: secret.New("sample-verification-password")}
	if native.Init(t.Context(), repo) != nil {
		t.Fatal("init")
	}
	source := filepath.Join(dir, "source")
	if os.WriteFile(source, bytes.Repeat([]byte("sample-content"), 8192), 0o600) != nil {
		t.Fatal("source")
	}
	summary, err := native.Backup(t.Context(), repo, restic.BackupOptions{Paths: []string{source}, AttemptTag: "halvo:attempt=sample-tamper"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	manager := backups.SharedRunner{BinaryPath: pinned(t, "restic")}
	access := backups.Repo{Location: repo.Location, Password: repo.Password}
	if err := manager.VerifySample(t.Context(), access, summary.SnapshotID); err != nil {
		t.Fatal(err)
	}
	packRoot, err := os.OpenRoot(filepath.Join(repo.Location, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = packRoot.Close() }()
	count := 0
	if err := fs.WalkDir(packRoot.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := packRoot.ReadFile(name)
		if err != nil {
			return err
		}
		if len(data) == 0 {
			return errors.New("empty pack")
		}
		size := len(data)
		data[0] ^= 1
		// restic's local backend leaves packs read-only; only root ignores that.
		if err := packRoot.Chmod(name, 0o600); err != nil {
			return err
		}
		if err := packRoot.WriteFile(name, data, 0o600); err != nil {
			return err
		}
		info, err := packRoot.Stat(name)
		if err != nil {
			return err
		}
		if info.Size() != int64(size) {
			return errors.New("pack size changed")
		}
		count++
		return nil
	}); err != nil || count == 0 {
		t.Fatal("pack tamper failed")
	}
	if err := manager.VerifySample(t.Context(), access, summary.SnapshotID); err == nil {
		t.Fatal("same-size tamper passed plaintext blob verification")
	}

}

func fixtureRead(directory, name string) ([]byte, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.ReadFile(name)
}

func TestPinnedDisposableTargetProbe(t *testing.T) {
	for _, kind := range []string{"rest-server", "rclone"} {
		t.Run(kind, func(t *testing.T) {
			w := setup(t)
			g := newRealGateway(t, kind, w.target)
			w.s.DiskRootBases = append(w.s.DiskRootBases, g.dir) // SPEC-0012 D57
			ctx := t.Context()
			input := backups.TargetInput{Name: "real-probe", Kind: g.target.View.Kind, Root: g.target.View.Root, GatewayURL: g.target.View.GatewayUrl, CAPEM: &g.target.CA, S3: g.target.View.S3}
			if kind == "rclone" {
				input.Secret = secret.New("fixture-secret")
				input.S3.PathStyle = false // custom-endpoint auto must not require wildcard DNS
			}
			if _, err := w.s.SaveTarget(ctx, w.subj, w.target, input); err != nil {
				t.Fatal(err)
			}
			w.s.Runner = backups.SharedRunner{BinaryPath: pinned(t, "restic")}
			w.s.Gateway = nil
			w.s.Backend = nil
			// SigV4 must use the real S3 server clock, rather than the fixture
			// panel epoch used by deterministic business-state tests.
			w.s.Clock = clock.System{}
			options := g.network
			options.GatewayDirectory = g.dir
			options.GatewayStateDirectory = g.dir
			options.ResticPath = pinned(t, "restic")
			w.s.ConfigureRuntime(options)
			files := w.s.Gateway.(*backups.GatewayFiles)
			files.Reload = g.files.Reload
			files.ProbeCredential = backups.CredentialProbe(true)
			result, err := w.s.TestTarget(ctx, w.subj, w.target)
			if err != nil || !result.Ok {
				t.Fatal("real disposable target probe failed")
			}
			if _, err := g.runner.KeyList(ctx, g.full); err != nil {
				t.Fatal("probe cleanup touched an existing repository")
			}
			var repositories int
			if kind == "rest-server" {
				entries, err := os.ReadDir(g.backendRoot)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), "brp_") {
						repositories++
					}
				}
			} else {
				entries, err := os.ReadDir(filepath.Join(g.backendRoot, "bucket", "prefix"))
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), "brp_") {
						repositories++
					}
				}
			}
			if repositories != 1 {
				t.Fatalf("disposable probe left %d repositories", repositories)
			}
		})
	}
}
