//go:build halvo_e2e

package platform

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/selfupdate"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/version"
	"google.golang.org/protobuf/encoding/protojson"
)

// E2EUpdateNode is `halvod e2e-update-node`, which exists only in halvo_e2e
// builds (release builds never contain this file). It is the daemon of the
// halvo_systemd self-update test (SPEC-0012 AC-05, D47(3)): the real
// self-update with the real journal, release fetch, transient updater unit,
// dpkg and systemd restart, with the panel link replaced by files. After its
// start it counts as reconnected (the authenticated Hello of halvod run);
// commands arrive as protojson files in <e2e-dir>/inbox, results and samples
// leave through <e2e-dir>/outbox and <e2e-dir>/samples.jsonl.
func E2EUpdateNode(args []string) int {
	f := flag.NewFlagSet("halvod e2e-update-node", flag.ContinueOnError)
	stateDir := f.String("state-dir", config.DefaultStateDir, "node state")
	updateDir := f.String("update-dir", selfupdate.DefaultDir, "update directory")
	releaseURL := f.String("release-url", "", "release source")
	e2eDir := f.String("e2e-dir", "/var/lib/halvo-e2e", "file link")
	exitAfter := f.Duration("exit-after", 0, "crash (exit 1) after this long: the crash-looping release of the test")
	if err := f.Parse(args); err != nil {
		return 2
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if *exitAfter > 0 {
		time.AfterFunc(*exitAfter, func() {
			_, _ = io.WriteString(os.Stderr, "e2e update node: simulated crash\n")
			os.Exit(1)
		})
	}
	logger := NewLogger(os.Stderr)
	if err := e2eUpdateNode(ctx, *stateDir, *updateDir, *releaseURL, *e2eDir); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("e2e update node failed", "error", err.Error())
		return 1
	}
	return 0
}

func e2eUpdateNode(ctx context.Context, stateDir, updateDir, releaseURL, e2eDir string) error {
	logger := NewLogger(os.Stderr)
	state, _, err := enroll.Load(stateDir)
	if err != nil {
		return err
	}
	db, err := store.Open(ctx, stateDir, state.Epoch)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	dir, err := selfupdate.OpenDir(updateDir)
	if err != nil {
		return err
	}
	defer dir.Close()
	fetcher, ferr := releaseFetcher(releaseURL)
	svc, err := selfupdate.New(selfupdate.Options{Dir: dir, Journal: db, Fetcher: fetcher, FetcherErr: ferr, System: selfupdate.ExecSystem{},
		Platform: selfupdate.HostPlatform(), Installed: version.Version, DaemonArgs: []string{"--state-dir", stateDir, "--update-dir", updateDir},
		CheckTimeout: checkTimeout(), Logger: logger})
	if err != nil {
		return err
	}
	defer svc.Close()
	svc.Poll(ctx)
	svc.Connected(ctx)
	logger.Info("e2e update node running", "version", version.Version)
	go svc.Run(ctx)
	for _, sub := range []string{"inbox", "accepted", "outbox"} {
		if err = os.MkdirAll(filepath.Join(e2eDir, sub), 0o700); err != nil {
			return err
		}
	}
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		if err = e2eStep(ctx, svc, db, e2eDir); err != nil {
			logger.Error("e2e link step failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func e2eStep(ctx context.Context, svc *selfupdate.Service, db *store.Store, e2eDir string) error {
	inbox, err := filepath.Glob(filepath.Join(e2eDir, "inbox", "*.json"))
	if err != nil {
		return err
	}
	for _, p := range inbox {
		data, err := os.ReadFile(p) //nolint:gosec // the test's own file link
		if err != nil {
			return err
		}
		var c daemonv1.Command
		if err = protojson.Unmarshal(data, &c); err != nil {
			return err
		}
		res, err := svc.Submit(ctx, &c)
		if err != nil {
			return err
		}
		out, _ := protojson.Marshal(res)
		if err = os.WriteFile(filepath.Join(e2eDir, "accepted", c.GetCommandId()+".json"), out, 0o600); err != nil {
			return err
		}
		if err = os.Remove(p); err != nil {
			return err
		}
	}
	accepted, err := filepath.Glob(filepath.Join(e2eDir, "accepted", "*.json"))
	if err != nil {
		return err
	}
	for _, p := range accepted {
		id := strings.TrimSuffix(filepath.Base(p), ".json")
		out := filepath.Join(e2eDir, "outbox", id+".json")
		if _, err := os.Stat(out); err == nil {
			continue
		}
		c, err := db.Command(ctx, id)
		if err != nil || c == nil || c.Phase != "done" {
			continue
		}
		data, _ := protojson.Marshal(c.Result())
		if err = os.WriteFile(out, data, 0o600); err != nil {
			return err
		}
	}
	for _, r := range svc.Reports() {
		data, _ := protojson.Marshal(r.GetUpdateStatus())
		f, err := os.OpenFile(filepath.Join(e2eDir, "samples.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600) //nolint:gosec // the test's own file link
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(f, string(data))
		_ = f.Close()
	}
	return nil
}

// E2EFileServer is `halvod e2e-file-server --dir D --listen ADDR`, the
// local release host of the halvo_systemd test (halvo_e2e builds only).
func E2EFileServer(args []string) int {
	f := flag.NewFlagSet("halvod e2e-file-server", flag.ContinueOnError)
	root := f.String("dir", "/srv/release", "served directory")
	listen := f.String("listen", "127.0.0.1:7800", "loopback listener")
	if err := f.Parse(args); err != nil {
		return 2
	}
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", *listen)
	if err != nil {
		_, _ = io.WriteString(os.Stderr, err.Error()+"\n")
		return 1
	}
	srv := &http.Server{Handler: http.FileServer(http.Dir(*root)), ReadHeaderTimeout: 10 * time.Second}
	if err = srv.Serve(l); err != nil {
		_, _ = io.WriteString(os.Stderr, err.Error()+"\n")
		return 1
	}
	return 0
}
