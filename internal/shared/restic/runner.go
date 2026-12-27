package restic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Config supplies the trusted command seam used by halvod's namespace helper.
// Command receives an executable descriptor path, never a second resolution of
// BinaryPath. Its ExtraFiles follow the runner's secret/CA/executable descriptors;
// the sandbox consumes those mount-source descriptors before executing restic.
type Config struct {
	BinaryPath       string
	Timeout          time.Duration
	DownloadLimitKiB uint64
	Command          func(context.Context, string, ...string) *exec.Cmd
}
type Runner struct {
	cfg  Config
	open func(string, string) (*os.File, error)
}

func New(cfg Config) (*Runner, error) {
	if cfg.BinaryPath == "" {
		return nil, ErrInput
	}
	if cfg.Timeout <= 0 || cfg.Timeout > 48*time.Hour {
		cfg.Timeout = 48 * time.Hour
	}
	if cfg.Command == nil {
		cfg.Command = exec.CommandContext
	}
	if err := binaries.Verify("restic", cfg.BinaryPath); err != nil {
		return nil, err
	}
	return &Runner{cfg: cfg, open: binaries.Open}, nil
}

var hexID = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
var markerID = regexp.MustCompile(`^halvo-rot-rot_[0-9a-hjkmnp-tv-z]{26}$`)
var s3Region = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

func validID(s string) bool { return hexID.MatchString(s) }
func cleanValue(s string) bool {
	return len(s) > 0 && len(s) <= 4096 && !strings.ContainsAny(s, "\x00\r\n")
}
func flag(name, value string) string { return name + "=" + value }

func validateRepo(repo Repo) bool {
	if !cleanValue(repo.Location) || repo.Password.IsZero() || len(repo.CACert) > 256<<10 {
		return false
	}
	if repo.S3Region != "" && !s3Region.MatchString(repo.S3Region) {
		return false
	}
	switch repo.S3BucketLookup {
	case "", "auto", "dns", "path":
	default:
		return false
	}
	location := strings.TrimPrefix(repo.Location, "rest:")
	if strings.HasPrefix(location, "s3:") && !validS3Endpoint(location) {
		return false
	}
	if strings.HasPrefix(location, "https:") || strings.HasPrefix(location, "s3:") {
		u, e := url.Parse(strings.TrimPrefix(location, "s3:"))
		if e != nil || u.User != nil {
			return false
		}
		if strings.HasPrefix(location, "s3:") && repo.Proxy == "" {
			return false
		}
	} else if !filepath.IsAbs(location) {
		return false
	}
	if repo.Proxy != "" {
		u, e := url.Parse(repo.Proxy)
		if e != nil || u.Scheme != "http" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return false
		}
		host, _, e := net.SplitHostPort(u.Host)
		ip := net.ParseIP(host)
		if e != nil || ip == nil || !ip.IsLoopback() {
			return false
		}
	}
	return true
}

func validS3Endpoint(location string) bool {
	raw := strings.TrimPrefix(location, "s3:")
	if !strings.Contains(raw, "://") {
		raw = "https://" + strings.TrimPrefix(raw, "//")
	}
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if ip, e := netip.ParseAddr(host); e == nil {
		ip = ip.Unmap()
		return ip.Zone() == "" && ip.IsGlobalUnicast() && !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast()
	}
	return true
}

type limitWriter struct {
	w    io.Writer
	left int64
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.left {
		return 0, ErrBounds
	}
	n, e := w.w.Write(p)
	w.left -= int64(n)
	return n, e
}

func (r *Runner) run(ctx context.Context, repo Repo, args []string, newPassword secret.Secret, consume func(io.Reader) error, diagnosticCount ...func(uint64)) (int, error) {
	if r == nil || r.open == nil || !validateRepo(repo) {
		return -1, ErrInput
	}
	ctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	binary, err := r.open("restic", r.cfg.BinaryPath)
	if err != nil {
		return -1, err
	}
	defer func() { _ = binary.Close() }()
	env := []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "RESTIC_CACHE_DIR=/nonexistent", "RESTIC_REPOSITORY=" + repo.Location, "RESTIC_REST_USERNAME=" + repo.User.Reveal(), "RESTIC_REST_PASSWORD=" + repo.Pass.Reveal(), "AWS_ACCESS_KEY_ID=" + repo.S3AccessKey.Reveal(), "AWS_SECRET_ACCESS_KEY=" + repo.S3SecretKey.Reveal(), "AWS_SESSION_TOKEN=" + repo.S3SessionToken.Reveal()}
	if repo.Proxy != "" {
		env = append(env, "HTTPS_PROXY="+repo.Proxy, "HTTP_PROXY="+repo.Proxy, "NO_PROXY=")
	}
	var files []*os.File
	var writes []*os.File
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
		for _, f := range writes {
			_ = f.Close()
		}
	}()
	pipe := func(data []byte, envName string) error {
		read, write, e := os.Pipe()
		if e != nil {
			return ErrInput
		}
		files = append(files, read)
		writes = append(writes, write)
		env = append(env, envName+"=/proc/self/fd/"+strconv.Itoa(len(files)+2))
		go func() { _, _ = write.Write(data); _ = write.Close(); clear(data) }()
		return nil
	}
	for _, s := range []secret.Secret{repo.User, repo.Pass, repo.Password, repo.S3AccessKey, repo.S3SecretKey, repo.S3SessionToken, newPassword} {
		if s.Len() > 4096 {
			return -1, ErrInput
		}
	}
	if err = pipe(append(repo.Password.RevealBytes(), '\n'), "RESTIC_PASSWORD_FILE"); err != nil {
		return -1, err
	}
	if !newPassword.IsZero() {
		args = append(slices.Clone(args), "--new-password-file=/dev/stdin")
		env = append(env, "RESTIC_NEW_PASSWORD_FILE=/dev/stdin")
	}
	if len(repo.CACert) > 0 {
		if err = pipe(slices.Clone(repo.CACert), "RESTIC_CACERT"); err != nil {
			return -1, err
		}
	}
	files = append(files, binary)
	executable := "/proc/self/fd/" + strconv.Itoa(len(files)+2)
	argv := []string{"--json", "--no-cache"}
	if strings.HasPrefix(repo.Location, "s3:") {
		if repo.S3Region != "" {
			argv = append(argv, "-o", "s3.region="+repo.S3Region)
		}
		lookup := repo.S3BucketLookup
		if lookup == "" {
			lookup = "auto"
		}
		argv = append(argv, "-o", "s3.bucket-lookup="+lookup)
	}
	if r.cfg.DownloadLimitKiB > 0 {
		argv = append(argv, flag("--limit-download", strconv.FormatUint(r.cfg.DownloadLimitKiB, 10)))
	}
	argv = append(argv, args...)
	cmd := r.cfg.Command(ctx, executable, argv...)
	cmd.Env = env
	cmd.ExtraFiles = append(files, cmd.ExtraFiles...)
	if !newPassword.IsZero() {
		data := append(newPassword.RevealBytes(), '\n')
		defer clear(data)
		cmd.Stdin = bytes.NewReader(data)
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.WaitDelay = time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	cmd.Stdout = writer
	// Child diagnostics are untrusted and may contain credentials or URLs. Drop
	// them entirely; only stable catalog codes cross the runner boundary.
	diagnostics := &diagnosticWriter{cancel: cancel}
	cmd.Stderr = diagnostics
	decoded := make(chan error, 1)
	go func() {
		e := consume(reader)
		if e != nil {
			cancel()
		}
		_ = reader.Close()
		decoded <- e
	}()
	runErr := cmd.Run()
	diagnostics.record()
	_ = writer.Close()
	decodeErr := <-decoded
	if len(diagnosticCount) > 0 {
		diagnosticCount[0](uint64(len(diagnostics.items)))
	}
	code := -1
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	if diagnostics.err != nil {
		return code, diagnostics.err
	}
	if code == exitPanic && diagnostics.panicked {
		return code, &Error{Code: apierrors.BackupFailed, ExitCode: code, crashed: true}
	}
	if decodeErr != nil {
		return code, decodeErr
	}
	if ctx.Err() != nil {
		return code, &Error{Code: apierrors.BackupTimeout, ExitCode: code}
	}
	if runErr != nil {
		if code == 3 && len(args) > 0 && args[0] == "backup" {
			return code, nil
		}
		catalog := apierrors.BackupFailed
		if code == 11 {
			catalog = apierrors.BackupRepositoryBusy
		}
		if code == 10 {
			catalog = apierrors.BackupTargetUnavailable
		}
		return code, &Error{Code: catalog, ExitCode: code}
	}
	return code, nil
}

// exitPanic is the exit code of the Go runtime, which restic itself never uses.
// Memory or threads that run out end with it too, but not with a panic.
const exitPanic = 2

func crashed(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.crashed
}

func (r *Runner) discard(ctx context.Context, repo Repo, args []string, password secret.Secret) error {
	_, e := r.run(ctx, repo, args, password, func(rd io.Reader) error {
		reader := newReader(rd, ctx, MaxTotalBytes, r.cfg.Timeout)
		line, lines := 0, 0
		for {
			b, e := reader.read()
			if errors.Is(e, io.EOF) {
				return nil
			}
			if e != nil {
				return e
			}
			if b == '\n' {
				lines++
				line = 0
				if lines > MaxLines {
					return ErrBounds
				}
			} else {
				line++
				if line > MaxLineBytes {
					return ErrBounds
				}
			}
		}
	})
	return e
}
func (r *Runner) array(ctx context.Context, repo Repo, args []string, fn func(*ArrayDecoder) error) error {
	_, e := r.run(ctx, repo, args, secret.Secret{}, func(rd io.Reader) error { return fn(NewArrayDecoder(rd, ArrayLimits{Context: ctx})) })
	return e
}
func decodeArray[T interface{}](d *ArrayDecoder) ([]T, error) {
	out := make([]T, 0)
	for {
		var v T
		e := d.Decode(&v)
		if errors.Is(e, io.EOF) {
			return out, nil
		}
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
}
func (r *Runner) object(ctx context.Context, repo Repo, args []string, out interface{}) (int, error) {
	return r.run(ctx, repo, args, secret.Secret{}, func(rd io.Reader) error {
		b, e := io.ReadAll(io.LimitReader(rd, MaxLineBytes+1))
		if e != nil {
			return e
		}
		if len(b) > MaxLineBytes {
			return ErrBounds
		}
		return safeJSON(b, out)
	})
}
func (r *Runner) Init(ctx context.Context, repo Repo) error {
	return r.discard(ctx, repo, []string{"init"}, secret.Secret{})
}
func (r *Runner) KeyList(ctx context.Context, repo Repo) (keys []Key, err error) {
	err = r.array(ctx, repo, []string{"key", "list"}, func(d *ArrayDecoder) error { keys, err = decodeArray[Key](d); return err })
	return
}
func (r *Runner) KeyAdd(ctx context.Context, repo Repo, password secret.Secret, marker string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	if password.IsZero() || !markerID.MatchString(marker) {
		return "", ErrInput
	}
	keys, e := r.KeyList(ctx, repo)
	if e != nil {
		return "", e
	}
	for _, k := range keys {
		if k.Host == marker && k.User == "halvo-recovery" && validID(k.ID) {
			return k.ID, nil
		}
	}
	if e = r.discard(ctx, repo, []string{"key", "add", flag("--host", marker), "--user=halvo-recovery"}, password); e != nil {
		return "", e
	}
	keys, e = r.KeyList(ctx, repo)
	if e != nil {
		return "", e
	}
	for _, k := range keys {
		if k.Host == marker && k.User == "halvo-recovery" && validID(k.ID) {
			return k.ID, nil
		}
	}
	return "", ErrJSON
}
func (r *Runner) KeyRemove(ctx context.Context, repo Repo, id string) error {
	if !validID(id) {
		return ErrInput
	}
	return r.discard(ctx, repo, []string{"key", "remove", "--", id}, secret.Secret{})
}

// Snapshots, CatSnapshot and ListSnapshotIDs read with --no-lock: a restic that
// crashed or was killed leaves its lock behind, and the damaged snapshot it
// stopped at has to be found and named beside it. Callers hold a lease of the
// repository, and a snapshot that is gone by the time restic reads it is one
// that ErrSnapshot already allows for.
func (r *Runner) Snapshots(ctx context.Context, repo Repo, tag string) (snapshots []Snapshot, err error) {
	args := []string{"--no-lock", "snapshots"}
	if tag != "" {
		if !cleanValue(tag) || strings.Contains(tag, ",") {
			return nil, ErrInput
		}
		args = append(args, flag("--tag", tag))
	}
	err = r.array(ctx, repo, args, func(d *ArrayDecoder) error { snapshots, err = decodeArray[Snapshot](d); return err })
	return
}
func (r *Runner) CatSnapshot(ctx context.Context, repo Repo, id string) (s Snapshot, e error) {
	if !validID(id) {
		return s, ErrInput
	}
	code, e := r.object(ctx, repo, []string{"--no-lock", "cat", "snapshot", "--", id}, &s)
	if e == nil {
		s.ID = id
		if !validID(s.Tree) {
			e = ErrJSON
		}
	}
	// A failed restic prints nothing, which decodes as ErrJSON too, so the exit
	// code decides. Output beyond the bound ends restic without one.
	if crashed(e) || errors.Is(e, ErrBounds) || errors.Is(e, ErrJSON) && (code == 0 || code == 1) {
		e = errors.Join(ErrSnapshot, e)
	}
	return s, e
}
func (r *Runner) Backup(ctx context.Context, repo Repo, opts BackupOptions, progress func(Progress)) (Summary, error) {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	var summary Summary
	if len(opts.Paths) == 0 || len(opts.Paths) > 1000 || len(opts.Tags) > 64 || !cleanValue(opts.AttemptTag) || !strings.HasPrefix(opts.AttemptTag, "halvo:attempt=") {
		return summary, ErrInput
	}
	args := []string{"backup"}
	for _, t := range append(slices.Clone(opts.Tags), opts.AttemptTag) {
		if !cleanValue(t) || strings.Contains(t, ",") {
			return summary, ErrInput
		}
		args = append(args, flag("--tag", t))
	}
	if opts.Host != "" {
		if !cleanValue(opts.Host) {
			return summary, ErrInput
		}
		args = append(args, flag("--host", opts.Host))
	}
	if opts.ExcludeFile != "" {
		if !cleanValue(opts.ExcludeFile) || !filepath.IsAbs(opts.ExcludeFile) {
			return summary, ErrInput
		}
		args = append(args, flag("--exclude-file", opts.ExcludeFile))
	}
	if opts.UploadLimitKiB > 0 {
		args = append(args, flag("--limit-upload", strconv.FormatUint(opts.UploadLimitKiB, 10)))
	}
	args = append(args, "--")
	for _, p := range opts.Paths {
		if !cleanValue(p) {
			return summary, ErrInput
		}
		args = append(args, p)
	}
	final := false
	var unreadable uint64
	code, e := r.run(ctx, repo, args, secret.Secret{}, func(rd io.Reader) error {
		d := NewNDJSONDecoder(rd, NDJSONLimits{Context: ctx})
		for {
			var raw json.RawMessage
			e := d.Decode(&raw)
			if errors.Is(e, io.EOF) {
				return nil
			}
			if e != nil {
				return e
			}
			var p Progress
			if safeJSON(raw, &p) != nil || final {
				return ErrJSON
			}
			switch p.MessageType {
			case "summary":
				if safeJSON(raw, &summary) != nil {
					return ErrJSON
				}
				final = true
			case "error":
				unreadable++
			case "status":
				unreadable = max(unreadable, p.ErrorCount)
				if progress != nil {
					progress(p)
				}
			default:
				return ErrJSON
			}
		}
	}, func(n uint64) { unreadable = max(unreadable, n) })
	if e != nil {
		return summary, e
	}
	if !final || !validID(summary.SnapshotID) {
		return summary, &Error{Code: apierrors.BackupFailed, ExitCode: code}
	}
	snapshot, e := r.CatSnapshot(ctx, repo, summary.SnapshotID)
	if e != nil {
		return summary, e
	}
	if !slices.Contains(snapshot.Tags, opts.AttemptTag) {
		return summary, &Error{Code: apierrors.BackupFailed, ExitCode: code}
	}
	summary.ExitCode = code
	summary.Incomplete = code == 3
	summary.UnreadableFiles = unreadable
	summary.Tree = snapshot.Tree
	return summary, nil
}

func (r *Runner) Dump(ctx context.Context, repo Repo, id, path string, w io.Writer) error {
	if !validID(id) || !cleanValue(path) {
		return ErrInput
	}
	return r.dump(ctx, repo, id, path, w, true)
}
func (r *Runner) dump(ctx context.Context, repo Repo, id, path string, w io.Writer, archive bool) error {
	args := []string{"dump"}
	if archive {
		args = append(args, "--archive=tar")
	}
	args = append(args, "--", id, path)
	_, e := r.run(ctx, repo, args, secret.Secret{}, func(rd io.Reader) error { _, e := io.Copy(w, rd); return e })
	return e
}

// Forget removes snapshots. One that restic cannot read stays in the repository
// without an error: forget skips it, or, where restic would crash on it and
// leave an exclusive lock behind, it is not asked to forget it at all. The
// caller looks at what is left (RemoveDamaged).
func (r *Runner) Forget(ctx context.Context, repo Repo, ids []string) error {
	if len(ids) == 0 || len(ids) > 1000 {
		return ErrInput
	}
	for _, id := range ids {
		if !validID(id) {
			return ErrInput
		}
	}
	if r.crash(ctx, repo, ids...) != nil {
		ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return r.crash(ctx, repo, id) != nil })
		if len(ids) == 0 {
			return ctx.Err()
		}
	}
	return r.discard(ctx, repo, append([]string{"forget", "--"}, ids...), secret.Secret{})
}

// crash reads these snapshots, or all of them, and reports a crash of restic.
// A command that takes the repository exclusively would leave its lock behind
// in one: Unlock keeps it for half an hour when the process ID in it is in use,
// as it always is in the daemon's PID namespaces. Any other failure is left to
// the command that follows.
func (r *Runner) crash(ctx context.Context, repo Repo, ids ...string) error {
	_, err := r.run(ctx, repo, append([]string{"--no-lock", "snapshots", "--"}, ids...), secret.Secret{}, func(rd io.Reader) error {
		_, err := io.Copy(io.Discard, rd)
		return err
	})
	if crashed(err) {
		return err
	}
	return nil
}
func (r *Runner) Prune(ctx context.Context, repo Repo) error {
	if err := r.crash(ctx, repo); err != nil {
		return err
	}
	return r.discard(ctx, repo, []string{"prune", "--max-unused=5%"}, secret.Secret{})
}
func (r *Runner) Unlock(ctx context.Context, repo Repo) error {
	return r.discard(ctx, repo, []string{"unlock"}, secret.Secret{})
}

// Check runs restic check. subset is a fixed vocabulary, never a free value:
// "1/32" reads one data subset, CheckStructure reads no pack data (index,
// packs and the snapshot trees only) and CheckAllData reads every pack.
func (r *Runner) Check(ctx context.Context, repo Repo, subset string) error {
	args := []string{"check"}
	switch subset {
	case "1/32":
		args = append(args, flag("--read-data-subset", subset))
	case CheckStructure:
	case CheckAllData:
		args = append(args, "--read-data")
	default:
		return ErrInput
	}
	if err := r.crash(ctx, repo); err != nil {
		return err
	}
	return r.discard(ctx, repo, args, secret.Secret{})
}

// Check subsets beyond the monthly "1/32" sample (T-K01 prune guard).
const (
	CheckStructure = ""
	CheckAllData   = "all"
)

// DuplicateBlobs reports whether the index lists any blob more than once
// (restic list blobs prints one "<type> <id>" line per index entry). An index
// too large to enumerate within the output bounds reports true: the caller then
// verifies every pack instead of trusting an unproven absence (T-K01).
func (r *Runner) DuplicateBlobs(ctx context.Context, repo Repo) (bool, error) {
	// --no-lock: the read ends early at the first duplicate, which kills the
	// child; a killed child would leave a stale lock that blocks the next check
	// and the prune. Callers hold the repository exclusively (lease, freeze).
	_, e := r.run(ctx, repo, []string{"--no-lock", "list", "blobs"}, secret.Secret{}, func(rd io.Reader) error {
		return parseBlobDuplicates(ctx, rd, r.cfg.Timeout, MaxTotalBytes, MaxLines)
	})
	// Both sentinels end the read early, which cancels and reaps the child.
	if errors.Is(e, errDuplicateFound) || errors.Is(e, errBlobsUnbounded) {
		return true, nil
	}
	return false, e
}

var (
	errDuplicateFound = errors.New("restic: duplicate blob")
	errBlobsUnbounded = errors.New("restic: blob listing exceeds its bound")
)

// parseBlobDuplicates returns errDuplicateFound at the first duplicate. Keys
// are 8-byte ID prefixes: a prefix collision can only report a duplicate that
// does not exist, which errs towards the full verification.
func parseBlobDuplicates(ctx context.Context, rd io.Reader, timeout time.Duration, total int64, lines int) error {
	br := newReader(rd, ctx, total, timeout)
	seen := make(map[uint64]struct{})
	line := make([]byte, 0, 72)
	for n := 0; ; n++ {
		line = line[:0]
		for {
			b, e := br.read()
			if errors.Is(e, io.EOF) && len(line) == 0 {
				return nil
			}
			if errors.Is(e, io.EOF) {
				break
			}
			if errors.Is(e, ErrBounds) {
				return errBlobsUnbounded
			}
			if e != nil {
				return e
			}
			if b == '\n' {
				break
			}
			if len(line) >= 69 {
				return ErrBounds
			}
			line = append(line, b)
		}
		if n >= lines {
			return errBlobsUnbounded
		}
		kind, id, ok := strings.Cut(string(line), " ")
		if !ok || kind != "data" && kind != "tree" || len(id) != 64 || !validID(id) {
			return ErrBounds
		}
		key, err := strconv.ParseUint(id[:16], 16, 64)
		if err != nil {
			return ErrBounds
		}
		if _, dup := seen[key]; dup {
			return errDuplicateFound
		}
		seen[key] = struct{}{}
	}
}

func (r *Runner) Stats(ctx context.Context, repo Repo, id string, mode StatsMode) (s Stats, e error) {
	if mode != StatsRawData && mode != StatsRestoreSize || id != "" && !validID(id) {
		return s, ErrInput
	}
	args := []string{"stats", flag("--mode", string(mode))}
	if id != "" {
		args = append(args, "--", id)
	}
	_, e = r.object(ctx, repo, args, &s)
	return
}

func (r *Runner) ListSnapshotIDs(ctx context.Context, repo Repo, fn func(string) error) error {
	_, e := r.run(ctx, repo, []string{"--no-lock", "list", "snapshots"}, secret.Secret{}, func(rd io.Reader) error {
		return parseSnapshotIDs(ctx, rd, r.cfg.Timeout, fn)
	})
	return e
}

func parseSnapshotIDs(ctx context.Context, rd io.Reader, timeout time.Duration, fn func(string) error) error {
	br := newReader(rd, ctx, MaxTotalBytes, timeout)
	var n int
	for {
		line := make([]byte, 0, 64)
		for {
			b, e := br.read()
			if errors.Is(e, io.EOF) && len(line) == 0 {
				return nil
			}
			if errors.Is(e, io.EOF) {
				break
			}
			if e != nil {
				return e
			}
			if b == '\n' {
				break
			}
			if len(line) >= 64 {
				return ErrBounds
			}
			line = append(line, b)
		}
		n++
		if n > MaxLines || len(line) != 64 || !validID(string(line)) {
			return ErrBounds
		}
		if e := fn(string(line)); e != nil {
			return e
		}
	}
}

// String deliberately omits all configured values.
func (r *Runner) String() string { return "restic.Runner" }
