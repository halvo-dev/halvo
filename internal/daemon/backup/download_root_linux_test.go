//go:build linux && halvo_root && halvo_restic

package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"path/filepath"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// AC: SPEC-0006 AC-13
func TestRootDownloadRealResticSnapshot(t *testing.T) {
	f := newFixture(t)
	s, err := newRootService(t.Context(), t, Options{Store: f.db, BackupsDir: filepath.Join(f.dir, "native-download"), ResticPath: pinnedRestic(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	f.s = s
	init := f.run(t, f.command(t, &daemonv1.InitRepository{Repository: f.repo}))
	if init.Result().GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(init.Result())
	}
	root := backupRoot(t)
	const content = "native restic download payload"
	if err = root.WriteFile(t.Context(), "world.dat", strings.NewReader(content), int64(len(content)), 0600); err != nil {
		t.Fatal(err)
	}
	c, b := f.attempt(t)
	result, err := s.Execute(t.Context(), c, b, root)
	if err != nil || result.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatal(result, err)
	}
	prepare := prepareDownload(t, f, b.ServerId, 3600, func(d *daemonv1.PrepareBackupDownload) { d.SnapshotId = result.GetBackup().GetSnapshotId() })
	d := prepare.GetPrepareBackupDownload()
	var out bytes.Buffer
	if err = s.Download(t.Context(), d.ServerId, d.BackupId, d.TokenJti, &out, func(string) {}, func() {}); err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(&out)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	found := false
	for {
		h, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		if strings.Contains(h.Name, "meta") {
			t.Fatal("description leaked into /data dump", h.Name)
		}
		if strings.TrimPrefix(h.Name, "data/") == "world.dat" || h.Name == "world.dat" {
			got, e := io.ReadAll(tr)
			if e != nil || string(got) != content {
				t.Fatal(string(got), e)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("native snapshot file missing")
	}
	if _, err = io.Copy(io.Discard, io.LimitReader(gz, 1<<20)); err != nil {
		t.Fatal("truncated gzip trailer", err)
	}
}
