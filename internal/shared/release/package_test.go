package release_test

import (
	"slices"
	"testing"

	"github.com/halvo/halvo/internal/shared/release"
)

func deb(name, arch, distro string) release.Artifact {
	return release.Artifact{Name: name, Kind: release.KindDeb, OS: "linux", Arch: arch, Distro: distro, URL: name}
}

// A release lists halvo and halvod for every platform, in the ReadDir order
// of tools/release assemble: each client must get its own package whatever
// the order (the TASK-0119 run 11 daemon installed the panel package).
func TestFindPackageSelectsByPackage(t *testing.T) {
	both := []release.Artifact{
		{Name: "halvo_0.90.1_linux_amd64.tar.gz", Kind: release.KindBinary, OS: "linux", Arch: "amd64", URL: "t"},
		deb("halvo_0.90.1_noble_amd64.deb", "amd64", "noble"),
		deb("halvo_0.90.1_trixie_amd64.deb", "amd64", "trixie"),
		deb("halvod_0.90.1_noble_amd64.deb", "amd64", "noble"),
		deb("halvod_0.90.1_trixie_amd64.deb", "amd64", "trixie"),
	}
	reversed := slices.Clone(both)
	slices.Reverse(reversed)
	for _, arts := range [][]release.Artifact{both, reversed} {
		m := &release.Manifest{Version: "0.90.1", Artifacts: arts}
		for pkg, want := range map[string]string{release.PackagePanel: "halvo_0.90.1_noble_amd64.deb", release.PackageDaemon: "halvod_0.90.1_noble_amd64.deb"} {
			if a, ok := m.FindPackage(pkg, "linux", "amd64", "noble"); !ok || a.Name != want {
				t.Errorf("FindPackage(%s) = %q %v, want %q", pkg, a.Name, ok, want)
			}
		}
		if a, ok := m.FindPackage(release.PackageDaemon, "linux", "amd64", "trixie"); !ok || a.Name != "halvod_0.90.1_trixie_amd64.deb" {
			t.Errorf("FindPackage(halvod, trixie) = %q %v", a.Name, ok)
		}
		if a, ok := m.FindPackage(release.PackageDaemon, "linux", "amd64", ""); !ok || a.Kind != release.KindDeb || !m.IsPackage(a, release.PackageDaemon) {
			t.Errorf("FindPackage(halvod, any distro) = %+v %v", a, ok)
		}
		if _, ok := m.FindPackage(release.PackageDaemon, "linux", "arm64", "noble"); ok {
			t.Error("FindPackage found a package for another arch")
		}
	}
}

func TestFindPackageWithoutTheOtherPackage(t *testing.T) {
	panelOnly := &release.Manifest{Version: "0.90.1", Artifacts: []release.Artifact{deb("halvo_0.90.1_noble_amd64.deb", "amd64", "noble")}}
	if a, ok := panelOnly.FindPackage(release.PackageDaemon, "linux", "amd64", "noble"); ok {
		t.Errorf("daemon got %q from a panel-only release", a.Name)
	}
	daemonOnly := &release.Manifest{Version: "0.90.1", Artifacts: []release.Artifact{deb("halvod_0.90.1_noble_amd64.deb", "amd64", "noble")}}
	if a, ok := daemonOnly.FindPackage(release.PackagePanel, "linux", "amd64", "noble"); ok {
		t.Errorf("panel got %q from a daemon-only release", a.Name)
	}
}

// The package comes from the full signed name: prefixes, other versions,
// a name naming another distro or arch, and other kinds never match.
func TestIsPackageIsStrict(t *testing.T) {
	m := &release.Manifest{Version: "1.2.0"}
	for _, tc := range []struct {
		a    release.Artifact
		pkg  string
		want bool
	}{
		{deb("halvo_1.2.0_noble_amd64.deb", "amd64", "noble"), "halvo", true},
		{deb("halvod_1.2.0_noble_amd64.deb", "amd64", "noble"), "halvod", true},
		{deb("halvo_1.2.0_amd64.deb", "amd64", ""), "halvo", true},
		{deb("halvo_1.2.0_amd64.deb", "amd64", "noble"), "halvo", true}, // distro only in the manifest field
		{deb("halvod_1.2.0_noble_amd64.deb", "amd64", "noble"), "halvo", false},
		{deb("halvo_1.2.0_noble_amd64.deb", "amd64", "noble"), "halvod", false},
		{deb("halvo-panel_1.2.0_noble_amd64.deb", "amd64", "noble"), "halvo", false},
		{deb("halvo_1.2.1_noble_amd64.deb", "amd64", "noble"), "halvo", false},
		{deb("halvo_1.2.0-rc.1_noble_amd64.deb", "amd64", "noble"), "halvo", false},
		{deb("halvo_1.2.0_trixie_amd64.deb", "amd64", "noble"), "halvo", false},
		{deb("halvo_1.2.0_noble_amd64.deb", "amd64", ""), "halvo", false},
		{deb("halvo_1.2.0_noble_arm64.deb", "amd64", "noble"), "halvo", false},
		{deb("halvo_1.2.0_x_noble_amd64.deb", "amd64", "noble"), "halvo", false},
		{deb("halvo_1.2.0_noble_amd64.deb.sig", "amd64", "noble"), "halvo", false},
		{deb("halvo_1.2.0_noble_amd64.deb", "amd64", "noble"), "", false},
		{release.Artifact{Name: "halvo_1.2.0_noble_amd64.deb", Kind: release.KindBinary, OS: "linux", Arch: "amd64", Distro: "noble"}, "halvo", false},
	} {
		if got := m.IsPackage(tc.a, tc.pkg); got != tc.want {
			t.Errorf("IsPackage(%q distro %q, %q) = %v, want %v", tc.a.Name, tc.a.Distro, tc.pkg, got, tc.want)
		}
	}
}
