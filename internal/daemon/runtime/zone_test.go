package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A zone is known when the host's list has exactly this name. Nothing else in
// or around the list can be selected.
//
// Task: TASK-0558 AC-03
func TestAttackKnownZone(t *testing.T) {
	outside := t.TempDir()
	dir := filepath.Join(outside, "zoneinfo")
	files := map[string]string{
		"Europe/Berlin": "TZif2", "America/Argentina/Ushuaia": "TZif2", "Etc/GMT+5": "TZif2", "CET": "TZif2",
		"posix/Europe/Berlin": "TZif2", "right/Europe/Berlin": "TZif2", "posixrules": "TZif2", "localtime": "TZif2",
		"tables": "# no zone", "empty": "", "../secret": "TZif2",
	}
	for name, content := range files {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"Europe/Busingen": "Berlin", "Escape": "../secret", "Out": outside} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	old := zoneDirs
	zoneDirs = []string{filepath.Join(outside, "missing"), dir}
	t.Cleanup(func() { zoneDirs = old })

	for _, name := range []string{"UTC", "Europe/Berlin", "America/Argentina/Ushuaia", "Etc/GMT+5", "CET", "Europe/Busingen"} {
		if !KnownZone(name) {
			t.Errorf("%q is unknown", name)
		}
	}
	for _, name := range []string{"", "Local", "Europe", "Europe/", "/Europe/Berlin", "Europe//Berlin", "europe/berlin", "EUROPE/BERLIN", "Europe/Atlantis", "Europe/Berlin/", "Europe/./Berlin",
		"posix/Europe/Berlin", "right/Europe/Berlin", "posixrules", "localtime", "tables", "empty", "Escape", "Out/secret", "../secret", "Europe/../../secret", "../zoneinfo/CET",
		dir + "/CET", ":CET", "CET\n", "CET\x00", "CET=x", "CET-1CEST", "America/Argentina/Ushuaia/x", "A/" + strings.Repeat("a", 63)} {
		if KnownZone(name) {
			t.Errorf("%q is known", name)
		}
	}
	zoneDirs = nil
	if !KnownZone("UTC") || KnownZone("Europe/Berlin") {
		t.Error("a host without zone files knows UTC and nothing else")
	}
}
