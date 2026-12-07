package selfupdate

import (
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/release"
)

func FuzzDaemonUpdatePlatform(f *testing.F) {
	// TestSelectArtifact's codename parsing and distro/generic fallback cases.
	for _, seed := range []struct{ data, os, arch string }{
		{"NAME=Ubuntu\nVERSION_CODENAME=noble\n", "linux", "arm64"},
		{"VERSION_CODENAME=bookworm\n", "linux", "amd64"},
		{"VERSION_CODENAME=trixie\n", "linux", "arm64"},
		{"VERSION_CODENAME=\"../x\"\n", "linux", "riscv64"},
		{"", "darwin", "arm64"},
	} {
		f.Add(seed.data, seed.os, seed.arch)
	}
	f.Fuzz(func(t *testing.T, data, os, arch string) {
		distro := osCodename(strings.NewReader(data))
		if len(distro) > 64 || strings.ContainsAny(distro, "/\\ \t") {
			t.Fatal("unsafe distro escaped os-release parser")
		}
		m := &release.Manifest{Version: "1.1.0", Artifacts: []release.Artifact{
			{Name: "halvo_1.1.0_amd64.deb", Kind: release.KindDeb, OS: "linux", Arch: "amd64"},
			{Name: "halvod_1.1.0_amd64.deb", Kind: release.KindDeb, OS: "linux", Arch: "amd64"},
			{Name: "halvod_1.1.0_bookworm_amd64.deb", Kind: release.KindDeb, OS: "linux", Arch: "amd64", Distro: "bookworm"},
			{Name: "halvod_1.1.0_noble_arm64.deb", Kind: release.KindDeb, OS: "linux", Arch: "arm64", Distro: "noble"},
		}}
		a, ok := SelectArtifact(m, Platform{OS: os, Arch: arch, Distro: distro})
		want := ""
		if os == "linux" && arch == "amd64" {
			want = "halvod_1.1.0_amd64.deb"
			if distro == "bookworm" {
				want = "halvod_1.1.0_bookworm_amd64.deb"
			}
		} else if os == "linux" && arch == "arm64" && distro == "noble" {
			want = "halvod_1.1.0_noble_arm64.deb"
		}
		if ok != (want != "") || a.Name != want {
			t.Fatalf("wrong package for platform: %q, want %q", a.Name, want)
		}
	})
}
