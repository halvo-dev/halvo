package runtime

import (
	"io"
	iofs "io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

// zoneDirs are the directories of the host's time zone files.
var zoneDirs = []string{"/usr/share/zoneinfo", "/etc/zoneinfo"}

// zoneName is the form of ServerSpec.timezone, at most 64 bytes.
var zoneName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+-]*(/[A-Za-z0-9][A-Za-z0-9_+-]*){0,2}$`)

// KnownZone reports whether the host's zone list has the time zone name. The
// name only selects among the entries of that list, segment by segment; no path
// is built from it (S-12). UTC is known on every host.
func KnownZone(name string) bool {
	return name == "UTC" || slices.ContainsFunc(zoneDirs, func(dir string) bool { return zoneIn(dir, name) })
}

func zoneIn(dir, name string) bool {
	if len(name) > 64 || !zoneName.MatchString(name) {
		return false
	}
	segments := strings.Split(name, "/")
	// Files next to the zones: the zone of the host itself, the rules for a TZ
	// without rules, and the copies of the whole list with and without leap
	// seconds, which most images lack.
	if slices.Contains([]string{"localtime", "posixrules", "posix", "right"}, segments[0]) {
		return false
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	at := "."
	for _, segment := range segments {
		entries, err := iofs.ReadDir(root.FS(), at)
		if err != nil {
			return false
		}
		i := slices.IndexFunc(entries, func(e iofs.DirEntry) bool { return e.Name() == segment })
		if i < 0 {
			return false
		}
		at = path.Join(at, entries[i].Name())
	}
	if info, err := root.Stat(at); err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := root.Open(at)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	// zone.tab and the other tables of the directory are no zones.
	magic := make([]byte, 4)
	_, err = io.ReadFull(f, magic)
	return err == nil && string(magic) == "TZif"
}
