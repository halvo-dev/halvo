//go:build linux && halvo_root && halvo_restic

package archive

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/binaries/binariestest"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
)

// D91: the tar comes from the shipped checksum-verified binary through the
// production runner, not a hand-written restic imitation or host tar tool.
// AC: SPEC-0006 AC-08
// AC: SPEC-0003 AC-50
func TestRootPinnedResticRestoreStream(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("halvo_root requires root")
	}
	bin := os.Getenv("HALVO_RESTIC_PATH")
	if bin == "" {
		bin = "../../../.cache/binaries/restic"
	}
	bin = binariestest.Pinned(t, "restic", bin)
	runner, err := restic.New(restic.Config{BinaryPath: bin, Timeout: 2 * time.Minute})
	must(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	repo := restic.Repo{Location: filepath.Join(t.TempDir(), "repo"), Password: secret.New("public-task-0054-fixture-password")}
	must(t, runner.Init(ctx, repo))
	source := filepath.Join(t.TempDir(), "data")
	must(t, os.Mkdir(source, 0700))
	content := strings.Repeat("backup-content\n", 128<<10)
	must(t, os.WriteFile(filepath.Join(source, "file"), []byte(content), 0600))
	must(t, os.Link(filepath.Join(source, "file"), filepath.Join(source, "hard")))
	must(t, os.Symlink("file", filepath.Join(source, "link")))
	must(t, os.Mkdir(filepath.Join(source, "directory"), 0700))
	must(t, os.WriteFile(filepath.Join(source, "directory/inner"), []byte("inner"), 0600))
	summary, err := runner.Backup(ctx, repo, restic.BackupOptions{Paths: []string{source}, AttemptTag: "halvo:attempt=task0054-fixture"}, nil)
	must(t, err)
	env, owner, stage := restoreEnv(t, fs.RestoreLimits{MaxTotalBytes: 8 << 20})
	prefix := strings.TrimPrefix(filepath.ToSlash(source), "/")
	extract := func(stage *fs.RestoreStaging, id string, abort bool) (Result, error) {
		reader, writer := io.Pipe()
		finished := make(chan error, 1)
		go func() { e := runner.Dump(ctx, repo, id, source, writer); _ = writer.CloseWithError(e); finished <- e }()
		result, e := ExtractStream(ctx, stage, reader, RestoreLimits{RestoreLimits: fs.RestoreLimits{MaxTotalBytes: 8 << 20}, RootPrefix: prefix, AbortAbsoluteSymlinks: abort}, nil)
		_ = reader.Close()
		dumpErr := <-finished
		if e == nil && dumpErr != nil {
			e = dumpErr
		}
		return result, e
	}
	result, err := extract(stage, summary.SnapshotID, false)
	must(t, err)
	if result.Bytes != int64(2*len(content)+5) {
		t.Fatal(result)
	}
	_, err = env.root.VerifyTree(ctx, stage.Record(), fs.VerifyLimits{MaxTotalBytes: 8 << 20})
	must(t, err)
	var cursor fs.PublishCursor
	for {
		var done bool
		cursor, done, err = env.root.PublishTree(ctx, owner, stage.Record(), fs.PublishReplace, cursor, fs.Budget{Entries: 1})
		must(t, err)
		if done {
			break
		}
	}
	if got := readResticFixture(t, env.dir, "file"); string(got) != content {
		t.Fatal("restic contents differ")
	}
	if got := readResticFixture(t, env.dir, "directory/inner"); string(got) != "inner" {
		t.Fatal("nested contents differ")
	}
	must(t, stage.Discard(ctx))
	// The pinned restic preserves literal outside links in tar. Halvo leaves
	// them out and counts them, or refuses the whole tree where the caller asks
	// for that; the live data that is already published stays unchanged.
	must(t, os.Symlink("../outside", filepath.Join(source, "outside-link")))
	summary, err = runner.Backup(ctx, repo, restic.BackupOptions{Paths: []string{source}, AttemptTag: "halvo:attempt=task0054-negative"}, nil)
	must(t, err)
	rest, err := env.root.OpenRestoreStaging(ctx, owner, fs.RestoreLimits{MaxTotalBytes: 8 << 20})
	must(t, err)
	result, err = extract(rest, summary.SnapshotID, false)
	must(t, err)
	if result.Skipped != 1 || !slices.Equal(result.SkippedAbsoluteSymlinkNames, []string{"outside-link"}) {
		t.Fatalf("links that lead out: %+v", result)
	}
	tree, err := env.root.VerifyTree(ctx, rest.Record(), fs.VerifyLimits{MaxTotalBytes: 8 << 20})
	must(t, err)
	if tree.Symlinks != 1 {
		t.Fatalf("staged: %+v", tree)
	}
	must(t, rest.Discard(ctx))
	bad, err := env.root.OpenRestoreStaging(ctx, owner, fs.RestoreLimits{MaxTotalBytes: 8 << 20})
	must(t, err)
	_, err = extract(bad, summary.SnapshotID, true)
	if !errors.Is(err, ErrUnsafeEntry) {
		t.Fatal("outside restic symlink accepted", err)
	}
	must(t, bad.Discard(ctx))
	if string(readResticFixture(t, env.dir, "file")) != content {
		t.Fatal("failed restore modified live data")
	}
}

func readResticFixture(t testing.TB, dir, name string) []byte {
	t.Helper()
	root, err := os.OpenRoot(dir)
	must(t, err)
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile(name)
	must(t, err)
	return b
}
