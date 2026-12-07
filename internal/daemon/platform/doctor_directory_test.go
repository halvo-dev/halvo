package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/quota"
)

// TASK-0421 AC-02: even the read-only and quick doctors refuse 0755.
func TestDoctorRefusesQuotaDirectoryMode(t *testing.T) {
	saved := openDoctorRuntime
	t.Cleanup(func() { openDoctorRuntime = saved })
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return &fakeDoctorRuntime{}, nil }
	for _, flag := range []string{"--servers-dir", "--backups-dir"} {
		for _, quick := range []bool{false, true} {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // regression fixture: reproduce the refused 0755 directory
				t.Fatal(err)
			}
			args := []string{"doctor", "--json", "--state-dir", t.TempDir(), "--servers-dir", filepath.Join(t.TempDir(), "missing"), flag, dir}
			if quick {
				args = append(args, "--quick")
			}
			c, err := config.Parse(args)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if rc := Doctor(t.Context(), c, &out); rc != 2 {
				t.Fatalf("%s quick=%v: exit %d: %s", flag, quick, rc, &out)
			}
			var result struct {
				Checks []doctor.Check `json:"checks"`
			}
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, check := range result.Checks {
				if check.ID == "quota_directories" && check.Status == doctor.Failed && strings.Contains(check.Detail, dir) && strings.Contains(check.Detail, "found mode 0755 owner") && strings.Contains(check.Detail, "sudo chmod 0700") {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing failure: %s", &out)
			}
			if mode, _ := modeOwner(t, dir); mode != 0o755 {
				t.Fatal("doctor changed mode")
			}
		}
	}
}

// TASK-0421 AC-02: each filesystem error gets an actionable hint, even
// when no mode/owner repair command could be produced.
func TestQuotaDirectoryFix(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{syscall.ELOOP, "replace the symlink with a real directory"},
		{syscall.EACCES, "run halvod doctor as root"},
		{syscall.ENOTDIR, "replace it with a real directory"},
		{quota.ErrInvalidConfig, "apply the repair command"},
		{syscall.EIO, "check the configured path and filesystem"},
	} {
		if got := quotaDirectoryFix(fmt.Errorf("wrapped: %w", tc.err)); !strings.Contains(got, tc.want) {
			t.Errorf("%v: fix %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestQuotaDirectoryCheckNotDirectory(t *testing.T) {
	base := t.TempDir()
	file, link := filepath.Join(base, "file"), filepath.Join(base, "link")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, link} {
		check := quotaDirectoryCheck(config.Config{ServersDir: path, BackupsDir: filepath.Join(base, "missing")})
		if check.Status != doctor.Failed || !strings.Contains(check.Fix, "real directory") || !strings.Contains(check.Fix, path) {
			t.Fatalf("%s: %+v", path, check)
		}
	}
}
