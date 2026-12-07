package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/panel/platform/atomicfile"
	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/ids"
)

const s3Host = "backup-s3.e2e.test"

func fixtureWorkDir(dir string) string {
	if work := os.Getenv("HALVO_E2E_BACKUP_WORK_DIR"); filepath.IsAbs(work) {
		return work
	}
	return dir
}

type fixtureResolver struct{ address netip.Addr }

func (r fixtureResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	if host == s3Host {
		return []netip.Addr{r.address}, nil
	}
	return net.DefaultResolver.LookupNetIP(ctx, network, host)
}

// One gateway: the verified upstream (in-process RunGatewayUpstream, as the
// halvo-backup-gateway@ unit runs it) and, in front of it, the shipped
// `halvo backup-gateway-proxy` CLI as a child process, as the
// halvo-backup-gateway-proxy@ unit runs it.
type gateway struct {
	listen    string
	url       string
	proxy     *exec.Cmd
	proxyDone chan error
	cancel    context.CancelFunc
	done      chan error
	hup       chan os.Signal
}
type gateways struct {
	ctx                                                      context.Context
	directory, state, binaries, halvo, caFile, keyFile, disk string
	ca                                                       []byte
	address                                                  netip.Addr
	mu                                                       sync.Mutex
	routes                                                   map[string]*gateway
	s3                                                       *exec.Cmd
	s3done                                                   chan error
	service                                                  *backups.Service
}

func fixtureCertificate(dir string, address netip.Addr) ([]byte, string, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, "", "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, "", "", err
	}
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "Halvo run-local E2E CA"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(48 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    []string{s3Host}, IPAddresses: []net.IP{net.IP(address.AsSlice())}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, "", "", err
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, "", "", err
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	caFile, keyFile := filepath.Join(dir, "backup-ca.pem"), filepath.Join(dir, "backup-tls.key")
	if err := atomicfile.Write(caFile, ca); err != nil {
		return nil, "", "", err
	}
	if err := atomicfile.Write(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})); err != nil {
		return nil, "", "", err
	}
	return ca, caFile, keyFile, nil
}

func newGateways(ctx context.Context, dir, resticPath string) (*gateways, error) {
	work := fixtureWorkDir(dir)
	root, err := os.OpenRoot(work)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(".")
	if err != nil || info.Mode().Perm() != 0700 {
		return nil, errors.New("run directory is not private")
	}
	work = root.Name()
	// The shipped halvo binary is built next to this fixture (harness/daemon.ts
	// for the node container, BIN_DIR for native sudo mode).
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	g := &gateways{ctx: ctx, directory: filepath.Join(work, "gateways"), state: filepath.Join(work, "gateway-state"), binaries: filepath.Dir(resticPath), halvo: filepath.Join(filepath.Dir(self), "halvo"), disk: filepath.Join(work, "backup-disk"), routes: map[string]*gateway{}}
	if info, err := os.Stat(g.halvo); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0100 == 0 {
		return nil, errors.New("fixture requires the shipped halvo binary beside it")
	}
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	for _, value := range addresses {
		prefix, parseErr := netip.ParsePrefix(value.String())
		if parseErr == nil && prefix.Addr().Is4() && prefix.Addr().IsPrivate() {
			g.address = prefix.Addr()
			break
		}
	}
	if !g.address.IsValid() {
		return nil, errors.New("fixture requires a private IPv4 interface")
	}
	g.ca, g.caFile, g.keyFile, err = fixtureCertificate(work, g.address)
	if err != nil {
		return nil, err
	}
	for _, path := range []string{"gateways", "gateway-state", "backup-disk", "s3/bucket"} {
		if err := root.MkdirAll(path, 0700); err != nil {
			return nil, err
		}
	}
	ok := false
	defer func() {
		if !ok {
			_ = g.close()
		}
	}()
	// The proxy CLI binds its own listener once the panel has written the
	// target's files; the address is reserved now because the target's
	// gateway_url must exist before the target does.
	for _, kind := range []string{"gateway_disk", "gateway_s3"} {
		listen, err := reserveAddress(ctx, g.address)
		if err != nil {
			return nil, err
		}
		g.routes[kind] = &gateway{listen: listen, url: "https://" + listen}
	}
	address, err := reserveAddress(ctx, g.address)
	if err != nil {
		return nil, err
	}
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return nil, err
	}
	key := hex.EncodeToString(random[:])
	bin, err := binaries.Open("rclone", filepath.Join(g.binaries, "rclone"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = bin.Close() }()
	g.s3 = exec.CommandContext(ctx, "/proc/self/fd/3")
	g.s3.Args = append(g.s3.Args, "serve", "s3", "--addr="+address, "--cert="+g.caFile, "--key="+g.keyFile, "--", filepath.Join(work, "s3"))
	g.s3.ExtraFiles = []*os.File{bin}
	g.s3.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", `RCLONE_AUTH_KEY="fixture-access,` + key + `"`}
	if err := g.s3.Start(); err != nil {
		return nil, err
	}
	g.s3done = make(chan error, 1)
	go func() { g.s3done <- g.s3.Wait() }()
	if err := waitSocket(ctx, "tcp", address, g.s3done); err != nil {
		return nil, err
	}
	manifest := map[string]any{
		"gateway_disk": map[string]any{"name": "E2E disk", "kind": "gateway_disk", "root": g.disk, "gateway_url": g.routes["gateway_disk"].url, "gateway_ca_pem": string(g.ca), "allow_private_network": true, "min_free_bytes": 0},
		"gateway_s3":   map[string]any{"name": "E2E S3", "kind": "gateway_s3", "gateway_url": g.routes["gateway_s3"].url, "gateway_ca_pem": string(g.ca), "allow_private_network": true, "s3": map[string]any{"endpoint": "https://" + s3Host + ":" + port, "region": "us-east-1", "bucket": "bucket", "prefix": "backups", "path_style": true, "access_key_id": "fixture-access", "secret_access_key": key}},
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	if err := atomicfile.Write(filepath.Join(dir, "backup-targets.json"), data); err != nil {
		return nil, err
	}
	ok = true
	return g, nil
}

func (g *gateways) options() backups.RuntimeOptions {
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(g.ca)
	// SPEC-0012 D57: the run's disk root is below the run directory.
	return backups.RuntimeOptions{ResticPath: filepath.Join(g.binaries, "restic"), GatewayDirectory: g.directory, GatewayStateDirectory: g.state, CACert: g.ca, RootCAs: roots, Resolver: fixtureResolver{address: g.address},
		DiskRootBases: []string{filepath.Dir(g.disk)}}
}

func (g *gateways) reload(ctx context.Context, id string, restart bool) (result error) {
	stage := "read-plan"
	defer func() {
		if result != nil {
			// Backend errors can contain secrets; report only a fixed stage.
			slog.Error("fixture gateway reload failed", "stage", stage)
		}
	}()
	g.mu.Lock()
	defer g.mu.Unlock()
	if !ids.Valid(ids.BackupTarget, id) {
		return errors.New("invalid target")
	}
	dir := filepath.Join(g.directory, id)
	root, err := os.OpenRoot(g.directory)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(filepath.Join(id, "upstream.json"))
	if err != nil {
		return err
	}
	var plan backups.GatewayPlan
	if json.Unmarshal(data, &plan) != nil {
		return errors.New("invalid upstream plan")
	}
	if plan.TargetID != id {
		return errors.New("upstream target mismatch")
	}
	kind := "gateway_disk"
	switch plan.Kind {
	case "rclone":
		kind = "gateway_s3"
	case "rest-server":
		if !filepath.IsAbs(plan.Root) {
			return errors.New("invalid disk upstream root")
		}
	default:
		return errors.New("invalid upstream kind")
	}
	entry := g.routes[kind]
	stage = "stop-upstream"
	if entry.cancel != nil {
		if restart {
			entry.cancel()
			if err := <-entry.done; err != nil {
				return err
			}
			entry.cancel = nil
		} else {
			entry.hup <- syscall.SIGHUP
		}
	}
	if entry.cancel == nil {
		stage = "start-upstream"
		plan.BinaryPath = filepath.Join(g.binaries, plan.Kind)
		plan.CAFile = g.caFile
		child, cancel := context.WithCancel(g.ctx)
		entry.cancel = cancel
		entry.done = make(chan error, 1)
		entry.hup = make(chan os.Signal, 1)
		go func() { entry.done <- backups.RunGatewayUpstream(child, plan, entry.hup, g.options()) }()
		if err := waitSocket(ctx, "unix", plan.Socket, entry.done); err != nil {
			return err
		}
	}
	stage = "start-proxy"
	if entry.proxy == nil {
		config, err := proxyConfig(entry.listen, g.caFile, g.keyFile, plan.Socket, dir, filepath.Join(g.state, id+".json"))
		if err != nil {
			return err
		}
		file := filepath.Join(dir, "proxy.json")
		if err := atomicfile.Write(file, config); err != nil {
			return err
		}
		// Exec the opened binary, as the S3 endpoint does, so the path cannot
		// be swapped between the check and the exec.
		bin, err := os.Open(g.halvo)
		if err != nil {
			return err
		}
		defer func() { _ = bin.Close() }()
		cmd := exec.CommandContext(g.ctx, "/proc/self/fd/3")
		cmd.Args = append(cmd.Args, "backup-gateway-proxy", "--config", file)
		cmd.ExtraFiles = []*os.File{bin}
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent"}
		// The CLI prints only fixed messages; its own exit error is reported
		// by stage, never with backend text.
		cmd.Stderr = os.Stderr
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = 15 * time.Second
		if err := cmd.Start(); err != nil {
			return err
		}
		entry.proxy = cmd
		entry.proxyDone = make(chan error, 1)
		go func() { entry.proxyDone <- cmd.Wait() }()
		stage = "proxy-readiness"
		// New() applied the panel's exact configuration before listening.
		return waitSocket(ctx, "tcp", entry.listen, entry.proxyDone)
	}
	select {
	case err := <-entry.proxyDone:
		entry.proxyDone <- err
		return errors.New("gateway proxy exited")
	default:
	}
	// The unit's ExecReload: SIGHUP, which the CLI applies asynchronously.
	// GatewayFiles still requires the exact applied snapshot afterwards.
	stage = "reload-proxy"
	if err := entry.proxy.Process.Signal(syscall.SIGHUP); err != nil {
		return err
	}
	return waitApplied(ctx, root, filepath.Join(id, "budgets.json"), filepath.Join(g.state, id+".json"))
}

// proxyConfig is the operator-written proxy.json of the shipped CLI. It omits
// target_id: the CLI's systemctl restart of the upstream unit has no systemd
// to talk to here, and this fixture never restarts a proxy process.
func proxyConfig(listen, cert, key, socket, dir, state string) ([]byte, error) {
	return json.Marshal(gatewayproxy.Config{Listen: listen, TLSCert: cert, TLSKey: key, Network: "unix", Upstream: socket,
		BudgetsFile: filepath.Join(dir, "budgets.json"), HtpasswdFile: filepath.Join(dir, "htpasswd"), StateFile: state})
}

// waitApplied bounds the asynchronous SIGHUP. A refused reload is not hidden:
// GatewayFiles then observes a stale snapshot and reports the sync unavailable.
func waitApplied(ctx context.Context, root *os.Root, budgetsFile, stateFile string) error {
	data, err := root.ReadFile(budgetsFile)
	if err != nil {
		return err
	}
	var want gatewayproxy.Budgets
	if json.Unmarshal(data, &want) != nil {
		return errors.New("invalid budgets file")
	}
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		revision, configuration, err := gatewayproxy.AppliedConfiguration(stateFile)
		if err == nil && revision == want.Revision && configuration == want.ConfigurationID {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return nil
		case <-tick.C:
		}
	}
}

func reserveAddress(ctx context.Context, address netip.Addr) (string, error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(address.String(), "0"))
	if err != nil {
		return "", err
	}
	reserved := listener.Addr().String()
	return reserved, listener.Close()
}

func waitSocket(ctx context.Context, network, address string, done chan error) error {
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		connection, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, network, address)
		if err == nil {
			_ = connection.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("backend readiness timeout")
		case err := <-done:
			done <- err
			return errors.New("backend exited")
		case <-tick.C:
		}
	}
}

func (g *gateways) close() error {
	var failures []error
	for _, entry := range g.routes {
		if entry.proxy != nil && entry.proxy.Process != nil {
			_ = entry.proxy.Process.Signal(syscall.SIGTERM)
			// After a canceled context Wait reports ctx.Err() even for exit 0.
			if err := <-entry.proxyDone; err != nil && g.ctx.Err() == nil {
				failures = append(failures, errors.New("gateway proxy did not exit cleanly"))
			}
			entry.proxy = nil
		}
		if entry.cancel != nil {
			entry.cancel()
			if err := <-entry.done; err != nil {
				failures = append(failures, err)
			}
			entry.cancel = nil
		}
	}
	if g.s3 != nil && g.s3.Process != nil {
		_ = g.s3.Process.Signal(syscall.SIGTERM)
		if err := <-g.s3done; err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				failures = append(failures, err)
			}
		}
		g.s3 = nil
	}
	return errors.Join(failures...)
}

// A redirect is never followed in direct compromised-node requests.
func (g *gateways) nodeClient() *http.Client {
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(g.ca)
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func repositoryURL(location string) string { return strings.TrimPrefix(location, "rest:") }
