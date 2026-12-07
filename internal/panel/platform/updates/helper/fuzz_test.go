package helper

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/shared/ids"
)

func FuzzHelperRequest(f *testing.F) {
	good := fmt.Sprintf(`{"run_id":%q,"version":"1.2.0","channel":"stable","requested_by":""}`, ids.New(ids.UpdateRun))
	// Corpus from TestRequestRefusals: malformed/extra fields and symlinks,
	// alongside the valid request those boundary cases wrap.
	for _, data := range []string{good, good + `{}`, `{}`, `{"url":"https://evil"}`, `[]`} {
		f.Add([]byte(data), false)
		f.Add([]byte(data), true)
	}
	f.Add(make([]byte, updates.MaxRequestBytes+1), false)
	dir := f.TempDir()
	outside := filepath.Join(f.TempDir(), "attacker.json")
	path := filepath.Join(dir, updates.RequestFile)
	f.Fuzz(func(t *testing.T, data []byte, symlink bool) {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if symlink {
			if err := os.WriteFile(outside, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, path); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := ReadRequest(dir, os.Getuid())
		want, parseErr := updates.ParseRequest(data)
		if symlink || parseErr != nil {
			if !errors.Is(err, ErrRequestRefused) || got != (updates.Request{}) {
				t.Fatal("untrusted request or symlink was accepted")
			}
		} else if err != nil || got != want {
			t.Fatalf("regular request differs from validated document: %v", err)
		}
		if _, err := ReadRequest(dir, os.Getuid()+1); !errors.Is(err, ErrRequestRefused) {
			t.Fatal("wrong directory owner was trusted")
		}
	})
}
