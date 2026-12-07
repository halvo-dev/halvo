package platform

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Timezone is the zone of server and installer containers (SPEC-0014 D8).
type Timezone struct {
	// Name is the IANA name passed as TZ; UTC when Warning is set.
	Name string
	// Source is "flag", "/etc/timezone", "/etc/localtime" or "default".
	Source string
	// Warning is the doctor warning: the configured or detected zone is
	// invalid, or none could be determined.
	Warning string
}

// hostZoneFiles are the host files of the zone detection; tests replace them.
var hostZoneFiles = struct{ timezone, localtime string }{"/etc/timezone", "/etc/localtime"}

// ResolveTimezone is --timezone, or the host zone (/etc/timezone, then the
// IANA name of the /etc/localtime symlink), validated with
// time.LoadLocation. The name is used exactly as given or found, never
// rewritten (the Wings "sanitizing" bug); an invalid or undeterminable zone
// is UTC with a warning.
func ResolveTimezone(flag string) Timezone {
	if flag != "" {
		if validZone(flag) {
			return Timezone{Name: flag, Source: "flag"}
		}
		return Timezone{Name: "UTC", Source: "flag", Warning: "--timezone is not a valid IANA time zone; using UTC"}
	}
	if b, err := os.ReadFile(hostZoneFiles.timezone); err == nil && len(b) <= 256 {
		name := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
		if validZone(name) {
			return Timezone{Name: name, Source: "/etc/timezone"}
		}
		return Timezone{Name: "UTC", Source: "/etc/timezone", Warning: "/etc/timezone does not hold a valid IANA time zone; using UTC (set --timezone)"}
	}
	if target, err := os.Readlink(hostZoneFiles.localtime); err == nil {
		if _, name, ok := strings.Cut(filepath.ToSlash(target), "zoneinfo/"); ok {
			if validZone(name) {
				return Timezone{Name: name, Source: "/etc/localtime"}
			}
		}
		return Timezone{Name: "UTC", Source: "/etc/localtime", Warning: "the /etc/localtime link names no valid IANA time zone; using UTC (set --timezone)"}
	}
	return Timezone{Name: "UTC", Source: "default", Warning: "the host time zone cannot be determined; using UTC (set --timezone)"}
}

// zoneRune is a character of an IANA zone name.
func zoneRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/_+-", r)
}

// validZone accepts an IANA name time.LoadLocation knows. "Local" and the
// empty name are not zone names (they are the daemon's own zone and UTC in
// Go, but mean nothing to a container's TZ).
func validZone(name string) bool {
	if name == "" || name == "Local" || len(name) > 128 {
		return false
	}
	for _, r := range name {
		if !zoneRune(r) {
			return false
		}
	}
	_, err := time.LoadLocation(name)
	return err == nil
}
