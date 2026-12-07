package cli_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/settings"
)

func TestServeBumpsNodeSettingsOnceOnEveryStartDespiteDiscoveryFailure(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	// Measure ordinary restarts at an already accepted origin. A separate
	// domain transition correctly bumps settings as well as the startup bump.
	if _, err := p.App.Settings.Update(t.Context(), activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}, map[string]settings.Change{"app.public_url": {Value: "https://halvo-protection-test.invalid"}}); err != nil {
		t.Fatal(err)
	}
	d := p.EnrollNode("startup-revision")
	d.MustHello(t)
	var before int64
	if err := p.Pool.QueryRow(t.Context(), `UPDATE infra.nodes SET settings_revision=floor(extract(epoch FROM clock_timestamp())*1000000)::bigint+3600000000 WHERE id=$1 RETURNING settings_revision`, d.NodeID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{config.EnvDatabaseURL: p.DBURL.Reveal(), config.EnvMasterKeyFile: p.KeyPath, config.EnvPublicURL: "https://halvo-protection-test.invalid"}
	for start := 1; start <= 2; start++ {
		ctx, cancel := context.WithCancel(t.Context())
		ready, done := make(chan string, 1), make(chan int, 1)
		go func() {
			done <- cli.Main(ctx, []string{"serve", "--dev", "--listen", "127.0.0.1:0"}, cli.IO{Env: func(k string) string { return env[k] }, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard, Ready: func(address string) { ready <- address }})
		}()
		select {
		case <-ready:
			cancel()
		case code := <-done:
			cancel()
			t.Fatalf("serve aborted: %d", code)
		case <-time.After(20 * time.Second):
			cancel()
			<-done
			t.Fatal("serve never became ready")
		}
		if code := <-done; code != 0 {
			t.Fatalf("serve exit=%d", code)
		}
		var current int64
		if err := p.Pool.QueryRow(t.Context(), `SELECT settings_revision FROM infra.nodes WHERE id=$1`, d.NodeID).Scan(&current); err != nil {
			t.Fatal(err)
		}
		if current != before+int64(start) {
			t.Fatalf("panel start %d: revision=%d want=%d", start, current, before+int64(start))
		}
	}
}

func TestServeSurvivesProtectionDiscoveryFailure(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := make(chan string, 1)
	done := make(chan int, 1)
	var logs bytes.Buffer
	env := map[string]string{config.EnvDatabaseURL: p.DBURL.Reveal(), config.EnvMasterKeyFile: p.KeyPath, config.EnvPublicURL: "https://halvo-protection-test.invalid"}
	go func() {
		done <- cli.Main(ctx, []string{"serve", "--dev", "--listen", "127.0.0.1:0"}, cli.IO{Env: func(k string) string { return env[k] }, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: &logs, Ready: func(address string) { ready <- address }})
	}()
	select {
	case <-ready:
		cancel()
	case code := <-done:
		t.Fatalf("serve aborted on unavailable protection: exit %d", code)
	case <-time.After(20 * time.Second):
		t.Fatal("serve never became ready")
	}
	if code := <-done; code != 0 {
		t.Fatalf("serve exit=%d", code)
	}
	if !strings.Contains(logs.String(), "protection unavailable") {
		t.Fatal("protection failure did not produce a safe warning")
	}
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, `"level":"WARN"`) && strings.Contains(line, "halvo-protection-test.invalid") {
			t.Fatal("protection warning exposed address details")
		}
	}
}

func TestServeAdoptsAcceptedEnvironmentOriginForTLS(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	const next = "https://next.example.com"
	tlsDir := t.TempDir()
	env := map[string]string{
		config.EnvDatabaseURL: p.DBURL.Reveal(), config.EnvMasterKeyFile: p.KeyPath, config.EnvPublicURL: next,
		"HALVO_TLS_AUTO": "true", "HALVO_TLS_DIR": tlsDir, "HALVO_ACME_DIR": t.TempDir(), "HALVO_HTTP_LISTEN": "127.0.0.1:0", "HALVO_DATA_DIR": t.TempDir(),
	}
	ctx, cancel := context.WithCancel(t.Context())
	done, ready := make(chan int, 1), make(chan string, 1)
	go func() {
		done <- cli.Main(ctx, []string{"serve", "--dev", "--listen", "127.0.0.1:0"}, cli.IO{Env: func(k string) string { return env[k] }, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard, Ready: func(address string) { ready <- address }})
	}()
	select {
	case <-ready:
		cancel()
	case code := <-done:
		cancel()
		t.Fatalf("serve aborted: %d", code)
	case <-time.After(20 * time.Second):
		cancel()
		<-done
		t.Fatal("serve never became ready")
	}
	if code := <-done; code != 0 {
		t.Fatalf("serve exit=%d", code)
	}
	root, err := os.OpenRoot(tlsDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile("self-signed.crt")
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatal("missing certificate")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := leaf.VerifyHostname("next.example.com"); err != nil {
		t.Fatal("listener TLS used the previous public origin", err)
	}
	if p.App.Infra.PanelOrigin() != next {
		t.Fatal("startup did not publish the accepted origin")
	}
}
