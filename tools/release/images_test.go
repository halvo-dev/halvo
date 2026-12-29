package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/release"
)

// The images are built from the files of the release directory: the daemon
// image gets halvod of the tarball and restic of halvod's package, and a
// package with another restic than the pinned one is refused.
// Task: TASK-0684 AC-01
func TestImageInputs(t *testing.T) {
	parallelFixtureTest(t)
	const version = "2.0.0"
	_, out, _, pins := cachedFixtureRelease(t, version, fixtureOptions{Scripts: true}, true)
	rel := releaseDir(out, version)
	unpack := func(t *testing.T, arch string) (bins, backupDir string, err error) {
		return unpackImageInputs(buildOptions{buildSpec: buildSpec{Version: version}, Pins: pins}, rel, arch, t.TempDir())
	}
	for _, arch := range []string{"amd64", "arm64"} {
		bins, backupDir, err := unpack(t, arch)
		if err != nil {
			t.Fatal(err)
		}
		m := readManifest(t, out, version)
		i := slices.IndexFunc(m.Artifacts, func(a release.Artifact) bool { return a.Name == tarballName(version, arch) })
		copies, err := binaryCopies(filepath.Join(rel, tarballName(version, arch)), m.Artifacts[i])
		if err != nil {
			t.Fatal(err)
		}
		for _, img := range releaseImages {
			for _, f := range img.files(repoRoot, bins, backupDir) {
				sum, _, err := sha256File(f.Src)
				if err != nil {
					t.Fatal(err)
				}
				want := ""
				switch f.Dst {
				case img.binaryPath():
					want = copies[img.Binary].SHA256
				case "/usr/lib/halvo/restic":
					want = pins["restic"].Assets["linux/"+arch].SHA256
				default:
					continue
				}
				if sum != want {
					t.Errorf("%s %s: %s is %s, want %s", img.Name, arch, f.Dst, sum, want)
				}
			}
		}
	}
	pins["restic"].Assets["linux/amd64"] = pins["restic"].Assets["linux/arm64"]
	if _, _, err := unpack(t, "amd64"); err == nil || !strings.Contains(err.Error(), "restic: sha256") {
		t.Errorf("a restic outside the lock: error %v", err)
	}
	debs, err := filepath.Glob(filepath.Join(rel, "halvod_*_arm64.deb"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range debs {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := unpack(t, "arm64"); err == nil || !strings.Contains(err.Error(), "no package of halvod") {
		t.Errorf("no package: error %v", err)
	}
}

// The publish gate checks the program, the backup executables, the notices
// and the config of the daemon image like those of the panel image.
// Task: TASK-0684 AC-01
func TestDaemonImageContent(t *testing.T) {
	parallelFixtureTest(t)
	const version = "2.0.0"
	src, out, backup, pins := cachedFixtureRelease(t, version, fixtureOptions{Scripts: true}, true)
	bins, _, err := unpackImageInputs(buildOptions{buildSpec: buildSpec{Version: version}, Pins: pins}, releaseDir(out, version), "amd64", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(backup, "linux_amd64")
	// check builds an image as img describes it, from files, and checks it as
	// the daemon image.
	check := func(t *testing.T, img imageSpec, files []imageFile) error {
		t.Helper()
		img.Name = daemonImage.Name
		p := filepath.Join(t.TempDir(), daemonImage.archiveName(version, "amd64"))
		if err := fixtureImage(t, true)(t.Context(), buildOptions{buildSpec: buildSpec{Src: src, Version: version}}, img, files, "amd64", p); err != nil {
			t.Fatal(err)
		}
		return checkImageContent(p, release.Artifact{Name: filepath.Base(p), Kind: release.KindImage, Arch: "amd64"}, src, bins, backupDir)
	}
	good := daemonImage.files(src, bins, backupDir)
	if err := check(t, daemonImage, good); err != nil {
		t.Fatal(err)
	}
	for _, f := range good {
		t.Run("other "+filepath.Base(f.Dst), func(t *testing.T) {
			files := slices.Clone(good)
			i := slices.Index(files, f)
			files[i].Src = filepath.Join(t.TempDir(), "other")
			writeFile(t, files[i].Src, "other")
			mustContain(t, check(t, daemonImage, files), f.Dst+" differs")
		})
	}
	for name, change := range map[string]func(*imageSpec){
		"without HALVOD_DEPLOYMENT": func(s *imageSpec) { s.Env = "HALVOD_DEPLOYMENT=" },
		"another command":           func(s *imageSpec) { s.Cmd = []string{"doctor"} },
		"another user":              func(s *imageSpec) { s.User = "65532:65532" },
	} {
		t.Run(name, func(t *testing.T) {
			img := daemonImage
			change(&img)
			mustContain(t, check(t, img, good), "unexpected image config")
		})
	}
	t.Run("package without source", func(t *testing.T) {
		mustContain(t, check(t, daemonImage, append(slices.Clone(good), unlistedPackage(t))), "no source package unlisted 1")
	})
}

// unlistedPackage is the dpkg entry of a package whose source the release
// does not have.
func unlistedPackage(t *testing.T) imageFile {
	t.Helper()
	p := filepath.Join(t.TempDir(), "unlisted")
	writeFile(t, p, "Package: unlisted\nVersion: 1\n")
	return imageFile{Src: p, Dst: "/var/lib/dpkg/status.d/unlisted", Mode: 0o644}
}

// The build of a release stops at an image with a Debian package whose source
// is not in the release.
// Task: TASK-0684 AC-01
// Task: TASK-0706 AC-01
func TestBuildImagesNeedsTheSources(t *testing.T) {
	parallelFixtureTest(t)
	const version = "2.0.0"
	src, out, backup, pins := cachedFixtureRelease(t, version, fixtureOptions{Scripts: true}, true)
	o := buildOptions{buildSpec: buildSpec{Src: src, Version: version}, Pins: pins}
	bins, _, err := unpackImageInputs(o, releaseDir(out, version), "amd64", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	with := ""
	o.buildImage = func(ctx context.Context, o buildOptions, img imageSpec, files []imageFile, arch, dst string) error {
		if img.Name == with {
			files = append(files, unlistedPackage(t))
		}
		return fixtureImage(t, true)(ctx, o, img, files, arch, dst)
	}
	build := func() error {
		return buildImages(t.Context(), o, t.TempDir(), bins, filepath.Join(backup, "linux_amd64"), "amd64", io.Discard)
	}
	if err := build(); err != nil {
		t.Fatal(err)
	}
	for _, img := range releaseImages {
		with = img.Name
		mustContain(t, build(), img.Title+": "+sourceLockName+" has no source package unlisted 1")
	}
}

// One image never passes as the other: the name in the archive must be the
// one of its file, and the rebuild compares image by image.
// Task: TASK-0684 AC-01
func TestImagesAreNotInterchangeable(t *testing.T) {
	parallelFixtureTest(t)
	const version = "2.0.0"
	src, out, _, _ := cachedFixtureRelease(t, version, fixtureOptions{Scripts: true}, false)
	local := releaseDir(copyFixtureDir(t, out), version)
	rel := releaseDir(out, version)
	panel, daemon := panelImage.archiveName(version, "amd64"), daemonImage.archiveName(version, "amd64")
	data, err := os.ReadFile(filepath.Join(rel, panel)) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(rel, daemon), string(data))
	_, err = readImage(filepath.Join(rel, daemon), keepSmall)
	mustContain(t, err, "index.json: image name")

	for _, n := range []string{daemon, daemonImage.sbomName(version, "amd64")} {
		if err := os.Remove(filepath.Join(rel, n)); err != nil {
			t.Fatal(err)
		}
	}
	reassemble(t, src, out, version)
	mustContain(t, compareRelease(readManifest(t, out, version), local, rel, true), "missing in the draft")
}

// `release image` needs no backup directory: everything comes from the
// release directory.
func TestRunImageRefusesIncompleteRelease(t *testing.T) {
	t.Parallel()
	err := runImage(t.Context(), []string{"-src", repoRoot, "-dir", t.TempDir(), "-version", "1.0.0", "-commit", strings.Repeat("a", 40), "-epoch", "1", "-arch", "amd64"}, io.Discard)
	mustContain(t, err, tarballName("1.0.0", "amd64"))
}
