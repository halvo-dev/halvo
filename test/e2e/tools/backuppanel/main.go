// Command backuppanel composes the real panel with run-local gateway services.
// Its control socket is private test infrastructure, never a product route.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/platform/atomicfile"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/ids"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx); err != nil {
		// Detailed child/backend errors can contain credentials; do not print them.
		var failure *fixtureFailure
		if errors.As(err, &failure) {
			fmt.Fprintln(os.Stderr, "backup fixture failed during", failure.step, "permission_denied", errors.Is(err, os.ErrPermission), "missing_file", errors.Is(err, os.ErrNotExist))
		} else {
			fmt.Fprintln(os.Stderr, "backup fixture failed")
		}
		os.Exit(1)
	}
}

type fixtureFailure struct {
	step  string
	cause error
}

func (e *fixtureFailure) Error() string   { return "backup fixture step: " + e.step }
func (e *fixtureFailure) Unwrap() error   { return e.cause }
func failed(step string, err error) error { return &fixtureFailure{step: step, cause: err} }

func run(ctx context.Context) error {
	if len(os.Args) < 2 {
		return errors.New("missing mode")
	}
	if os.Args[1] == "control" {
		return controlClient(ctx)
	}
	if os.Args[1] != "serve" || runtime.GOOS != "linux" {
		return errors.New("backup E2E requires Linux")
	}
	dir := os.Getenv("HALVO_E2E_RUN_DIR")
	if !filepath.IsAbs(dir) {
		return errors.New("private run directory required")
	}
	if err := atomicfile.Write(filepath.Join(dir, "backup-panel.pid"), []byte(strconv.Itoa(os.Getpid()))); err != nil {
		return failed("pid-file", err)
	}
	cfg, err := config.ParseServe(os.Args[2:], os.Getenv, flag.NewFlagSet("serve", flag.ContinueOnError))
	if err != nil {
		return failed("serve-config", err)
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return failed("database", err)
	}
	defer pool.Close()
	master, err := keys.LoadMasterKey(cfg.MasterKeyFile)
	if err != nil {
		return failed("master-key", err)
	}
	if err := initializeRecovery(ctx, dir, cfg.MasterKeyFile); err != nil {
		return failed("recovery-init", err)
	}
	signing, err := keys.LoadSigning(ctx, pool, cfg.MasterKeyFile)
	if err != nil {
		return failed("signing-key", err)
	}
	fixture, err := newGateways(ctx, dir, cfg.ResticPath)
	if err != nil {
		return failed("gateways", err)
	}
	defer func() { _ = fixture.close() }()
	// The regular adapter supplies target probes and S3 measurement, retaining
	// the exact production CONNECT policy and the explicit private DNS answer.
	options := fixture.options()
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	record := &recordRunner{Runner: backups.SharedRunner{BinaryPath: cfg.ResticPath}}
	panel, err := app.New(app.Options{Pool: pool, Clock: clock.System{}, Logger: logger,
		PublicURL: cfg.PublicURL, Dev: cfg.Dev, Signing: signing, Master: master,
		Workers: 20, BackupRuntime: options, BackupRunner: record})
	if err != nil {
		return failed("panel", err)
	}
	// SPEC-0011 D24 (TASK-0110): the servers service reads an offset clock
	// the transfer suite moves past CommitGiveUp; zero is the wall clock.
	// Set before River starts and before the listener serves.
	servers := &serversClock{}
	panel.Servers.Clock = servers
	// ConfigureRuntime constructed the real probe callback using this service.
	defaultFiles, ok := panel.Backups.Gateway.(*backups.GatewayFiles)
	if !ok {
		return errors.New("missing gateway files adapter")
	}
	defaultFiles.Reload = fixture.reload
	fixture.service = panel.Backups
	if err := panel.River.Start(ctx); err != nil {
		return failed("river", err)
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_ = panel.River.Stop(stop)
	}()
	control := &probeServer{panel: panel, pool: pool, fixture: fixture, record: record,
		database: cfg.DatabaseURL, masterPath: cfg.MasterKeyFile, dir: dir, servers: servers, logger: logger}
	if err := control.start(ctx); err != nil {
		return failed("control-listener", err)
	}
	defer control.close()
	server, err := httpserver.New(httpserver.Config{Handler: panel.Handler, Dev: cfg.Dev, Logger: logger})
	if err != nil {
		return err
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		return server.Shutdown(stop)
	}
}

func controlClient(ctx context.Context) error {
	if len(os.Args) != 4 {
		return errors.New("control operation and backup ID required")
	}
	operation := os.Args[2]
	switch operation {
	case "inspect", "protect", "offline", "idle":
		if !ids.Valid(ids.Backup, os.Args[3]) {
			return errors.New("control operation and backup ID required")
		}
	case "servers-clock":
		if _, err := parseServersClockOffset(os.Args[3]); err != nil {
			return err
		}
	default:
		return errors.New("unknown control operation")
	}
	socket := filepath.Join(fixtureWorkDir(os.Getenv("HALVO_E2E_RUN_DIR")), "backup-control.sock")
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return err
	}
	defer func() { _ = connection.Close() }()
	if err := connection.SetDeadline(time.Now().Add(3 * time.Minute)); err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://fixture/", strings.NewReader(os.Args[3]))
	if err != nil {
		return err
	}
	request.URL.Path = "/" + operation
	if err := request.Write(connection); err != nil {
		return err
	}
	response, err := http.ReadResponse(bufio.NewReader(connection), request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return errors.New("probe refused")
	}
	var proof json.RawMessage
	if json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&proof) != nil {
		return errors.New("invalid probe proof")
	}
	_, err = os.Stdout.Write(proof)
	return err
}
