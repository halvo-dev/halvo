package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/backups/gatewayctl"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0012 D55 (TASK-0157 F3): `halvo backup-gateway-helper` reads its
// database URL credential, accepts requests only for gateway targets the
// database knows and runs the unit operation; it refuses to run as non-root.
func TestGatewayHelperCommand(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	creds, spool, temp, results, root := filepath.Join(base, "creds"), filepath.Join(base, "spool"), filepath.Join(base, "tmp"), filepath.Join(base, "results"), filepath.Join(base, "disk")
	for _, d := range []string{creds, spool, temp, root} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(creds, "database-url"), []byte(p.DBURL.Reveal()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	disk, local, unknown := ids.New(ids.BackupTarget), ids.New(ids.BackupTarget), ids.New(ids.BackupTarget)
	for _, row := range [][]any{{disk, "gateway_disk", root}, {local, "node_local", nil}} {
		if _, err := p.Pool.Exec(context.Background(), `INSERT INTO backups.targets (id, name, kind, root, gateway_url, created_at) VALUES ($1, $1, $2, $3, CASE WHEN $2 = 'node_local' THEN NULL ELSE 'https://gateway.invalid' END, now())`, row...); err != nil {
			t.Fatal(err)
		}
	}
	var calls [][]string
	deps := gatewayHelperDeps{isRoot: func() bool { return true }, halvoUID: func() (int, int, error) { return os.Getuid(), os.Getgid(), nil },
		systemctl: func(_ context.Context, args ...string) error { calls = append(calls, args); return nil },
		helper: gatewayctl.Helper{Spool: spool, Results: results, DropIns: filepath.Join(base, "run-systemd"),
			Bases: []string{base}, RootOwner: os.Getuid(), CheckRoot: func(string, int) error { return nil }}}
	var logs bytes.Buffer
	std := IO{Stdout: io.Discard, Stderr: io.Discard, Env: func(k string) string {
		if k == "CREDENTIALS_DIRECTORY" {
			return creds
		}
		return ""
	}}
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	client := gatewayctl.Client{Spool: spool, Temp: temp, Results: results, Timeout: time.Minute,
		Wait: func(ctx context.Context, _ time.Duration) error { return runGatewayHelper(ctx, nil, std, logger, deps) }}

	if err := client.Do(t.Context(), gatewayctl.Request{TargetID: disk, Unit: gatewayctl.UnitUpstream, Verb: gatewayctl.VerbStart}); err != nil {
		t.Fatalf("disk upstream: %v\n%s", err, logs.String())
	}
	unit := "halvo-backup-gateway@" + disk + ".service"
	if !slices.EqualFunc(calls, [][]string{{"daemon-reload"}, {"start", "--", unit}}, slices.Equal) {
		t.Fatalf("calls %v", calls)
	}
	dropIn, err := os.ReadFile(filepath.Join(base, "run-systemd", unit+".d", "50-halvo-root.conf"))
	if err != nil || !strings.Contains(string(dropIn), "ReadWritePaths="+root+"\n") {
		t.Fatalf("drop-in %q %v", dropIn, err)
	}
	calls = nil
	for _, r := range []gatewayctl.Request{{TargetID: local, Unit: gatewayctl.UnitProxy, Verb: gatewayctl.VerbStart}, {TargetID: unknown, Unit: gatewayctl.UnitProxy, Verb: gatewayctl.VerbStart}} {
		if err := client.Do(t.Context(), r); !errors.Is(err, gatewayctl.ErrNotApplied) {
			t.Fatalf("%+v: %v", r, err)
		}
	}
	if len(calls) != 0 {
		t.Fatalf("refused requests ran systemctl: %v", calls)
	}
	if strings.Contains(logs.String(), p.DBURL.Reveal()) {
		t.Fatal("the database URL was logged")
	}

	deps.isRoot = func() bool { return false }
	if err := runGatewayHelper(t.Context(), nil, std, logger, deps); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("non-root: %v", err)
	}
	deps.isRoot = func() bool { return true }
	std.Env = func(string) string { return "" }
	if err := runGatewayHelper(t.Context(), nil, std, logger, deps); err == nil || !strings.Contains(err.Error(), "database-url") {
		t.Fatalf("without the credential: %v", err)
	}
}
