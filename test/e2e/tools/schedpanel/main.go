// Command schedpanel is the shipped `halvo serve` composition with exactly one
// difference: the schedule service's clock is an offset clock that the E2E
// harness moves through a private Unix socket (SPEC-0007 AC-16, TASK-0066:
// "scheduled time is injected into the harness", no sleeps).
//
// Only the schedule service sees the injected time. Every other service
// (sessions, tokens, NodeLink, backups, databases) keeps the wall clock, so
// the daemon and the panel never disagree about token or assertion times.
// The harness moves the schedule clock back before a schedule is saved (its
// next_run_at then lies in the real past) and returns it to the wall clock;
// the real River dispatcher then finds the slot due on its next 15 s tick and
// the run executes on wall-clock time, with River-scheduled offsets.
//
// run() mirrors internal/panel/cli runServe step by step; keep both in step
// when runServe changes. The control socket is test infrastructure in the
// run's private directory (0600), never a product route.
package main

import (
	"context"
	"crypto/tls"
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
	"sync/atomic"
	"syscall"
	"time"

	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// SocketName is the control socket below HALVO_E2E_RUN_DIR (harness/scheddb.ts).
const SocketName = "schedule-clock.sock"

// maxOffset bounds the injected offset: the flows need about two minutes.
const maxOffset = 24 * time.Hour

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Getenv); err != nil {
		// Configuration and connection errors can carry the DSN: print only
		// the failed step, never the error text.
		step := "serve"
		var failure *stepError
		if errors.As(err, &failure) {
			step = failure.step
		}
		fmt.Fprintln(os.Stderr, "schedule panel fixture failed during", step)
		os.Exit(1)
	}
}

// stepError names the startup step that failed (main prints only the step).
type stepError struct {
	step string
	err  error
}

func (e *stepError) Error() string { return "schedule panel step: " + e.step }
func (e *stepError) Unwrap() error { return e.err }

func failed(step string, err error) error { return &stepError{step: step, err: err} }

// offsetClock is the wall clock plus an offset the harness sets.
type offsetClock struct{ offset atomic.Int64 }

func (c *offsetClock) Now() time.Time { return time.Now().Add(c.Offset()) }

func (c *offsetClock) Offset() time.Duration { return time.Duration(c.offset.Load()) }

func (c *offsetClock) Set(d time.Duration) error {
	if d < -maxOffset || d > maxOffset {
		return errors.New("offset out of range")
	}
	c.offset.Store(int64(d))
	return nil
}

type offsetBody struct {
	Seconds *int64 `json:"seconds"`
}

type offsetView struct {
	OffsetSeconds int64     `json:"offset_seconds"`
	Now           time.Time `json:"now"`
}

// controlHandler serves GET and PUT /offset; nothing else.
func controlHandler(c *offsetClock) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/offset", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
		case http.MethodPut:
			var body offsetBody
			dec := json.NewDecoder(io.LimitReader(r.Body, 1024))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&body); err != nil || body.Seconds == nil {
				http.Error(w, "invalid offset", http.StatusBadRequest)
				return
			}
			if err := c.Set(time.Duration(*body.Seconds) * time.Second); err != nil {
				http.Error(w, "invalid offset", http.StatusBadRequest)
				return
			}
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(offsetView{OffsetSeconds: int64(c.Offset() / time.Second), Now: c.Now().UTC()})
	})
	return mux
}

// listenControl opens the private control socket below the run directory.
func listenControl(ctx context.Context, dir string) (net.Listener, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("private run directory required")
	}
	// The socket's 0600 only holds inside a directory nobody else can enter.
	if info, err := os.Stat(dir); err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("private run directory required")
	}
	path := filepath.Join(dir, SocketName)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

func run(ctx context.Context, args []string, env config.Env) error {
	if len(args) == 0 || args[0] != "serve" {
		return failed("usage", errors.New("usage: schedpanel serve [halvo serve flags]"))
	}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfg, err := config.ParseServe(args[1:], env, fs)
	if err != nil {
		return failed("config", err)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	scheduleClock := &offsetClock{}
	control, err := listenControl(ctx, env("HALVO_E2E_RUN_DIR"))
	if err != nil {
		return failed("control-socket", err)
	}
	controlServer := &http.Server{Handler: controlHandler(scheduleClock), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = controlServer.Serve(control) }()
	defer func() { _ = controlServer.Close() }()

	// From here on: internal/panel/cli runServe, plus the schedule clock.
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return failed("database", err)
	}
	defer pool.Close()
	signing, err := keys.LoadSigning(ctx, pool, cfg.MasterKeyFile)
	if err != nil {
		return failed("keys", err)
	}
	master, err := keys.LoadMasterKey(cfg.MasterKeyFile)
	if err != nil {
		return failed("keys", err)
	}
	a, err := app.New(app.Options{
		PanelListeners: []string{cfg.Listen},
		Pool:           pool, Logger: logger, PublicURL: cfg.PublicURL, Dev: cfg.Dev,
		Signing: signing, Master: master, Workers: 20, Env: settings.Env(env),
		BackupRuntime: backups.RuntimeOptions{ResticPath: cfg.ResticPath, GatewayDirectory: cfg.BackupGatewayDirectory, GatewayStateDirectory: cfg.BackupGatewayStateDirectory},
	})
	if err != nil {
		return failed("panel", err)
	}
	// The one difference to runServe. The River workers read the service's
	// clock on every call, so replacing it before River starts covers the
	// dispatcher, the run state machine and schedule saves alike.
	a.Schedules.Clock = scheduleClock
	if err := a.Backups.VerifyRuntime(ctx); err != nil {
		return err
	}
	if err := a.Backups.ConfigureThrottle(cfg.BackupThrottleLimit, cfg.BackupThrottlePeriod); err != nil {
		return err
	}
	var tlsConfig *tls.Config
	if cfg.TLSCertFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.TLSCertFile, cfg.TLSKeyFile)
		if err != nil {
			return err
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	srv, err := httpserver.New(httpserver.Config{Handler: a.Handler, TLSConfig: tlsConfig, Dev: cfg.Dev, Logger: logger})
	if err != nil {
		return err
	}
	if err := a.River.Start(ctx); err != nil {
		return failed("jobs", err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = a.River.Stop(stopCtx)
	}()
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return failed("listen", err)
	}
	defer func() { _ = ln.Close() }()
	protectionConfig := databases.ProtectedConfig{Listeners: []string{ln.Addr().String()}, PublicURL: cfg.PublicURL, DSNEndpoints: []databases.Endpoint{{Host: pool.Config().ConnConfig.Host, Port: pool.Config().ConnConfig.Port}}}
	for _, fallback := range pool.Config().ConnConfig.Fallbacks {
		protectionConfig.DSNEndpoints = append(protectionConfig.DSNEndpoints, databases.Endpoint{Host: fallback.Host, Port: fallback.Port})
	}
	a.Databases.Client.Protection = func(ctx context.Context) (databases.Protection, error) {
		return databases.DiscoverProtection(ctx, pool, protectionConfig)
	}
	if err := a.NodeSettings.RefreshProtection(ctx); err != nil {
		logger.WarnContext(ctx, "Database host protection unavailable; database host dials remain blocked")
	}
	if err := a.NodeSettings.BumpOnStart(ctx); err != nil {
		return err
	}
	logger.Info("panel listening", "addr", ln.Addr().String(), "public_url", cfg.PublicURL.String(), "dev", cfg.Dev, "schedule_clock", "injected")
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		return nil
	}
}
