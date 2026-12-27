package backup

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/restic"
)

func TestDescriptionFrozenSchemaFixtures(t *testing.T) {
	b, err := os.ReadFile("../../../contracts/backup/schema-fixtures.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Name, Schema string
		Valid        bool
		Value        json.RawMessage
	}
	if err = json.Unmarshal(b, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, f := range fixtures {
		if f.Schema != "server-description" {
			continue
		}
		t.Run(f.Name, func(t *testing.T) {
			if _, err := Description(f.Value); (err == nil) != f.Valid {
				t.Fatalf("valid=%v: %v", f.Valid, err)
			}
		})
	}
	for _, b := range [][]byte{[]byte(strings.Replace(string(description()), `"name":"Test"`, `"name":"Test","name":"again"`, 1)), []byte(strings.Replace(string(description()), `"variables":[]`, `"variables":[{"env_name":"VISIBLE","value":null}]`, 1)), []byte(strings.Replace(string(description()), `"cpu":false`, `"cpu":false,"CPU":true`, 1))} {
		if _, err := Description(b); err == nil {
			t.Fatal("non-canonical description accepted")
		}
	}
}

func TestGatewayFailureKeepsOrdinaryCodeAndExitReceipt(t *testing.T) {
	f := newFixture(t)
	c, b := f.attempt(t)
	f.r.err = &restic.Error{Code: apierrors.BackupFailed, ExitCode: 1}
	out, err := f.s.Execute(t.Context(), c, b, backupRoot(t))
	if err != nil || out.GetErrorCode() != "backup_failed" || out.GetBackup().GetReceipt().GetExitCode() != 1 || out.GetBackup().GetReceipt().GetSnapshotId() != "" {
		t.Fatal(out, err)
	}
	row, err := f.db.Command(t.Context(), c.ID)
	if err != nil || row.Backup.ExitCode == nil || *row.Backup.ExitCode != 1 {
		t.Fatal("exit status not journaled", err)
	}
}

func TestInvalidIgnoreAndPassedWindowStartNoProcess(t *testing.T) {
	f := newFixture(t)
	root := backupRoot(t)
	for _, name := range ignoreFiles {
		c, b := f.attempt(t)
		if err := root.WriteFile(t.Context(), name, strings.NewReader("[bad"), 4, 0600); err != nil {
			t.Fatal(err)
		}
		out, err := f.s.Execute(t.Context(), c, b, root)
		if err != nil || out.GetErrorCode() != "backup_ignore_invalid" || f.r.backups != 0 {
			t.Fatal(name, out, err)
		}
		if err = root.Remove(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
	c, b := f.attempt(t)
	c.Backup.Deadline = c.ReceivedAt.Add(-1)
	out, err := f.s.Execute(t.Context(), c, b, root)
	if err != nil || out.GetErrorCode() != "backup_timeout" || f.r.backups != 0 {
		t.Fatal(out, err)
	}
}

// The first ignore file that exists counts, alone: .halvoignore, else
// .pelicanignore, else .pteroignore. The patterns of the request always do.
//
// Task: TASK-0556 AC-03
func TestIgnoreFileOrder(t *testing.T) {
	const halvo, pelican, ptero = ".halvoignore", ".pelicanignore", ".pteroignore"
	pattern := map[string]string{halvo: "halvo.log", pelican: "pelican.log", ptero: "ptero.log"}
	for _, tc := range []struct {
		files []string
		want  string
	}{
		{nil, ""},
		{[]string{ptero}, "/data/**/ptero.log\n"},
		{[]string{pelican}, "/data/**/pelican.log\n"},
		{[]string{halvo}, "/data/**/halvo.log\n"},
		{[]string{ptero, pelican}, "/data/**/pelican.log\n"},
		{[]string{ptero, halvo}, "/data/**/halvo.log\n"},
		{[]string{pelican, halvo}, "/data/**/halvo.log\n"},
		{[]string{ptero, pelican, halvo}, "/data/**/halvo.log\n"},
	} {
		root := backupRoot(t)
		for _, name := range tc.files {
			if err := root.WriteFile(t.Context(), name, strings.NewReader(pattern[name]), int64(len(pattern[name])), 0600); err != nil {
				t.Fatal(err)
			}
		}
		got, err := readIgnore(t.Context(), root, []string{"cache/"})
		if want := "/data/**/cache/\n" + tc.want; err != nil || string(got) != want {
			t.Errorf("%v: %q, %v; want %q", tc.files, got, err, want)
		}
	}
}

// Each file has the limits of .halvoignore, and one that cannot be used fails
// the backup. The next file is no way out: it would silently change what the
// backup contains.
//
// Task: TASK-0556 AC-03
func TestUnusableIgnoreFile(t *testing.T) {
	for i, name := range ignoreFiles {
		for kind, tc := range map[string]struct{ content, want string }{
			"empty":       {"", ""},
			"invalid":     {"[bad", "backup_ignore_invalid"},
			"outside":     {"../other", "backup_ignore_invalid"},
			"at 64 KiB":   {strings.Repeat(strings.Repeat("a", 511)+"\n", 128), ""},
			"over 64 KiB": {strings.Repeat(strings.Repeat("a", 511)+"\n", 128) + "a", "limit"},
		} {
			root := backupRoot(t)
			if err := root.WriteFile(t.Context(), name, strings.NewReader(tc.content), int64(len(tc.content)), 0600); err != nil {
				t.Fatal(err)
			}
			for _, later := range ignoreFiles[i+1:] {
				if err := root.WriteFile(t.Context(), later, strings.NewReader("later.log"), 9, 0600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := readIgnore(t.Context(), root, nil)
			ok := err == nil && tc.want == "" && !strings.Contains(string(got), "later.log")
			if tc.want == "limit" {
				ok = errors.Is(err, fs.ErrLimitExceeded)
			} else if tc.want != "" {
				ok = runtime.Code(err) == tc.want
			}
			if !ok {
				t.Errorf("%s, %s: %d bytes, %v; want %q", name, kind, len(got), err, tc.want)
			}
		}
	}
}

// A directory, a link or a file that is too large under the name of an ignore
// file fails the backup before restic runs, as docs/operator/backups.md says.
//
// Task: TASK-0556 AC-03
func TestIgnoreFileOfAnotherKind(t *testing.T) {
	f := newFixture(t)
	for _, name := range ignoreFiles {
		for kind, create := range map[string]func(path, other string) error{
			"directory":     func(path, _ string) error { return os.Mkdir(path, 0700) },
			"symbolic link": func(path, other string) error { return os.Symlink(other, path) },
			"dangling link": func(path, _ string) error { return os.Symlink("nowhere", path) },
			"hard link":     func(path, other string) error { return os.Link(other, path) },
			"over 64 KiB":   func(path, _ string) error { return os.WriteFile(path, make([]byte, 64<<10+1), 0600) },
		} {
			dir := t.TempDir()
			root := backupRootAt(t, dir)
			other := filepath.Join(dir, "patterns")
			if err := errors.Join(os.WriteFile(other, []byte("*.log"), 0600), create(filepath.Join(dir, name), other)); err != nil {
				t.Fatal(err)
			}
			c, b := f.attempt(t)
			out, err := f.s.Execute(t.Context(), c, b, root)
			if err != nil || out.GetErrorCode() != "backup_failed" || f.r.backups != 0 {
				t.Errorf("%s, %s: %v, %v, %d backups", name, kind, out, err, f.r.backups)
			}
		}
	}
}

func FuzzBackupInput(f *testing.F) {
	f.Add(description())
	f.Add([]byte("[bad"))
	f.Add([]byte("*.log\n!keep.log\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 256<<10 {
			return
		}
		_, _ = Description(b)
		if len(b) <= 64<<10 {
			_, _ = TranslateIgnore(nil, b)
		}
	})
}
