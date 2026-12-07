package cli_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/backup"
	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/shared/recovery"
)

const profileInstance = "ins_01m834d12we2e8b2v8d8353hcz"

var profileCreated = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func profilePlaintext() []byte {
	return []byte(`{"format":"halvo.panel-profile-content/v1","profile_version":1,"instance_id":"` + profileInstance + `","created_at":"2026-12-02T10:00:00Z",` +
		`"halvo_version":"v1.0.0","settings":[],"roles":[],"eggs":[],"schedules":[],"users":[{"id":"usr_01m834d12we2e8b2v8d8353hcz","username":"admin","email":"admin@example.test","root_admin":true,"role_ids":[]}]}`)
}

// katWords returns the published known-answer words (public test entropy).
func katWords(t *testing.T) (string, recovery.PublicKey) {
	t.Helper()
	var kat backup.RecoveryKnownAnswerVector
	if err := json.Unmarshal([]byte(backup.RecoveryKnownAnswer), &kat); err != nil {
		t.Fatal(err)
	}
	s, err := recovery.ParseWords(kat.Words)
	if err != nil {
		t.Fatal(err)
	}
	_, pub, err := s.KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(kat.Words, " "), pub
}

func writeProfileFile(t *testing.T, f recovery.ProfileFile) string {
	t.Helper()
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	return writeRaw(t, data)
}

func writeRaw(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func halvoOffline(stdin string, args ...string) run {
	var out, errOut bytes.Buffer
	code := cli.Main(context.Background(), args, cli.IO{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errOut, Env: func(string) string { return "" }})
	return run{code: code, stdout: out.String(), stderr: errOut.String()}
}

// AC: SPEC-0006 AC-68
// Task: TASK-0415 AC-06
func TestRecoverProfileRoundTripWithKnownAnswerWords(t *testing.T) {
	words, pub := katWords(t)
	f, err := recovery.SealProfile(pub, profileInstance, profileCreated, "v1.0.0", profilePlaintext())
	if err != nil {
		t.Fatal(err)
	}
	path := writeProfileFile(t, f)
	r := halvoOffline(words+"\n", "recover", "--profile", path)
	if r.code != 0 || r.stdout != string(profilePlaintext())+"\n" {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
}

// AC: SPEC-0006 AC-68
// Task: TASK-0415 NEG-01
// Task: TASK-0415 NEG-04
func TestRecoverProfileRefusesWithoutOutput(t *testing.T) {
	words, pub := katWords(t)
	f, err := recovery.SealProfile(pub, profileInstance, profileCreated, "v1.0.0", profilePlaintext())
	if err != nil {
		t.Fatal(err)
	}
	good := writeProfileFile(t, f)
	tampered := f
	tampered.CreatedAt = "2026-12-02T10:00:01Z"
	other, err := recovery.NewSecret(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherWords := strings.Join(other.Words(), " ")
	data, _ := json.Marshal(f)
	for name, c := range map[string]struct {
		stdin string
		args  []string
		want  string
	}{
		"foreign recipient":  {otherWords, []string{"recover", "--profile", good}, "cannot be opened"},
		"invalid words":      {strings.Replace(words, "art", "zoo", 1), []string{"recover", "--profile", good}, ""},
		"no words":           {"", []string{"recover", "--profile", good}, ""},
		"newer version":      {words, []string{"recover", "--profile", writeRaw(t, bytes.Replace(data, []byte(`"profile_version":1`), []byte(`"profile_version":2`), 1))}, "needs a newer Halvo"},
		"aad mismatch":       {words, []string{"recover", "--profile", writeProfileFile(t, tampered)}, "cannot be opened"},
		"truncated":          {words, []string{"recover", "--profile", writeRaw(t, data[:len(data)/2])}, "invalid panel profile"},
		"with repository":    {words, []string{"recover", "--profile", good, "--repository", "/srv/r"}, "--profile takes no"},
		"with recovery file": {words, []string{"recover", "--profile", good, "--recovery-file", good}, "--profile takes no"},
		"missing file":       {words, []string{"recover", "--profile", filepath.Join(t.TempDir(), "none.json")}, ""},
	} {
		r := halvoOffline(c.stdin, c.args...)
		if r.code == 0 || r.stdout != "" || !strings.Contains(r.stderr, c.want) || strings.Contains(r.stderr, "admin@example.test") {
			t.Errorf("%s: code %d stdout %q stderr %q", name, r.code, r.stdout, r.stderr)
		}
	}
}
