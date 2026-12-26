package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/platform/atomicfile"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/recovery"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type recordRunner struct {
	backups.Runner
	mu        sync.Mutex
	forgotten []string
}

func (r *recordRunner) Forget(ctx context.Context, repo backups.Repo, snapshots []string) error {
	err := r.Runner.Forget(ctx, repo, snapshots)
	if err == nil {
		r.mu.Lock()
		r.forgotten = append(r.forgotten, snapshots...)
		r.mu.Unlock()
	}
	return err
}

// Restore preparation discovers this optional capability by type assertion;
// embedding the smaller Runner interface must not hide the real adapter.
func (r *recordRunner) RestoreSize(ctx context.Context, repo backups.Repo, snapshot string) (int64, error) {
	stats, ok := r.Runner.(interface {
		RestoreSize(context.Context, backups.Repo, string) (int64, error)
	})
	if !ok {
		return 0, errors.New("runner has no restore-size capability")
	}
	return stats.RestoreSize(ctx, repo, snapshot)
}

func (r *recordRunner) RawStats(ctx context.Context, repo backups.Repo) (int64, error) {
	stats, ok := r.Runner.(interface {
		RawStats(context.Context, backups.Repo) (int64, error)
	})
	if !ok {
		return 0, errors.New("runner has no raw-statistics capability")
	}
	return stats.RawStats(ctx, repo)
}

// Direct proof calls retain River's retry semantics for admission conflicts.
func retryBusyProbe(ctx context.Context, operation func() error) error {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := operation()
		if problem.CodeOf(err) != apierrors.BackupRepositoryBusy {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

type probeServer struct {
	panel           *app.App
	pool            *pgxpool.Pool
	fixture         *gateways
	record          *recordRunner
	database        secret.Secret
	masterPath, dir string
	server          *http.Server
	servers         *serversClock
	logger          *slog.Logger
}

// probeFailure names a failure by its stable codes only: the text of an error
// can hold credentials or repository locations.
func probeFailure(operation string, err error) []slog.Attr {
	attrs := []slog.Attr{slog.String("operation", operation), slog.String("type", fmt.Sprintf("%T", err)), slog.String("code", string(problem.CodeOf(err)))}
	var child *restic.Error
	if errors.As(err, &child) {
		attrs = append(attrs, slog.String("restic_code", string(child.Code)), slog.Int("restic_exit", child.ExitCode))
	}
	return attrs
}

func (s *probeServer) start(ctx context.Context) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", filepath.Join(fixtureWorkDir(s.dir), "backup-control.sock"))
	if err != nil {
		return err
	}
	if err := os.Chmod(filepath.Join(fixtureWorkDir(s.dir), "backup-control.sock"), 0600); err != nil {
		_ = listener.Close()
		return err
	}
	s.server = &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 128))
		if err == nil && r.URL.Path == "/servers-clock" {
			// SPEC-0011 D24 (TASK-0110): no backup ID, an offset in seconds.
			offset, perr := parseServersClockOffset(string(data))
			if perr != nil || s.servers == nil {
				http.Error(w, "servers clock offset", 400)
				return
			}
			s.servers.offset.Store(int64(offset))
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"servers_clock_offset_seconds": int64(offset / time.Second)})
			return
		}
		if err != nil || !ids.Valid(ids.Backup, string(data)) {
			http.Error(w, "backup ID", 400)
			return
		}
		operation := strings.TrimPrefix(r.URL.Path, "/")
		if operation != "inspect" && operation != "protect" && operation != "offline" && operation != "idle" {
			http.Error(w, "operation", 400)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		proof, err := s.probe(ctx, operation, string(data))
		if err != nil {
			if s.logger != nil {
				s.logger.LogAttrs(ctx, slog.LevelWarn, "backup probe failed", probeFailure(operation, err)...)
			}
			http.Error(w, "probe failed", 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(proof)
	})}
	go func() { _ = s.server.Serve(listener) }()
	return nil
}
func (s *probeServer) close() {
	if s.server != nil {
		_ = s.server.Close()
	}
}

// Wait for real maintenance to finish; never cancel it, rewrite its state or
// assume an unseen process has ended. This is a read-only fixture precondition.
func (s *probeServer) idle(ctx context.Context, repository string) error {
	return retryBusyProbe(ctx, func() error {
		var busy bool
		err := s.pool.QueryRow(ctx, `SELECT
 EXISTS(SELECT 1 FROM backups.repository_leases WHERE repository_id=$1 AND ended_at IS NULL
 AND now() <= coalesce(confirmed_deadline,command_expires_at+make_interval(secs=>max_duration_seconds::double precision))+interval '2 minutes')
 OR EXISTS(SELECT 1 FROM river_job WHERE kind='backups.infrastructure'
 AND args->>'repository_id'=$1 AND args->>'operation' IN ('init','recovery','check','sample','scan','measure','prune','unlock','suspicious_delete')
 AND state IN ('available','running','retryable','scheduled','pending'))`, repository).Scan(&busy)
		if err != nil {
			return err
		}
		if busy {
			return problem.New(apierrors.BackupRepositoryBusy, "Fixture maintenance is still active.")
		}
		return nil
	})
}

func (s *probeServer) probe(ctx context.Context, operation, id string) (map[string]any, error) {
	var repository, snapshot string
	if err := s.pool.QueryRow(ctx, `SELECT repository_id,coalesce(snapshot_id,'') FROM backups.backups WHERE id=$1`, id).Scan(&repository, &snapshot); err != nil {
		return nil, err
	}
	repo, err := s.panel.Backups.Repository(ctx, nil, repository)
	if err != nil {
		return nil, err
	}
	if err := s.catalog(ctx, repo); err != nil {
		return nil, err
	}
	if operation == "idle" {
		if err := s.idle(ctx, repository); err != nil {
			return nil, err
		}
		return map[string]any{"repository_id": repository, "idle": true}, nil
	}
	if snapshot == "" {
		return nil, errors.New("probe requires a completed snapshot")
	}
	if operation == "offline" {
		return s.offline(ctx, repo, snapshot)
	}
	target, err := s.panel.Backups.Target(ctx, nil, repo.TargetID)
	if err != nil {
		return nil, err
	}
	if target.View.Kind == "node_local" {
		return map[string]any{"repository_id": repository}, nil
	}
	// A finished backup starts a scan and a measurement of the same repository.
	// The listing below reads it with restic, so it waits until they are done.
	if err := s.idle(ctx, repository); err != nil {
		return nil, err
	}
	full, err := s.panel.Backups.FullAccess(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer full.Close()
	proof := map[string]any{"repository_id": repository}
	if operation == "protect" {
		access, err := s.panel.Backups.Access(ctx, repo)
		if err != nil {
			return nil, err
		}
		// The same node credential and path first read the snapshot (200), so
		// the DELETE refusal is append-only policy, not a bad path or login.
		client := s.fixture.nodeClient()
		statuses := map[string]int{}
		for _, method := range []string{http.MethodGet, http.MethodDelete} {
			request, err := http.NewRequestWithContext(ctx, method, repositoryURL(access.Location)+"snapshots/"+snapshot, nil)
			if err != nil {
				return nil, err
			}
			request.SetBasicAuth(access.User.Reveal(), access.Pass.Reveal())
			response, err := client.Do(request)
			if err != nil {
				return nil, err
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
			_ = response.Body.Close()
			statuses[method] = response.StatusCode
		}
		if statuses[http.MethodDelete] < 400 {
			return nil, errors.New("node deleted a snapshot")
		}
		proof["read_status"] = statuses[http.MethodGet]
		proof["delete_status"] = statuses[http.MethodDelete]
		dir, err := os.MkdirTemp(s.dir, "injection-")
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, "backdated.txt"), []byte("untrusted backdated snapshot\n"), 0600); err != nil {
			return nil, err
		}
		var output bytes.Buffer
		if err := s.restic(ctx, access, &output, "backup", "--time=2000-01-01 00:00:00", "--tag=halvo:attempt=injected-backdate", "--", dir); err != nil {
			return nil, err
		}
		var injected string
		for _, line := range bytes.Split(output.Bytes(), []byte{'\n'}) {
			var item struct {
				Type string `json:"message_type"`
				ID   string `json:"snapshot_id"`
			}
			if json.Unmarshal(line, &item) == nil && item.Type == "summary" {
				injected = item.ID
			}
		}
		if len(injected) != 64 {
			return nil, errors.New("missing injection receipt")
		}
		if err := retryBusyProbe(ctx, func() error { return s.panel.Backups.ScanSnapshots(ctx, repo.ID) }); err != nil {
			return nil, err
		}
		var suspicious bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.suspicious_snapshots WHERE repository_id=$1 AND snapshot_id=$2)`, repo.ID, injected).Scan(&suspicious); err != nil || !suspicious {
			return nil, errors.New("missing suspicious snapshot")
		}
		job := backups.JobArgs{Operation: "prune", RepositoryID: repo.ID, RunID: ids.New(ids.Command)}
		if err := retryBusyProbe(ctx, func() error { return s.panel.Backups.Work(ctx, job) }); err != nil {
			return nil, err
		}
		proof["injected_snapshot"] = injected
		proof["suspicious"] = true
		proof["pruned"] = true
	}
	snapshots := make([]string, 0)
	if err := s.panel.Backups.Runner.ListSnapshotIDs(ctx, full, func(id string) error { snapshots = append(snapshots, id); return nil }); err != nil {
		return nil, err
	}
	s.record.mu.Lock()
	forgotten := append([]string{}, s.record.forgotten...)
	s.record.mu.Unlock()
	proof["snapshots"] = snapshots
	proof["forgotten"] = forgotten
	return proof, nil
}

func (s *probeServer) restic(ctx context.Context, repo backups.Repo, output io.Writer, args ...string) error {
	bin, err := binaries.Open("restic", filepath.Join(s.fixture.binaries, "restic"))
	if err != nil {
		return err
	}
	defer func() { _ = bin.Close() }()
	read, write, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() { _ = read.Close() }()
	if _, err := write.Write(append(repo.Password.RevealBytes(), '\n')); err != nil {
		_ = write.Close()
		return err
	}
	_ = write.Close()
	argv := []string{"--json", "--no-cache", "--repo=" + repo.Location, "--password-file=/proc/self/fd/3"}
	if len(repo.CACert) > 0 {
		argv = append(argv, "--cacert="+s.fixture.caFile)
	}
	command := exec.CommandContext(ctx, "/proc/self/fd/4")
	command.Args = append(command.Args, append(argv, args...)...)
	command.ExtraFiles = []*os.File{read, bin}
	command.Stdout = output
	command.Stderr = io.Discard
	command.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "RESTIC_REST_USERNAME=" + repo.User.Reveal(), "RESTIC_REST_PASSWORD=" + repo.Pass.Reveal()}
	return command.Run()
}

func initializeRecovery(ctx context.Context, dir, master string) error {
	var words bytes.Buffer
	if cli.Main(ctx, []string{"recovery", "init", "--accept-risk", "--master-key-file", master, "--dev"}, cli.IO{Env: os.Getenv, Stdin: strings.NewReader(""), Stdout: &words, Stderr: io.Discard}) != 0 {
		return errors.New("recovery init failed")
	}
	if len(strings.Fields(words.String())) != 24 {
		return errors.New("invalid recovery words")
	}
	return atomicfile.Write(filepath.Join(dir, "backup-recovery-words"), words.Bytes())
}

func (s *probeServer) catalog(ctx context.Context, repo backups.Repository) error {
	access, err := s.panel.Backups.Access(ctx, repo)
	if err != nil {
		return err
	}
	entries := []map[string]string{{"label": "backup-server-key", "value": access.Password.Reveal()}, {"label": "backup-gateway-credential", "value": access.Pass.Reveal()}}
	data, err := os.ReadFile(filepath.Join(s.dir, "backup-recovery-words"))
	if err != nil {
		return err
	}
	entries = append(entries, map[string]string{"label": "backup-recovery-words", "value": strings.TrimSpace(string(data))})
	parsed, err := recovery.ParseWords(strings.Fields(string(data)))
	if err != nil {
		return err
	}
	private, _, err := parsed.KeyPair()
	if err != nil {
		return err
	}
	var file recovery.File
	if json.Unmarshal(repo.RecoveryFile, &file) != nil {
		return errors.New("recovery sidecar missing")
	}
	password, err := recovery.Unwrap(private, file)
	if err != nil {
		return err
	}
	entries = append(entries, map[string]string{"label": "backup-recovery-password", "value": password.Reveal()})
	encoded, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(s.dir, "backup-secret-catalog.json"), encoded)
}

func (s *probeServer) offline(ctx context.Context, repo backups.Repository, snapshot string) (map[string]any, error) {
	target, err := s.panel.Backups.Target(ctx, nil, repo.TargetID)
	if err != nil || target.View.Kind != "gateway_disk" || target.View.Root == nil {
		return nil, errors.New("offline fixture requires disk")
	}
	var fingerprint string
	if err := s.pool.QueryRow(ctx, `SELECT fingerprint FROM backups.recovery_config WHERE singleton`).Scan(&fingerprint); err != nil {
		return nil, err
	}
	location, _, file := backups.Locations("gateway_disk", *target.View.Root, "", "", repo.ID, fingerprint)
	words, err := os.ReadFile(filepath.Join(s.dir, "backup-recovery-words"))
	if err != nil {
		return nil, err
	}
	if err := s.panel.River.Stop(ctx); err != nil {
		return nil, err
	}
	s.pool.Close()
	cfg, err := pgxpool.ParseConfig(s.database.Reveal())
	if err != nil || cfg.ConnConfig.Database != "halvo" {
		return nil, errors.New("refusing non-fixture database drop")
	}
	cfg.ConnConfig.Database = "postgres"
	admin, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, `DROP DATABASE `+pgx.Identifier{"halvo"}.Sanitize()+` WITH (FORCE)`); err != nil {
		return nil, err
	}
	var exists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname='halvo')`).Scan(&exists); err != nil || exists {
		return nil, errors.New("database remains")
	}
	read, write, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer func() { _ = read.Close() }()
	executable, err := os.Executable()
	if err != nil {
		_ = write.Close()
		return nil, err
	}
	binariesRoot, err := os.OpenRoot(filepath.Dir(executable))
	if err != nil {
		_ = write.Close()
		return nil, err
	}
	defer func() { _ = binariesRoot.Close() }()
	halvo, err := binariesRoot.Open("halvo")
	if err != nil {
		_ = write.Close()
		return nil, err
	}
	defer func() { _ = halvo.Close() }()
	command := exec.CommandContext(ctx, "/proc/self/fd/4")
	command.Args = append(command.Args, "recover", "--repository", location, "--recovery-file", file, "--password-fd", "3")
	command.ExtraFiles = []*os.File{write, halvo}
	command.Stdin = bytes.NewReader(words)
	command.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent"}
	command.Stderr = io.Discard
	if err := command.Start(); err != nil {
		_ = write.Close()
		return nil, err
	}
	_ = write.Close()
	password, err := io.ReadAll(io.LimitReader(read, 256))
	if err != nil {
		return nil, err
	}
	if err := command.Wait(); err != nil {
		return nil, err
	}
	restored := filepath.Join(s.dir, "offline-restored")
	if err := s.restic(ctx, backups.Repo{Location: location, Password: secret.New(strings.TrimSpace(string(password)))}, io.Discard, "restore", "--target="+restored, "--", snapshot); err != nil {
		return nil, err
	}
	files := map[string]string{}
	root := filepath.Join(restored, "data")
	dataRoot, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dataRoot.Close() }()
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return errors.New("unexpected offline entry")
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		data, err := dataRoot.ReadFile(relative)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		files[relative] = hex.EncodeToString(sum[:])
		return nil
	})
	return map[string]any{"database_absent": !exists, "files": files}, err
}
