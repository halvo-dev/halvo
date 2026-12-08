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
	g := &realGateway{id: id, dir: dir, credential: secret.New("gateway-test-credential"), backendRoot: filepath.Join(dir, "backend")}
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

// stagedPack starts a pack POST through the gateway and holds its body back
// until rest-server has passed its existence check and created its temporary
// file (rest-server v0.14.0 repo/repo.go:562-573). The returned function sends
// the body and returns the upload's status.
func (g *realGateway) stagedPack(ctx context.Context, t *testing.T, id string, size int) func(body []byte) int {
	t.Helper()
	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.server.URL+"/restic/"+g.id+"/data/"+id, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(size)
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
	shard := filepath.Join(g.full.Location, "data", id[:2])
	for {
		entries, err := os.ReadDir(shard)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		if slices.ContainsFunc(entries, func(entry fs.DirEntry) bool {
			return strings.HasPrefix(entry.Name(), id+".rest-server-temp")
		}) {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("rest-server did not stage the pack")
		}
		runtime.Gosched()
	}
	return func(body []byte) int {
		t.Helper()
		if _, err := writer.Write(body); err != nil {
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

// TASK-0471: rest-server checks that a pack is absent before it writes, so two
// overlapping POSTs of one pack can both succeed (CI run 48027917597). It also
// verifies that the bytes hash to the pack ID before the atomic rename, so the
// later rename can only put identical bytes in place, and a writer with other
// bytes never publishes, whether it overlaps a valid upload or outlasts it.
func TestRestServerConcurrentPackUploadsKeepContent(t *testing.T) {
	g := newRealGateway(t, "rest-server")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	stored := func(id string) []byte {
		t.Helper()
		data, err := fixtureRead(filepath.Join(g.full.Location, "data", id[:2]), id)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	post := func(id string, body []byte) int {
		t.Helper()
		return g.request(t, http.MethodPost, "/"+g.id+"/data/"+id, body, g.credential)
	}

	same := []byte("identical overlapping packs")
	id := hashID(same)
	finish := g.stagedPack(ctx, t, id, len(same))
	second := post(id, same)
	// The pinned rest-server accepts both writers (TASK-0471); a server that
	// refuses the second one is just as correct. Only content matters here.
	if first := finish(same); first != http.StatusOK || (second != http.StatusOK && second < 400) {
		t.Fatalf("overlapping identical POSTs = %d, %d", first, second)
	}
	if !bytes.Equal(stored(id), same) {
		t.Fatal("identical overlapping POSTs changed the pack")
	}

	valid := []byte("pack with a forged writer inside its upload")
	id = hashID(valid)
	finish = g.stagedPack(ctx, t, id, len(valid))
	if got := post(id, []byte("forged bytes")); got != http.StatusBadRequest {
		t.Fatalf("forged POST during a valid upload = %d", got)
	}
	if got := finish(valid); got != http.StatusOK {
		t.Fatalf("valid upload = %d", got)
	}
	if !bytes.Equal(stored(id), valid) {
		t.Fatal("forged POST replaced the pack")
	}

	valid = []byte("pack published while a forged writer is open")
	id = hashID(valid)
	forged := bytes.ToUpper(valid)
	finish = g.stagedPack(ctx, t, id, len(forged))
	if got := post(id, valid); got != http.StatusOK {
		t.Fatalf("valid POST during a forged upload = %d", got)
	}
	if got := finish(forged); got != http.StatusBadRequest {
		t.Fatalf("forged upload finishing last = %d", got)
	}
	if !bytes.Equal(stored(id), valid) {
		t.Fatal("forged upload replaced the pack")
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
			// later one; it does not verify content, so exactly one writer is
			// its guarantee. The pinned rest-server can accept both, publishing
			// only bytes that hash to the ID (TASK-0471,
			// TestRestServerConcurrentPackUploadsKeepContent). Either way the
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
			lock := []byte("lock")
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
			if got := g.request(t, "POST", "/"+g.id+"/index/"+hashID(payload), payload, g.credential); got != 507 {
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
