//go:build linux || darwin

package fs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Exit inside Confirm to preserve exactly the create-before-confirm crash
// window; process exit closes the new file without running fs cleanup defers.
type sealCrashManifest struct {
	*memManifest
	records *os.Root
}

func (m *sealCrashManifest) Confirm(ctx context.Context, rootID, name string, id, parent Identity, created time.Time) error {
	if strings.HasSuffix(name, ".restore-seal") {
		rows, err := m.List(ctx, rootID)
		if err != nil {
			return err
		}
		data, err := json.Marshal(rows)
		if err != nil {
			return err
		}
		if err = m.records.WriteFile("records.json", data, 0600); err != nil {
			return err
		}
		os.Exit(73)
	}
	return m.memManifest.Confirm(ctx, rootID, name, id, parent, created)
}

func TestRestoreSealCreateCrashIsDiscardable(t *testing.T) {
	if base := os.Getenv("HALVO_RESTORE_SEAL_CRASH_DIR"); base != "" {
		records, err := os.OpenRoot(base)
		must(t, err)
		defer func() { _ = records.Close() }()
		m := newManifest()
		r, _ := recoveryFixture(t, filepath.Join(base, "data"), m, Config{})
		owner, err := r.usageState.repair.AcquireFence(t.Context(), "seal-crash", r)
		must(t, err)
		stage, err := r.OpenRestoreStaging(t.Context(), owner, RestoreLimits{})
		must(t, err)
		must(t, stage.CreateFile(t.Context(), "file", strings.NewReader("x"), 1, 0600))
		r.cfg.TempManifest = &sealCrashManifest{m, records}
		_, err = r.VerifyTree(t.Context(), stage.Record(), VerifyLimits{})
		t.Fatal("crash hook not reached", err)
	}
	base := t.TempDir()
	dir := filepath.Join(base, "data")
	must(t, os.Mkdir(dir, 0700))
	// The Go driver launches the fixed helper test and reports its exit 73
	// as a test failure; no variable executable or shell input is needed.
	cmd := exec.CommandContext(t.Context(), "go", "test", "-run=^TestRestoreSealCreateCrashIsDiscardable$", "-count=1", ".")
	cmd.Env = append(os.Environ(), "HALVO_RESTORE_SEAL_CRASH_DIR="+base)
	output, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 1 || !strings.Contains(string(output), "exit status 73") {
		t.Fatalf("crash helper: %v: %s", err, output)
	}
	records, err := os.OpenRoot(base)
	must(t, err)
	defer func() { _ = records.Close() }()
	data, err := records.ReadFile("records.json")
	must(t, err)
	var rows []TempRecord
	must(t, json.Unmarshal(data, &rows))
	m := newManifest()
	var stage TempRecord
	for _, row := range rows {
		m.put(row)
		if row.Kind == TempStaging {
			stage = row
		}
		if row.Kind == tempRestoreSeal && row.Confirmed() {
			t.Fatal("hook ran after confirmation")
		}
	}
	if _, err = os.Stat(recoveryPath(dir, restoreSealName(stage))); err != nil {
		t.Fatal("crash did not leave the seal", err)
	}
	r, _ := recoveryFixture(t, dir, m, Config{})
	owner, err := r.usageState.repair.AcquireFence(t.Context(), "seal-crash", r)
	must(t, err)
	defer owner.Release()
	must(t, r.DiscardRestoreStaging(t.Context(), owner, stage))
	must(t, r.DiscardRestoreStaging(t.Context(), owner, stage))
	if m.count() != 0 || len(names(t, recoveryPath(dir))) != 0 {
		t.Fatal("unconfirmed seal cleanup was not replayable")
	}
}

func TestAttackRestoreLexicalSuffixEscape(t *testing.T) {
	r, dir, owner, stage := restoreFixture(t, RestoreLimits{})
	for _, target := range []string{"a/../../outside", "file/../..", "live/../.."} {
		wantError(t, stage.Symlink(t.Context(), target, "escape"), ErrOutsideRoot)
	}
	// A safe literal target can acquire an escaping unresolved suffix after
	// an earlier link expansion, before ENOENT stops metadata resolution.
	must(t, stage.Symlink(t.Context(), ".", "a"))
	wantError(t, stage.Symlink(t.Context(), "a/missing/../..", "escape"), ErrOutsideRoot)
	must(t, stage.Symlink(t.Context(), "absent/child", "dangling"))
	must(t, stage.Symlink(t.Context(), "live/child", "opaque"))
	must(t, os.Symlink("/etc", filepath.Join(dir, "live")))
	sealTestTree(t, r, stage.Record())
	_, done, err := r.PublishTree(t.Context(), owner, stage.Record(), PublishOverwrite, PublishCursor{}, Budget{})
	must(t, err)
	if !done {
		t.Fatal("contained dangling or opaque link blocked publication")
	}
}

func TestAttackRestoreUnconfirmedSealRefusesUnsafeFiles(t *testing.T) {
	for _, kind := range []string{"mode", "hardlink", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			r, dir, owner, stage := restoreFixture(t, RestoreLimits{})
			name := restoreSealName(stage.Record())
			file := recoveryPath(dir, name)
			must(t, r.cfg.TempManifest.Reserve(t.Context(), r.cfg.RootID, name, tempRestoreSeal))
			if kind == "symlink" {
				must(t, os.Symlink("missing", file))
			} else {
				must(t, os.WriteFile(file, nil, 0600))
				if kind == "mode" {
					area, err := os.OpenRoot(r.cfg.RecoveryDir)
					must(t, err)
					defer func() { _ = area.Close() }()
					must(t, area.Chmod(name, 0644))
				} else {
					must(t, os.Link(file, filepath.Join(t.TempDir(), "alias")))
				}
			}
			wantError(t, r.DiscardRestoreStaging(t.Context(), owner, stage.Record()), ErrIdentityUnproven)
			if _, err := os.Lstat(file); err != nil {
				t.Fatal("unproven seal was removed", err)
			}
		})
	}
}

func TestRestoreDirectoryAllocationCrashHasNoStrayName(t *testing.T) {
	r, dir, owner, stage := restoreFixture(t, RestoreLimits{})
	must(t, stage.Mkdir(t.Context(), "sub", 0750))
	must(t, stage.CreateFile(t.Context(), "sub/file", strings.NewReader("x"), 1, 0600))
	sealTestTree(t, r, stage.Record())
	old := restorePublishEffect
	t.Cleanup(func() { restorePublishEffect = old })
	crashed := false
	restorePublishEffect = func(step string) error {
		if step == "directory-allocated" {
			crashed = true
			return errors.New("crash after mkdir before owner assignment")
		}
		return nil
	}
	_, _, err := r.PublishTree(t.Context(), owner, stage.Record(), PublishReplace, PublishCursor{}, Budget{})
	restorePublishEffect = old
	if !crashed || err == nil {
		t.Fatal("directory allocation crash not reached", err)
	}
	if got := names(t, dir); len(got) != 1 || got[0] != "sub" {
		t.Fatal("unexpected crash leftover", got)
	}
	config := r.cfg
	config.Gate = NewRepairGate()
	owner.Release()
	must(t, r.Close(t.Context()))
	reopened, err := New(t.Context(), dir, config)
	must(t, err)
	defer func() { _ = reopened.Close(context.Background()) }()
	next, err := config.Gate.AcquireFence(t.Context(), "rst-test", reopened)
	must(t, err)
	defer next.Release()
	_, done, err := reopened.PublishTree(t.Context(), next, stage.Record(), PublishReplace, PublishCursor{}, Budget{})
	must(t, err)
	var st unix.Stat_t
	must(t, unix.Lstat(filepath.Join(dir, "sub"), &st))
	if !done || int(st.Uid) != config.Options.Owner.UID || int(st.Gid) != config.Options.Owner.GID || st.Mode&07777 != 0750 || string(readRestoreFixture(t, dir, "sub/file")) != "x" {
		t.Fatal("directory crash replay did not finish", done, st)
	}
	if got := names(t, dir); len(got) != 1 || got[0] != "sub" {
		t.Fatal("stray live temporary directory", got)
	}
}
