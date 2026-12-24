package main

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/release"
)

// compareRelease compares a local rebuild (the release directory local)
// with the checked draft manifest m (SPEC-0012 D32): the manifest header,
// the artifact list, and every byte of every tarball, package, SBOM and
// install script. Panel images, which docker build cannot reproduce
// byte for byte, are compared by their config and flattened file system
// (compareImages) when compareImg is set; draftDir holds the draft's image
// archives, each re-hashed against m first. The rebuild has no image SBOMs
// (syft writes them in release.yml): every image must have one, and
// checkImageSBOM compares it with the image, with or without compareImg.
func compareRelease(m *release.Manifest, local, draftDir string, compareImg bool) error {
	data, err := os.ReadFile(filepath.Join(local, "manifest.json")) //nolint:gosec // our own rebuild
	if err != nil {
		return err
	}
	lm, err := release.ParseManifest(data)
	if err != nil {
		return fmt.Errorf("local manifest: %w", err)
	}
	switch {
	case lm.Version != m.Version, lm.Channel != m.Channel, !lm.ReleasedAt.Equal(m.ReleasedAt),
		lm.MinUpgradeFrom != m.MinUpgradeFrom, lm.ContractVersion != m.ContractVersion, lm.Changelog != m.Changelog:
		return errors.New("the draft manifest's header (version, channel, released_at, min_upgrade_from, contract_version or changelog) differs from the local rebuild")
	}
	localArts := map[string]release.Artifact{}
	for _, a := range lm.Artifacts {
		localArts[a.Name] = a
	}
	seen := map[string]bool{}
	var diffs []string
	for _, a := range m.Artifacts {
		seen[a.Name] = true
		l, ok := localArts[a.Name]
		if isImageSBOM(m, a) {
			continue // checked with its image
		}
		if a.Kind == release.KindImage {
			if err := checkImageEntry(m, a); err != nil {
				return err
			}
			if err := checkImageSBOM(m, a, draftDir); err != nil {
				return err
			}
			if !compareImg {
				continue
			}
			if !ok {
				return fmt.Errorf("%s: no local image to compare", a.Name)
			}
			if err := compareImageArtifact(filepath.Join(draftDir, a.Name), a, filepath.Join(local, l.URL)); err != nil {
				return err
			}
			continue
		}
		if !ok {
			return fmt.Errorf("%s is in the draft but not in the local rebuild", a.Name)
		}
		if l != a {
			diffs = append(diffs, fmt.Sprintf("%s (draft %s %d bytes, rebuilt %s %d bytes)", a.Name, a.SHA256, a.Size, l.SHA256, l.Size))
		}
	}
	if len(diffs) > 0 {
		return fmt.Errorf("artifacts differ from the local rebuild: %s", strings.Join(diffs, "; "))
	}
	for name, l := range localArts {
		if !seen[name] && (l.Kind != release.KindImage || compareImg) {
			return fmt.Errorf("%s is in the local rebuild but missing in the draft", name)
		}
	}
	return nil
}

// checkImageEntry checks the manifest entry of an image: size and SHA-256 are
// checked with the file, everything else (architecture, OS, distribution,
// URL) must be what `release assemble` writes for this name, in the draft as
// in the rebuild.
func checkImageEntry(m *release.Manifest, a release.Artifact) error {
	want, err := classify(a.Name, m.Version)
	if err != nil {
		return err
	}
	want.Size, want.SHA256 = a.Size, a.SHA256
	if a != want {
		return fmt.Errorf("%s: the manifest entry differs from the rebuild's: draft %+v, local %+v", a.Name, a, want)
	}
	return nil
}

// compareImageArtifact re-checks the draft image against the manifest and
// compares it with the local image.
func compareImageArtifact(draft string, a release.Artifact, local string) error {
	if err := verifyArtifactFile(draft, a); err != nil {
		return err
	}
	ci, err := readImage(draft, keepSmall)
	if err != nil {
		return fmt.Errorf("%s: %w", a.Name, err)
	}
	lv, err := readImage(local, keepSmall)
	if err != nil {
		return fmt.Errorf("local %s: %w", a.Name, err)
	}
	if err := compareImages(ci, lv); err != nil {
		return fmt.Errorf("%s: %w", a.Name, err)
	}
	return nil
}

// Expected runtime config of the panel image (packaging/image/Dockerfile;
// TestImageDockerfileMatchesExpectation keeps both in step).
var (
	imageEntrypoint = []string{"/usr/bin/halvo"}
	imageCmd        = []string{"serve"}
	imageUser       = "65532:65532"
	imageEnv        = "HALVO_DEPLOYMENT=compose"
)

// checkImageContent is verify's image check without a rebuild: the image
// runs /usr/bin/halvo with the expected config, its halvo is the
// tarball's, Halvo's notice files are the tagged source's, and no file is
// setuid or setgid. (release:sign compared the whole file system with a
// local rebuild before Jonas signed the archive's SHA-256.)
func checkImageContent(p string, a release.Artifact, halvoSHA, src string) error {
	v, err := readImage(p, keepSmall)
	if err != nil {
		return fmt.Errorf("%s: %w", a.Name, err)
	}
	c := v.Config
	if c.Architecture != a.Arch || c.OS != "linux" || !slices.Equal(c.Config.Entrypoint, imageEntrypoint) ||
		!slices.Equal(c.Config.Cmd, imageCmd) || c.Config.User != imageUser || !slices.Contains(c.Config.Env, imageEnv) {
		return fmt.Errorf("%s: unexpected image config %+v", a.Name, c)
	}
	if h, ok := v.Files["/usr/bin/halvo"]; !ok || h.Type != tar.TypeReg || h.SHA256 != halvoSHA {
		return fmt.Errorf("%s: /usr/bin/halvo differs from the tarball's", a.Name)
	}
	for dst, from := range map[string]string{
		"/usr/share/doc/halvo/LICENSE":                 "LICENSE",
		"/usr/share/doc/halvo/packages.txt":            "packaging/image/packages.txt",
		"/usr/share/doc/halvo/third-party-sources.txt": "packaging/image/third-party-sources.txt",
	} {
		sum, _, err := sha256File(filepath.Join(src, from))
		if err != nil {
			return err
		}
		if e, ok := v.Files[dst]; !ok || e.SHA256 != sum {
			return fmt.Errorf("%s: %s differs from %s", a.Name, dst, from)
		}
	}
	for p, e := range v.Files {
		if e.Mode&0o6000 != 0 {
			return fmt.Errorf("%s: %s is setuid or setgid", a.Name, p)
		}
	}
	return nil
}

// fetchBackupBinaries fetches and verifies the pinned backup executables
// of every architecture (SPEC-0006 D14) into dir/linux_<arch>.
func fetchBackupBinaries(ctx context.Context, dir string, arches []string) error {
	for _, a := range arches {
		for _, n := range panelBackupBinaries {
			if err := binaries.Fetch(ctx, n, "linux/"+a, filepath.Join(dir, "linux_"+a)); err != nil {
				return fmt.Errorf("fetch %s linux/%s: %w", n, a, err)
			}
		}
	}
	return nil
}

// releaseShape returns the architectures, codenames and whether m has
// images, as the build options to repeat it.
func releaseShape(m *release.Manifest) (arches, distros []string, images bool) {
	for _, a := range m.Artifacts {
		switch a.Kind {
		case release.KindBinary:
			if !slices.Contains(arches, a.Arch) {
				arches = append(arches, a.Arch)
			}
		case release.KindDeb:
			if !slices.Contains(distros, a.Distro) {
				distros = append(distros, a.Distro)
			}
		case release.KindImage:
			images = true
		}
	}
	slices.Sort(arches)
	slices.Sort(distros)
	return arches, distros, images
}

// unlistedFiles returns the files of a release directory that the
// manifest does not list (signatures and cosign bundles excepted).
func unlistedFiles(rel string, m *release.Manifest) ([]string, error) {
	ents, err := os.ReadDir(rel)
	if err != nil {
		return nil, err
	}
	listed := map[string]bool{"manifest.json": true, "manifest.json.sigs": true}
	for _, a := range m.Artifacts {
		listed[a.URL] = true
		if a.Kind == release.KindScript {
			listed[a.URL+".sigs"] = true
			listed[a.URL+".minisig"] = true
		}
	}
	var out []string
	for _, e := range ents {
		n := e.Name()
		if listed[n] || strings.HasSuffix(n, ".sigstore.json") {
			continue
		}
		out = append(out, n)
	}
	return out, nil
}
