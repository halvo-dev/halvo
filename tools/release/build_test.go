package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// SPEC-0012 D1, D2, D6, D31, AC-03: one build produces the binary tarballs,
// SBOMs and .deb packages of every architecture and distribution, the
// unsigned manifest (valid for the client parser) and the unsigned channel
// index listing it, and nothing of an APT repository.
// AC: SPEC-0012 AC-03
func TestBuildReleaseLayout(t *testing.T) {
	parallelFixtureTest(t)
	src := newFixture(t, fixtureOptions{})
	backup, pins := fakeBackupBinaries(t, []string{"amd64", "arm64"})
	out := buildFixtureRelease(t, src, "1.2.0", []string{"amd64", "arm64"}, backup, pins)
	m := readManifest(t, out, "1.2.0")
	if m.Version != "1.2.0" || m.Channel != release.ChannelStable || m.ContractVersion != "v1.9" || m.MinUpgradeFrom != "0.1.0" || m.Changelog != "Halvo 1.2.0\n" {
		t.Fatalf("manifest header %+v", m)
	}
	got := kinds(m)
	want := map[string][]string{
		release.KindBinary: {"halvo_1.2.0_linux_amd64.tar.gz", "halvo_1.2.0_linux_arm64.tar.gz"},
		release.KindSBOM: {
			"halvo-packages_1.2.0_linux_amd64.spdx.json", "halvo-packages_1.2.0_linux_arm64.spdx.json",
			"halvo-panel_1.2.0_linux_amd64.spdx.json", "halvo-panel_1.2.0_linux_arm64.spdx.json",
			"halvo_1.2.0_linux_amd64.spdx.json", "halvo_1.2.0_linux_arm64.spdx.json",
			"halvod-sources_1.2.0.tar", "halvod_1.2.0_linux_amd64.spdx.json", "halvod_1.2.0_linux_arm64.spdx.json",
		},
		release.KindImage: {
			"halvo-panel_1.2.0_linux_amd64.tar", "halvo-panel_1.2.0_linux_arm64.tar",
			"halvod_1.2.0_linux_amd64.tar", "halvod_1.2.0_linux_arm64.tar",
		},
		release.KindDeb: {
			"halvo_1.2.0_noble_amd64.deb", "halvo_1.2.0_noble_arm64.deb", "halvo_1.2.0_trixie_amd64.deb", "halvo_1.2.0_trixie_arm64.deb",
			"halvod_1.2.0_noble_amd64.deb", "halvod_1.2.0_noble_arm64.deb", "halvod_1.2.0_trixie_amd64.deb", "halvod_1.2.0_trixie_arm64.deb",
		},
	}
	for k, w := range want {
		if !slices.Equal(got[k], w) {
			t.Errorf("%s artifacts = %v, want %v", k, got[k], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("artifact kinds %v", got)
	}
	// Clients pick the package by OS, architecture and codename (TASK-0114
	// Platform) and resolve the URL below releases/<version>/.
	// Both packages share kind and platform: each client selects its own
	// by package (TASK-0119 run 11).
	for _, d := range []string{"noble", "trixie"} {
		for _, pkg := range []string{release.PackagePanel, release.PackageDaemon} {
			a, ok := m.FindPackage(pkg, "linux", "arm64", d)
			if !ok || a.URL != a.Name || a.Name != pkg+"_1.2.0_"+d+"_arm64.deb" {
				t.Fatalf("FindPackage %s %s arm64 = %+v %v", pkg, d, a, ok)
			}
		}
	}
	mData, err := os.ReadFile(filepath.Join(releaseDir(out, "1.2.0"), "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	iData, err := os.ReadFile(indexPath(out, "stable"))
	if err != nil {
		t.Fatal(err)
	}
	idx, err := release.ParseChannelIndex(iData)
	if err != nil {
		t.Fatal(err)
	}
	e, ok := idx.Lookup("1.2.0")
	if !ok || idx.Latest != "1.2.0" || e.ManifestSHA256 != sha256Hex(mData) || idx.ExpiresAt.Sub(idx.IssuedAt) != 30*24*time.Hour {
		t.Fatalf("index %+v", idx)
	}
	// D31: no APT repository files anywhere in the output.
	_ = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch strings.ToLower(d.Name()) {
		case "packages", "packages.gz", "packages.xz", "release", "inrelease", "release.gpg":
			t.Errorf("APT repository file %s", p)
		}
		if strings.HasSuffix(d.Name(), ".gpg") || strings.HasSuffix(d.Name(), ".asc") {
			t.Errorf("OpenPGP file %s", p)
		}
		return nil
	})
}

// D31: the signed tarball of the binaries holds halvo, halvod and the
// license, reproducibly (fixed order, owner and time).
// AC: SPEC-0012 AC-03
func TestBinaryTarball(t *testing.T) {
	parallelFixtureTest(t)
	src := newFixture(t, fixtureOptions{})
	out := buildFixtureRelease(t, src, "1.2.0", []string{"amd64"}, "", nil)
	data, err := os.ReadFile(filepath.Join(releaseDir(out, "1.2.0"), tarballName("1.2.0", "amd64")))
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if !gz.ModTime.IsZero() || gz.Name != "" {
		t.Fatalf("gzip header carries a time or name: %+v", gz.Header)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		if h.Uid != 0 || h.Gid != 0 || h.Uname != "" {
			t.Errorf("%s owner %d:%d %q", h.Name, h.Uid, h.Gid, h.Uname)
		}
		if h.Typeflag == tar.TypeReg && strings.HasPrefix(filepath.Base(h.Name), "halvo") && h.Mode != 0o755 {
			t.Errorf("%s mode %o", h.Name, h.Mode)
		}
	}
	root := "halvo_1.2.0_linux_amd64/"
	if !slices.Equal(names, []string{root, root + "LICENSE", root + "halvo", root + "halvod"}) {
		t.Fatalf("tarball entries %v", names)
	}
	f, err := os.Open(filepath.Join(releaseDir(out, "1.2.0"), tarballName("1.2.0", "amd64")))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	bin, err := readTarGzFile(f, "halvod", maxMemberBytes)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := readBinaryFacts(bytes.NewReader(bin))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkReleaseBuild(facts, "linux", "amd64", ""); err != nil {
		t.Fatal(err)
	}
}

// D5: the SBOM of a tarball is SPDX 2.3 JSON describing both binaries with
// their SHA-256 and the Go toolchain.
func TestSBOM(t *testing.T) {
	parallelFixtureTest(t)
	src := newFixture(t, fixtureOptions{})
	out := buildFixtureRelease(t, src, "1.2.0", []string{"amd64"}, "", nil)
	rel := releaseDir(out, "1.2.0")
	data, err := os.ReadFile(filepath.Join(rel, sbomName("1.2.0", "amd64"))) //nolint:gosec // release tool and test files
	if err != nil {
		t.Fatal(err)
	}
	var doc spdxDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.SPDXVersion != "SPDX-2.3" || doc.DataLicense != "CC0-1.0" || !strings.HasPrefix(doc.DocumentNamespace, "https://") {
		t.Fatalf("header %+v", doc)
	}
	f, err := os.Open(filepath.Join(rel, tarballName("1.2.0", "amd64"))) //nolint:gosec // release tool and test files
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	copies, err := binaryCopies(f.Name(), release.Artifact{Name: tarballName("1.2.0", "amd64"), Kind: release.KindBinary, Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	described := map[string]string{}
	hasGo := false
	for _, p := range doc.Packages {
		if len(p.Checksums) == 1 {
			described[p.Name] = p.Checksums[0].ChecksumValue
		}
		if p.Name == "go" {
			hasGo = true
		}
	}
	for _, c := range commands {
		if described[c] != copies[c].SHA256 {
			t.Errorf("SBOM %s sha256 %q, binary %q", c, described[c], copies[c].SHA256)
		}
	}
	if !hasGo {
		t.Error("SBOM lacks the Go toolchain")
	}
}

// D2: a pre-release goes to beta; a new index keeps the releases of the
// previous index of its channel; a version older than the previous latest
// is refused, as is a previous index of another channel.
func TestChannelIndex(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	sha := strings.Repeat("a", 64)
	prev := filepath.Join(dir, "prev.json")
	if err := writeIndex(prev, "beta", "1.0.0-beta.1", sha, "", now.Add(-time.Hour), time.Hour*24); err != nil {
		t.Fatal(err)
	}
	if channelOf("1.1.0-beta.1") != "beta" || channelOf("1.1.0") != "stable" {
		t.Fatal("channelOf")
	}
	next := filepath.Join(dir, "next.json")
	if err := writeIndex(next, "beta", "1.1.0-beta.1", strings.Repeat("b", 64), prev, now, 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(next) //nolint:gosec // release tool and test files
	idx, err := release.ParseChannelIndex(data)
	if err != nil {
		t.Fatal(err)
	}
	if idx.Latest != "1.1.0-beta.1" || len(idx.Releases) != 2 || idx.Releases[0].Version != "1.0.0-beta.1" {
		t.Fatalf("index %+v", idx)
	}
	mustContain(t, writeIndex(filepath.Join(dir, "x.json"), "beta", "0.9.0-beta.1", sha, next, now.Add(time.Hour), time.Hour), "older than")
	mustContain(t, writeIndex(filepath.Join(dir, "x.json"), "stable", "2.0.0", sha, next, now.Add(time.Hour), time.Hour), "channel")
	mustContain(t, writeIndex(filepath.Join(dir, "x.json"), "beta", "2.0.0-beta.1", sha, next, now, time.Hour), "not older than now")
	mustContain(t, writeIndex(filepath.Join(dir, "x.json"), "stable", "2.0.0", sha, "", now, 31*24*time.Hour), "validity")
}

// D1 and the TASK-0111 forward note: release versions are SemVer without a
// leading v or build metadata; assemble refuses unknown files and files of
// another version.
func TestReleaseVersionAndAssembleRefusals(t *testing.T) {
	parallelFixtureTest(t)
	for _, v := range []string{"", "v1.0.0", "1.0.0+build", "1.0", "01.0.0"} {
		if checkReleaseVersion(v) == nil {
			t.Errorf("version %q accepted", v)
		}
	}
	src := newFixture(t, fixtureOptions{})
	out := buildFixtureRelease(t, src, "1.2.0", []string{"amd64"}, "", nil)
	rel := releaseDir(out, "1.2.0")
	o := assembleOptions{Dir: out, Version: "1.2.0", Src: src, Epoch: time.Unix(1, 0), Validity: time.Hour, Now: time.Now}
	writeFile(t, filepath.Join(rel, "halvo_1.1.0_linux_amd64.tar.gz"), "old")
	mustContain(t, func() error { _, err := assemble(o, io.Discard); return err }(), "version 1.1.0")
	_ = os.Remove(filepath.Join(rel, "halvo_1.1.0_linux_amd64.tar.gz"))
	writeFile(t, filepath.Join(rel, "Packages"), "apt")
	mustContain(t, func() error { _, err := assemble(o, io.Discard); return err }(), "not a release artifact")
}

// Review F6: the previous index is carried forward only with a valid
// signature by the release keys.
func TestCheckPreviousIndex(t *testing.T) {
	t.Parallel()
	key, other := releasetest.NewKey(t), releasetest.NewKey(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "prev.json")
	if err := writeIndex(p, "stable", "1.0.0", strings.Repeat("a", 64), "", time.Now().Add(-40*24*time.Hour), time.Hour); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p) //nolint:gosec // test file
	writeFile(t, p+".sigs", string(key.Sign(data)))
	if err := checkPreviousIndex(p, p+".sigs", []release.PublicKey{key.PublicKey()}); err != nil {
		t.Fatalf("expired but signed previous index refused: %v", err)
	}
	if err := checkPreviousIndex(p, p+".sigs", []release.PublicKey{other.PublicKey()}); err == nil {
		t.Fatal("previous index of another key accepted")
	}
	writeFile(t, p, strings.Replace(string(data), "1.0.0", "1.0.1", 1))
	if err := checkPreviousIndex(p, p+".sigs", []release.PublicKey{key.PublicKey()}); err == nil {
		t.Fatal("tampered previous index accepted")
	}
	if err := checkPreviousIndex(p, filepath.Join(dir, "missing.sigs"), []release.PublicKey{key.PublicKey()}); err == nil {
		t.Fatal("unsigned previous index accepted")
	}
}
