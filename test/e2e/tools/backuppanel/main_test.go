package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

func TestFixtureCertificateTrustAndPrivateFiles(t *testing.T) {
	dir := t.TempDir()
	data, certFile, keyFile, err := fixtureCertificate(dir, netip.MustParseAddr("192.168.42.2"))
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatal("missing PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	for _, name := range []string{s3Host, "192.168.42.2"} {
		if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, DNSName: name}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, DNSName: "127.0.0.1"}); err == nil {
		t.Fatal("loopback unexpectedly certified")
	}
	if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, DNSName: "unrelated.test"}); err == nil {
		t.Fatal("unrelated host accepted")
	}
	for _, path := range []string{certFile, keyFile} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("fixture file is not private")
		}
	}
}

func TestFixturePrivateEndpointPassesProductionProxyPolicy(t *testing.T) {
	address := netip.MustParseAddr("192.168.42.2")
	resolver := fixtureResolver{address: address}
	endpoint := "https://" + s3Host + ":443"
	resolved, err := safehttp.ResolveEndpoint(t.Context(), endpoint, resolver)
	if err != nil || len(resolved) != 1 || resolved[0] != address {
		t.Fatalf("private fixture resolution failed: %v", err)
	}
	proxy, err := safehttp.StartProxy(t.Context(), safehttp.ProxyConfig{Endpoint: endpoint, AllowPrivateNetwork: true, SavedAddresses: resolved, Resolver: resolver})
	if err != nil {
		t.Fatal(err)
	}
	if err := proxy.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = safehttp.StartProxy(t.Context(), safehttp.ProxyConfig{Endpoint: endpoint, SavedAddresses: resolved, Resolver: resolver})
	if err == nil {
		t.Fatal("private fixture bypassed the explicit operator opt-in")
	}
}

func TestControlSocketRefusesInvalidRequestsBeforeProductAccess(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "hbp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	probe := &probeServer{dir: dir}
	if err := probe.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(probe.close)
	info, err := os.Stat(filepath.Join(dir, "backup-control.sock"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("control socket is not private")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "backup-control.sock"))
	}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport}
	for _, test := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodGet, "/inspect", "", 405},
		{http.MethodPost, "/inspect", "invalid", 400},
		{http.MethodPost, "/unknown", "bkp_" + strings.Repeat("a", 26), 400},
	} {
		request, err := http.NewRequestWithContext(t.Context(), test.method, "http://fixture"+test.path, strings.NewReader(test.body))
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if response.StatusCode != test.status {
			t.Fatalf("status=%d want=%d", response.StatusCode, test.status)
		}
	}
}

type forgetRunner struct {
	backups.Runner
	calls int
}

func (r *forgetRunner) Forget(context.Context, backups.Repo, []string) error { r.calls++; return nil }
func TestForgetEvidenceDelegatesToRealRunnerSurface(t *testing.T) {
	delegate := &forgetRunner{}
	record := &recordRunner{Runner: delegate}
	id := strings.Repeat("a", 64)
	if err := record.Forget(t.Context(), backups.Repo{}, []string{id}); err != nil {
		t.Fatal(err)
	}
	if delegate.calls != 1 || len(record.forgotten) != 1 || record.forgotten[0] != id {
		t.Fatal("forget evidence omitted or did not delegate")
	}
}

type statsRunner struct {
	backups.Runner
	called    bool
	rawCalled bool
}

func (r *statsRunner) RestoreSize(context.Context, backups.Repo, string) (int64, error) {
	r.called = true
	return 42, nil
}

func (r *statsRunner) RawStats(context.Context, backups.Repo) (int64, error) {
	r.rawCalled = true
	return 84, nil
}

func TestRecorderPreservesMeasurementSurfaces(t *testing.T) {
	delegate := &statsRunner{}
	var recorded backups.Runner = &recordRunner{Runner: delegate}
	stats, ok := recorded.(interface {
		RestoreSize(context.Context, backups.Repo, string) (int64, error)
		RawStats(context.Context, backups.Repo) (int64, error)
	})
	if !ok {
		t.Fatal("recorder hides the real runner's measurement capabilities")
	}
	size, err := stats.RestoreSize(t.Context(), backups.Repo{}, strings.Repeat("a", 64))
	if err != nil || size != 42 || !delegate.called {
		t.Fatal("restore-size did not delegate")
	}
	raw, err := stats.RawStats(t.Context(), backups.Repo{})
	if err != nil || raw != 84 || !delegate.rawCalled {
		t.Fatal("raw stats did not delegate")
	}
}

// The fixture writes the operator proxy.json of the shipped CLI; the CLI
// decodes it with DisallowUnknownFields, so drift fails here, not in E2E.
func TestProxyConfigIsTheShippedCLIConfiguration(t *testing.T) {
	dir, state := "/run/gateways/bkt", "/run/state/bkt.json"
	data, err := proxyConfig("192.168.42.2:4443", "/run/cert.pem", "/run/key.pem", "/run/upstream.sock", dir, state)
	if err != nil {
		t.Fatal(err)
	}
	var cfg gatewayproxy.Config
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.DisallowUnknownFields()
	if err := d.Decode(&cfg); err != nil {
		t.Fatal(err)
	}
	for _, field := range []struct{ got, want string }{
		{cfg.Listen, "192.168.42.2:4443"}, {cfg.TLSCert, "/run/cert.pem"}, {cfg.TLSKey, "/run/key.pem"},
		{cfg.Network, "unix"}, {cfg.Upstream, "/run/upstream.sock"}, {cfg.BudgetsFile, filepath.Join(dir, "budgets.json")},
		{cfg.HtpasswdFile, filepath.Join(dir, "htpasswd")}, {cfg.StateFile, state}, {cfg.PathPrefix, ""},
	} {
		if field.got != field.want {
			t.Fatalf("proxy configuration field %q, want %q", field.got, field.want)
		}
	}
	// target_id would make the CLI restart a systemd unit that does not exist here.
	if cfg.TargetID != "" || strings.Contains(string(data), "target_id") {
		t.Fatal("fixture proxy configuration names a systemd target")
	}
}

func TestReloadWaitsOnlyForTheExactAppliedSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		budgets, state := filepath.Join(dir, "budgets.json"), filepath.Join(dir, "state.json")
		if err := os.WriteFile(budgets, []byte(`{"revision":3,"configuration_id":"cfg-b","max_bytes":null,"min_free_bytes":0,"used":0,"uploaded_at_start":0,"repositories":{}}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(state, []byte(`{"applied_revision":3,"configuration_id":"cfg-a"}`), 0600); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		// A stale snapshot is waited for and then left to GatewayFiles' own check.
		if err := waitApplied(t.Context(), root, "budgets.json", state); err != nil || time.Since(start) != 10*time.Second {
			t.Fatal("stale snapshot was not bounded by the reload deadline")
		}
		if err := os.WriteFile(state, []byte(`{"applied_revision":3,"configuration_id":"cfg-b"}`), 0600); err != nil {
			t.Fatal(err)
		}
		start = time.Now()
		if err := waitApplied(t.Context(), root, "budgets.json", state); err != nil || time.Since(start) != 0 {
			t.Fatal("exact applied snapshot was not accepted immediately")
		}
	})
}

func TestInvalidPlanCannotSignalAnotherGateway(t *testing.T) {
	dir := t.TempDir()
	id := ids.New(ids.BackupTarget)
	if err := os.Mkdir(filepath.Join(dir, id), 0700); err != nil {
		t.Fatal(err)
	}
	plan, err := json.Marshal(backups.GatewayPlan{TargetID: id, Kind: "rest-server"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id, "upstream.json"), plan, 0600); err != nil {
		t.Fatal(err)
	}
	hup := make(chan os.Signal, 1)
	g := &gateways{directory: dir, state: dir, routes: map[string]*gateway{
		"gateway_disk": {cancel: func() {}, hup: hup},
	}}
	if err := g.reload(t.Context(), id, false); err == nil {
		t.Fatal("invalid plan accepted")
	}
	select {
	case <-hup:
		t.Fatal("invalid plan signaled another gateway")
	default:
	}
}

func TestProofRetriesOnlyBusyAndHonorsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		calls := 0
		err := retryBusyProbe(ctx, func() error {
			calls++
			if calls == 1 {
				return problem.New(apierrors.BackupRepositoryBusy, "busy")
			}
			return nil
		})
		if err != nil || calls != 2 {
			t.Fatal("proof did not wait for real admission")
		}
		want := errors.New("ordinary failure")
		calls = 0
		err = retryBusyProbe(ctx, func() error { calls++; return want })
		if !errors.Is(err, want) || calls != 1 {
			t.Fatal("proof retried an ordinary failure")
		}
		err = retryBusyProbe(ctx, func() error { return problem.New(apierrors.BackupRepositoryBusy, "busy") })
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("proof ignored its deadline")
		}
	})
}

func TestProbeFailureNamesCodesOnly(t *testing.T) {
	const text = "private location"
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errors.New(text), `{"operation":"inspect","type":"*errors.errorString","code":"internal"}`},
		{fmt.Errorf(text+": %w", problem.New(apierrors.BackupRepositoryBusy, text)), `{"operation":"inspect","type":"*fmt.wrapError","code":"backup_repository_busy"}`},
		{&restic.Error{Code: apierrors.BackupRepositoryBusy, ExitCode: 11}, `{"operation":"inspect","type":"*restic.Error","code":"internal","restic_code":"backup_repository_busy","restic_exit":11}`},
	} {
		var out strings.Builder
		logger := slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey || a.Key == slog.LevelKey || a.Key == slog.MessageKey {
				return slog.Attr{}
			}
			return a
		}}))
		logger.LogAttrs(t.Context(), slog.LevelWarn, "", probeFailure("inspect", tc.err)...)
		if got := strings.TrimSpace(out.String()); got != tc.want {
			t.Errorf("got %s, want %s", got, tc.want)
		}
	}
}
