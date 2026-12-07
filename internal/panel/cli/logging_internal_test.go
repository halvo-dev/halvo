package cli

import (
	"bytes"
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/config"
)

// SPEC-0010 D12, D34, D50: serve logs redacted JSON to standard error and
// to the 0700 log directory; the database password is a known secret; an
// unavailable default directory only warns (the one-command install path
// is unchanged), an explicit one stops serve.
func TestServeLogging(t *testing.T) {
	const leak = "serve-db-" + "Passw0rd"
	pool, err := pgxpool.New(context.Background(), "postgres://halvo:"+leak+"@127.0.0.1:1/halvo") // never connects
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	dir := filepath.Join(t.TempDir(), "log")
	var stderr bytes.Buffer
	std := IO{Stderr: &stderr, Clock: clock.System{}}
	logger, opts, closeLogs, err := serveLogging(config.Serve{LogDir: dir, LogDirSet: true, MasterKeyFile: "/var/lib/halvo/panel/master.key"}, pool, std)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLogs()
	logger.Error("connect failed", "error", "password authentication failed for "+leak)
	logger.Debug("hidden at info")
	if opts.LogFiles == nil || opts.Redactor == nil || opts.LogLevel == nil || opts.DataDir != "/var/lib/halvo/panel" {
		t.Fatalf("%+v", opts)
	}
	st, err := os.Stat(dir)
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("directory: %v %v", st, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("%d files", len(entries))
	}
	file, _ := fs.ReadFile(os.DirFS(dir), entries[0].Name())
	for where, text := range map[string]string{"stderr": stderr.String(), "file": string(file)} {
		if strings.Contains(text, leak) || !strings.Contains(text, "connect failed") || strings.Contains(text, "hidden at info") {
			t.Errorf("%s: %q", where, text)
		}
	}
	// An unwritable default: serve starts without files and warns.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	_, opts, _, err = serveLogging(config.Serve{LogDir: filepath.Join(blocker, "log")}, pool, std)
	if err != nil || opts.LogFiles != nil || !strings.Contains(stderr.String(), "Panel log directory unavailable") {
		t.Fatalf("default: %v %+v %q", err, opts, stderr.String())
	}
	if _, _, _, err := serveLogging(config.Serve{LogDir: filepath.Join(blocker, "log"), LogDirSet: true}, pool, std); err == nil {
		t.Fatal("an explicit unusable --log-dir did not stop serve")
	}
	// rv0093 F3: an existing shared directory is never chmod-ed; named
	// explicitly it stops serve, as the default it only warns.
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(shared, wideMode(0o755)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, wideMode(0o755)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := serveLogging(config.Serve{LogDir: shared, LogDirSet: true}, pool, std); err == nil {
		t.Fatal("an explicit shared --log-dir did not stop serve")
	}
	stderr.Reset()
	_, opts, closeShared, err := serveLogging(config.Serve{LogDir: shared}, pool, std)
	if err != nil || opts.LogFiles == nil || !strings.Contains(stderr.String(), "not private") {
		t.Fatalf("default shared: %v %q", err, stderr.String())
	}
	closeShared()
	if st, _ := os.Stat(shared); st.Mode().Perm() != 0o755 {
		t.Fatalf("shared directory changed to %v", st.Mode().Perm())
	}
}

// wideMode is a deliberately wide mode of a fixture: the directory or file
// another tool left behind (the code under test must not widen or reuse it).
func wideMode(m uint32) fs.FileMode { return fs.FileMode(m) }

// SPEC-0014 D6 (TASK-0135): --log-level/HALVO_LOG_LEVEL set the base
// verbosity of serve's logger (standard error and the D50 files); an
// invalid level fails the start.
func TestServeLogLevel(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://halvo@127.0.0.1:1/halvo") // never connects
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	env := func(m map[string]string) config.Env { return func(k string) string { return m[k] } }
	base := map[string]string{config.EnvDatabaseURL: "postgres://halvo@db/halvo", config.EnvPublicURL: "http://127.0.0.1:8080", config.EnvLogLevel: "warn"}
	cfg, err := config.ParseServe([]string{"--dev", "--listen", "127.0.0.1:8080"}, env(base), nil)
	if err != nil || cfg.LogLevel != slog.LevelWarn {
		t.Fatalf("HALVO_LOG_LEVEL: %v %v", cfg.LogLevel, err)
	}
	if cfg, err = config.ParseServe([]string{"--dev", "--listen", "127.0.0.1:8080", "--log-level", "error"}, env(base), nil); err != nil || cfg.LogLevel != slog.LevelError {
		t.Fatalf("--log-level beats the variable: %v %v", cfg.LogLevel, err)
	}
	// Review N2: the flag beats an invalid variable; any case is accepted.
	base[config.EnvLogLevel] = "verbose"
	if cfg, err = config.ParseServe([]string{"--dev", "--listen", "127.0.0.1:8080", "--log-level", "DEBUG"}, env(base), nil); err != nil || cfg.LogLevel != slog.LevelDebug {
		t.Fatalf("--log-level DEBUG over an invalid variable: %v %v", cfg.LogLevel, err)
	}
	if _, err = config.ParseServe([]string{"--dev", "--listen", "127.0.0.1:8080"}, env(base), nil); err == nil {
		t.Fatal("an invalid level was accepted")
	}
	var stderr bytes.Buffer
	cfg = config.Serve{LogDir: filepath.Join(t.TempDir(), "log"), LogDirSet: true, LogLevel: slog.LevelWarn}
	logger, opts, closeLogs, err := serveLogging(cfg, pool, IO{Stderr: &stderr, Clock: clock.System{}})
	if err != nil {
		t.Fatal(err)
	}
	defer closeLogs()
	logger.Info("hidden at warn")
	logger.Warn("shown at warn")
	if opts.BaseLevel != slog.LevelWarn || strings.Contains(stderr.String(), "hidden at warn") || !strings.Contains(stderr.String(), "shown at warn") {
		t.Fatalf("base %v, stderr %s", opts.BaseLevel, stderr.String())
	}
	// Every other command: an invalid HALVO_LOG_LEVEL fails before it runs.
	var out bytes.Buffer
	if code := Main(context.Background(), []string{"info"}, IO{Stdout: &out, Stderr: &out, Env: env(map[string]string{config.EnvLogLevel: "loud"})}); code != 1 || !strings.Contains(out.String(), config.EnvLogLevel) {
		t.Fatalf("invalid level: %d %s", code, out.String())
	}
}
