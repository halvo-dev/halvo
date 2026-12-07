//go:build linux && halvo_root && halvo_restic

package backup

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/binaries/binariestest"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
	"golang.org/x/crypto/bcrypt"
)

func gatewayIP(t *testing.T) netip.Addr {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range addrs {
		prefix, e := netip.ParsePrefix(raw.String())
		if e == nil && prefix.Addr().Is4() && prefix.Addr().IsPrivate() {
			return prefix.Addr()
		}
	}
	t.Fatal("root gateway test requires a private IPv4 interface")
	return netip.Addr{}
}

func startGateway(t *testing.T, repoRoot, user string) (string, []byte) {
	t.Helper()
	ip := gatewayIP(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IP(ip.AsSlice())}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	authPath := filepath.Join(dir, "htpasswd")
	if err = os.WriteFile(certPath, ca, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}), 0600); err != nil {
		t.Fatal(err)
	}
	clear(private)
	hash, err := bcrypt.GenerateFromPassword([]byte("public-gateway-fixture"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(authPath, []byte(user+":"+string(hash)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp4", net.JoinHostPort(ip.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	path := binariestest.Pinned(t, "rest-server", "../../../.cache/binaries/rest-server")
	binary, err := binaries.Open("rest-server", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = binary.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, "/proc/self/fd/3")
	cmd.Args = append(cmd.Args, "--listen="+address, "--path="+repoRoot, "--htpasswd-file="+authPath, "--append-only", "--private-repos", "--tls", "--tls-cert="+certPath, "--tls-key="+keyPath)
	cmd.ExtraFiles = []*os.File{binary}
	cmd.Stdout = io.Discard
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	ready := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(stderr)
		scanner.Buffer(make([]byte, 4096), 64<<10)
		sent := false
		for scanner.Scan() {
			if !sent && strings.Contains(scanner.Text(), "TLS enabled") {
				ready <- true
				sent = true
			}
		}
		if !sent {
			ready <- false
		}
	}()
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("pinned gateway exited before listening")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("pinned gateway did not become ready")
	}
	return "https://" + address, ca
}

// AC: SPEC-0006 AC-11
func TestRootGatewayBackupAndAppendOnlyRefusal(t *testing.T) {
	// A daemon started with a private umask still needs an executable and
	// public CA readable by the container identity inside its private root.
	mask := syscall.Umask(0077)
	defer syscall.Umask(mask)
	unlock := lockExecutionThread()
	defer unlock()
	f := newFixture(t)
	actual, err := newRootService(t.Context(), t, Options{Store: f.db, BackupsDir: filepath.Join(f.dir, "node-backups"), ResticPath: pinnedRestic(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer actual.Close()
	gatewayRoot := t.TempDir()
	repoPath := filepath.Join(gatewayRoot, f.repo.RepositoryId)
	if err = os.Mkdir(repoPath, 0700); err != nil {
		t.Fatal(err)
	}
	// The panel's initialized gateway repository is prepared locally by the
	// same verified runner and sandbox; production nodes cannot init gateways.
	g, group, id := rootGroup(t)
	anchor, err := os.OpenRoot(gatewayRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = anchor.Close() }()
	repoDir, err := anchor.Open(f.repo.RepositoryId)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = repoDir.Close() }()
	sandbox := NewSandbox(Mounts{Repository: repoDir, UID: 988, GID: 988}, group)
	defer sandbox.Close()
	runner, err := restic.New(restic.Config{BinaryPath: pinnedRestic(t), Command: sandbox.Command})
	if err != nil {
		t.Fatal(err)
	}
	if err = runner.Init(t.Context(), restic.Repo{Location: "/repo", Password: secret.New(f.repo.Password)}); err != nil {
		t.Fatal(err)
	}
	if err = g.Fence(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	base, ca := startGateway(t, gatewayRoot, f.repo.RepositoryId)
	c, b := f.attempt(t)
	b.Repository = &daemonv1.RepositoryAccess{RepositoryId: f.repo.RepositoryId, Kind: daemonv1.RepositoryKind_REPOSITORY_KIND_GATEWAY, Url: base + "/" + f.repo.RepositoryId + "/", User: f.repo.RepositoryId, Credential: "public-gateway-fixture", Password: f.repo.Password, CaPem: ca}
	root := backupRoot(t)
	if err = root.WriteFile(t.Context(), "world.dat", strings.NewReader("gateway world"), 13, 0600); err != nil {
		t.Fatal(err)
	}
	out, err := actual.Execute(t.Context(), c, b, root)
	if err != nil || out.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(out, err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	client, err := safehttp.New(safehttp.Config{Authority: base, RootCAs: pool})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, b.Repository.Url+"snapshots/"+out.GetBackup().GetSnapshotId(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(f.repo.RepositoryId, "public-gateway-fixture")
	response, err := client.Unary().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusForbidden {
		t.Fatal("node credential could delete a snapshot", response.StatusCode)
	}
}
