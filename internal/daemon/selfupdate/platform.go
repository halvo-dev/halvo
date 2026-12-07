package selfupdate

import (
	"bufio"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/halvo/halvo/internal/shared/release"
)

// Platform is what the daemon selects its package by (SPEC-0012 D15).
type Platform struct {
	OS, Arch string
	// Distro is VERSION_CODENAME of /etc/os-release ("" if absent).
	Distro string
}

// HostPlatform is this host's platform.
func HostPlatform() Platform {
	p := Platform{OS: runtime.GOOS, Arch: runtime.GOARCH}
	if f, err := os.Open("/etc/os-release"); err == nil {
		p.Distro = osCodename(f)
		_ = f.Close()
	}
	return p
}

// osCodename reads VERSION_CODENAME of an os-release file (at most 64 KiB).
func osCodename(r io.Reader) string {
	s := bufio.NewScanner(io.LimitReader(r, 64<<10))
	for s.Scan() {
		if v, ok := strings.CutPrefix(strings.TrimSpace(s.Text()), "VERSION_CODENAME="); ok {
			v = strings.Trim(v, `"'`)
			if v != "" && len(v) <= 64 && !strings.ContainsAny(v, "/\\ \t") {
				return v
			}
		}
	}
	_ = s.Err() // a read error leaves the codename unknown
	return ""
}

// SelectArtifact picks the halvod .deb for p: one built for the OS codename,
// else a distro-independent one (no distro). The panel package of the same
// release never matches. ok is false when the release has no daemon package
// for this platform (update_unsupported_platform).
func SelectArtifact(m *release.Manifest, p Platform) (release.Artifact, bool) {
	var generic *release.Artifact
	for i, a := range m.Artifacts {
		if a.Kind != release.KindDeb || a.OS != p.OS || a.Arch != p.Arch || !m.IsPackage(a, release.PackageDaemon) {
			continue
		}
		if p.Distro != "" && a.Distro == p.Distro {
			return a, true
		}
		if a.Distro == "" && generic == nil {
			generic = &m.Artifacts[i]
		}
	}
	if generic != nil {
		return *generic, true
	}
	return release.Artifact{}, false
}
