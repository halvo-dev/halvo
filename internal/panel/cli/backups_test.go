package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/recovery"
	"github.com/halvo/halvo/internal/shared/secret"
)

func TestRecoverNeedsNoDatabase(t *testing.T) {
	s, err := recovery.NewSecret(bytes.NewReader(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	_, pub, err := s.KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	password := secret.New("offline-recovery-test-password")
	f, err := recovery.Wrap(pub, ids.New(ids.BackupRepository), password)
	if err != nil {
		t.Fatal(err)
	}
	f.OriginServerId = ids.New(ids.Server)
	f.CreatedAt = time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "recovery.json")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, logs bytes.Buffer
	code := Main(t.Context(), []string{"recover", "--repository", "/offline/repository", "--recovery-file", file, "--password-fd", "1"}, IO{Stdin: strings.NewReader(strings.Join(s.Words(), " ")), Stdout: &out, Stderr: &logs, Env: func(string) string { t.Error("offline recovery read environment/database config"); return "" }})
	if code != 0 || strings.TrimSpace(out.String()) != password.Reveal() {
		t.Fatalf("offline recovery failed (code %d)", code)
	}
	if strings.Contains(logs.String(), password.Reveal()) {
		t.Fatal("recovered password escaped descriptor")
	}
}

func TestRecoverySidecarReadIsBounded(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "oversized-*.json")
	if err != nil {
		t.Fatal(err)
	}
	file := f.Name()
	if err := f.Truncate(64 << 20); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := readBoundedFile(file, 4096); err == nil || data != nil {
		t.Fatal("oversized sidecar accepted")
	}
	var out, logs bytes.Buffer
	if code := Main(t.Context(), []string{"recover", "--repository", "/offline/repository", "--recovery-file", file, "--password-fd", "1"}, IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &logs}); code == 0 || out.Len() != 0 {
		t.Fatal("oversized file reached recovery")
	}
}

func TestRecoveryInitRefusesPipeWithoutAcceptRisk(t *testing.T) {
	var out, logs bytes.Buffer
	code := Main(t.Context(), []string{"recovery", "init"}, IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &logs})
	if code == 0 || out.Len() != 0 {
		t.Fatal("non-terminal init generated words without acceptance")
	}
}
