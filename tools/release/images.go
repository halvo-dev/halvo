package main

import (
	"io/fs"
	"path/filepath"
	"strings"
)

// imageSpec describes one container image of a release. Every step (build,
// manifest, SBOM, comparison, verification) works from it, so all images go
// the same way.
type imageSpec struct {
	// Name is the prefix of the archive and its SBOM and the name of the
	// local tag, <Name>:<version>-<arch>.
	Name  string
	Title string // in messages
	// Dir holds the Dockerfile and its notice files, below the source.
	Dir string
	// Binary is the command of this release the image runs, as
	// /usr/bin/<Binary>.
	Binary string
	// Backup are the pinned backup executables in the image, in
	// /usr/lib/halvo/.
	Backup []string
	// Notices are the files of Dir in /usr/share/doc/<Binary>/, next to
	// LICENSE. packages.txt lists the Debian packages of copied files.
	Notices []string
	// The runtime config of the Dockerfile (TestImageDockerfileMatchesExpectation
	// keeps both in step).
	Cmd  []string
	User string
	Env  string
}

var (
	panelImage = imageSpec{
		Name: "halvo-panel", Title: "panel image", Dir: "packaging/image", Binary: "halvo",
		Notices: []string{"packages.txt", "third-party-sources.txt"},
		Cmd:     []string{"serve"}, User: "65532:65532", Env: "HALVO_DEPLOYMENT=compose",
	}
	// SPEC-0017 D14.
	daemonImage = imageSpec{
		Name: "halvod", Title: "daemon image", Dir: "packaging/image-halvod", Binary: "halvod",
		Backup:  daemonBackupBinaries,
		Notices: []string{"packages.txt", "third-party-sources.txt", "restic-license.txt"},
		Cmd:     []string{"run"}, User: "0:0", Env: "HALVOD_DEPLOYMENT=image",
	}
	releaseImages = []imageSpec{panelImage, daemonImage}
)

func (s imageSpec) archiveName(v, arch string) string {
	return s.Name + "_" + v + "_linux_" + arch + ".tar"
}
func (s imageSpec) sbomName(v, arch string) string {
	return s.Name + "_" + v + "_linux_" + arch + ".spdx.json"
}

func (s imageSpec) binaryPath() string         { return "/usr/bin/" + s.Binary }
func (s imageSpec) docPath(name string) string { return "/usr/share/doc/" + s.Binary + "/" + name }

// goBinaries are the paths of the Go programs in the image.
func (s imageSpec) goBinaries() []string {
	out := []string{s.binaryPath()}
	for _, n := range s.Backup {
		out = append(out, "/usr/lib/halvo/"+n)
	}
	return out
}

// imageFile is a file the image gets unchanged from the source or the build:
// Src is its source, Dst its path in the image. In the build context it has
// the base name of Src.
type imageFile struct {
	Src, Dst string
	Mode     fs.FileMode
}

// files returns the files of the image for one architecture: its binary from
// bins, its backup executables from backupDir ("" leaves them out, for tests
// only: the Dockerfile needs them), the rest from src.
func (s imageSpec) files(src, bins, backupDir string) []imageFile {
	out := []imageFile{
		{filepath.Join(bins, s.Binary), s.binaryPath(), 0o755},
		{filepath.Join(src, "LICENSE"), s.docPath("LICENSE"), 0o644},
	}
	if backupDir != "" {
		for _, n := range s.Backup {
			out = append(out, imageFile{filepath.Join(backupDir, n), "/usr/lib/halvo/" + n, 0o755})
		}
	}
	for _, n := range s.Notices {
		out = append(out, imageFile{filepath.Join(src, filepath.FromSlash(s.Dir), n), s.docPath(n), 0o644})
	}
	return out
}

// imageByName returns the image whose archive or SBOM has the given file name.
func imageByName(file string) (imageSpec, bool) {
	name, _, _ := strings.Cut(file, "_")
	for _, s := range releaseImages {
		if s.Name == name {
			return s, true
		}
	}
	return imageSpec{}, false
}
