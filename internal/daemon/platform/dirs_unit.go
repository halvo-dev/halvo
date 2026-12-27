package platform

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
)

// The unit halvod is installed with has no file system restrictions
// (SPEC-0011 D38), but a drop-in can add some. The target of a symlinked
// directory (SPEC-0017 D13) is easily forgotten there.

// hiddenHint and readOnlyHint explain a target the start cannot use.
const hiddenHint = " (or halvod.service hides it: ProtectHome=, PrivateTmp=, InaccessiblePaths= or TemporaryFileSystem=)"

func readOnlyHint(dir string) string {
	return " for it. If halvod.service does that (systemctl cat halvod.service): " + unitFix(dir, false)
}

// unitFix is what the operator does about a restriction; ReadWritePaths=
// cannot bring back a hidden directory.
func unitFix(dir string, hidden bool) string {
	fix := "run systemctl edit halvod.service and remove the restriction"
	if !hidden {
		fix += ", or add ReadWritePaths=" + dir + " below [Service]"
	}
	return fix + "; then restart halvod.service"
}

// unitProperties are the systemd settings that keep a service from writing
// to a directory.
var unitProperties = []string{"ProtectSystem", "ProtectHome", "PrivateTmp", "ReadWritePaths", "ReadOnlyPaths", "InaccessiblePaths", "TemporaryFileSystem", "BindPaths"}

// unitSettings reads them of the installed unit; tests replace it. Without
// systemd it is empty.
var unitSettings = func() map[string]string {
	code, out := runFirewallTool(context.Background(), "systemctl", "show", "halvod.service", "--property="+strings.Join(unitProperties, ","))
	if code != 0 {
		return nil
	}
	return parseUnitSettings(out)
}

func parseUnitSettings(out string) map[string]string {
	settings := map[string]string{}
	for line := range strings.Lines(out) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			settings[key] = value
		}
	}
	return settings
}

// unitForbids names the setting that hides dir from the service or makes it
// read-only there, or "". BindPaths= shows a directory whatever else is set.
// Of the settings about writing, the one with the longest matching path
// decides, and for the same path ReadWritePaths= does (systemd.exec(5)).
func unitForbids(settings map[string]string, dir string) (setting string, hidden bool) {
	on := func(key string, values ...string) bool { return slices.Contains(values, settings[key]) }
	// matches is the length of the longest path in the list that dir is in.
	matches := func(paths ...string) int {
		longest := 0
		for _, p := range paths {
			p, _, _ = strings.Cut(strings.TrimLeft(p, "-+"), ":") // /path:options
			if p = filepath.Clean(p); within(dir, p) {
				longest = max(longest, len(p))
			}
		}
		return longest
	}
	list := func(key string) int { return matches(strings.Fields(settings[key])...) }
	home, tmp := matches("/home", "/root", "/run/user"), matches("/tmp", "/var/tmp")
	switch {
	case list("BindPaths") > 0:
		return "", false
	case list("InaccessiblePaths") > 0:
		return "InaccessiblePaths=", true
	case list("TemporaryFileSystem") > 0:
		return "TemporaryFileSystem=", true
	case home > 0 && on("ProtectHome", "yes", "true", "tmpfs"):
		return "ProtectHome=" + settings["ProtectHome"], true
	case tmp > 0 && !on("PrivateTmp", "", "no", "false"):
		return "PrivateTmp=" + settings["PrivateTmp"], true
	}
	longest := list("ReadWritePaths")
	readOnly := func(name string, length int) {
		if length > longest {
			setting, longest = name, length
		}
	}
	readOnly("ReadOnlyPaths=", list("ReadOnlyPaths"))
	if on("ProtectHome", "read-only") {
		readOnly("ProtectHome=read-only", home)
	}
	protect := "ProtectSystem=" + settings["ProtectSystem"]
	switch {
	case on("ProtectSystem", "strict"):
		readOnly(protect, matches("/"))
	case on("ProtectSystem", "full"):
		readOnly(protect, matches("/usr", "/boot", "/efi", "/etc"))
	case on("ProtectSystem", "yes", "true"):
		readOnly(protect, matches("/usr", "/boot", "/efi"))
	}
	return setting, false
}
