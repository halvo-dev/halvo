package backup

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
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
	c, b := f.attempt(t)
	root := backupRoot(t)
	if err := root.WriteFile(t.Context(), ".halvoignore", strings.NewReader("[bad"), 4, 0600); err != nil {
		t.Fatal(err)
	}
	out, err := f.s.Execute(t.Context(), c, b, root)
	if err != nil || out.GetErrorCode() != "backup_ignore_invalid" || f.r.backups != 0 {
		t.Fatal(out, err)
	}
	c, b = f.attempt(t)
	c.Backup.Deadline = c.ReceivedAt.Add(-1)
	if err = root.Remove(t.Context(), ".halvoignore"); err != nil {
		t.Fatal(err)
	}
	out, err = f.s.Execute(t.Context(), c, b, root)
	if err != nil || out.GetErrorCode() != "backup_timeout" || f.r.backups != 0 {
		t.Fatal(out, err)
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
