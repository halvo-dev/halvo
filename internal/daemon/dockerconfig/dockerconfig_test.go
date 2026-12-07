package dockerconfig

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

var requested = []Key{{"userland-proxy", false}, {"userns-remap", "default"}}

// AC-14: setup-docker writes only with --fresh-install, merges without
// touching other keys, exits 3 on a conflict and 2 on a bad file with the
// file byte-identical, and writes atomically.
// AC: SPEC-0004 AC-14
func TestSetupDocker(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.json")
	var out bytes.Buffer
	if code := Run(path, requested, false, &out); code != ExitOK {
		t.Fatal(code, out.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("written without --fresh-install")
	}
	if code := Run(path, requested, true, &out); code != ExitOK {
		t.Fatal(code, out.String())
	}
	b, _ := os.ReadFile(path) //nolint:gosec // test file
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil || got["userland-proxy"] != false || got["userns-remap"] != "default" || len(got) != 2 {
		t.Fatal(got, err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatal("a new daemon.json is 0600", st.Mode())
	}
	// Merge: other keys are kept verbatim in value.
	if err := os.WriteFile(path, []byte(`{"log-driver": "local", "data-root": "/srv/docker", "userns-remap": "default"}`), 0o644); err != nil { //nolint:gosec // daemon.json is world-readable
		t.Fatal(err)
	}
	if code := Run(path, requested, true, &out); code != ExitOK {
		t.Fatal(code)
	}
	b, _ = os.ReadFile(path) //nolint:gosec // test file
	got = nil
	if err := json.Unmarshal(b, &got); err != nil || got["log-driver"] != "local" || got["data-root"] != "/srv/docker" || got["userland-proxy"] != false {
		t.Fatal(got)
	}
	for name, content := range map[string]string{
		"conflict":  `{"userland-proxy": true}`,
		"invalid":   `{"userland-proxy": fal`,
		"duplicate": `{"a": 1, "a": 2}`,
		"array":     `[]`,
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil { //nolint:gosec // daemon.json is world-readable
			t.Fatal(err)
		}
		want := ExitBadFile
		if name == "conflict" {
			want = ExitConflict
		}
		if code := Run(path, requested, true, &out); code != want {
			t.Errorf("%s: exit %d, want %d", name, code, want)
		}
		if b, _ := os.ReadFile(path); string(b) != content { //nolint:gosec // test file
			t.Errorf("%s: file changed", name)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatal("temporary file left", entries)
	}
}

// Review minor 7: an existing file keeps its mode; a symlinked daemon.json
// is refused and neither followed nor replaced.
func TestSetupDockerModeAndSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.json")
	if err := os.WriteFile(path, []byte("{}"), 0o640); err != nil { //nolint:gosec // daemon.json mode under test
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := Run(path, requested, true, &out); code != ExitOK {
		t.Fatal(code, out.String())
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o640 {
		t.Fatal("mode not kept", st.Mode())
	}
	target := filepath.Join(dir, "elsewhere.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if code := Run(link, requested, true, &out); code != ExitBadFile {
		t.Fatal("symlink accepted", code)
	}
	if b, _ := os.ReadFile(target); string(b) != "{}" { //nolint:gosec // test file
		t.Fatal("symlink target changed")
	}
	if st, _ := os.Lstat(link); st.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink replaced")
	}
	if err := Write(link, []byte("{}")); err == nil {
		t.Fatal("Write replaced a symlink")
	}
}
