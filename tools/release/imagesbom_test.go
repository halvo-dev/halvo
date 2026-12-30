package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
)

// fixtureImage is buildImage without Docker: an archive with a layer of
// distroless package data and a layer with the image's own files. As
// with docker build, two builds hold the same files in different archives:
// compressed selects compressed gzip layers instead of stored ones. An image
// built without backup executables gets those of fakeBackupBinaries, because
// the SBOM check reads them.
func fixtureImage(t *testing.T, compressed bool) imageBuilder {
	return func(_ context.Context, o buildOptions, img imageSpec, files []imageFile, arch, dst string) error {
		t.Helper()
		read := func(p string) string {
			data, err := os.ReadFile(p) //nolint:gosec // test file
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
		entries := []tarFile{
			{Name: "./var/lib/dpkg/status.d/base-files", Mode: 0o644, Body: "Package: base-files\nVersion: 13.8+deb13u7\nArchitecture: " + arch + "\nDescription: base\n Version: 0\n"},
			{Name: "./var/lib/dpkg/status.d/base-files.md5sums", Mode: 0o644, Body: "776b0aac9b17d49a0ac879da9801f51b  usr/lib/os-release\n"},
			{Name: "./var/lib/dpkg/status.d/netbase", Mode: 0o644, Body: "Package: netbase\nVersion: 6.5\nArchitecture: all\n"},
		}
		if img.Name == daemonImage.Name {
			for _, p := range debianPackages(t) {
				source := ""
				if p.Source != (sourceID{p.Name, p.Version}) {
					source = "Source: " + p.Source.Name + "\n"
					if p.Source.Version != p.Version {
						source = "Source: " + p.Source.Name + " (" + p.Source.Version + ")\n"
					}
				}
				entries = append(entries, tarFile{Name: "./var/lib/dpkg/status.d/" + p.Name, Mode: 0o644, Body: "Package: " + p.Name + "\n" + source + "Version: " + p.Version + "\n"})
			}
		}
		base := layerTar(t, entries...)
		var top []tarFile
		for _, f := range files {
			top = append(top, tarFile{Name: f.Dst[1:], Mode: int64(f.Mode), Body: read(f.Src)})
		}
		for _, p := range img.goBinaries() {
			if !slices.ContainsFunc(files, func(f imageFile) bool { return f.Dst == p }) {
				top = append(top, tarFile{Name: p[1:], Mode: 0o755, Body: fixtureRestic(t, arch)})
			}
		}
		topLayer := layerTar(t, top...)
		change := &archiveChanges{Image: &img, Version: o.Version}
		if !compressed {
			change.Blob = func(i int, _ []byte) []byte { return gzipLevel([][]byte{base, topLayer}[i], gzip.NoCompression) }
		}
		return os.WriteFile(dst, []byte(read(imageArchive(t, fixtureImageConfig(t, img, arch), [][]byte{base, topLayer}, change))), 0o600)
	}
}

// fixtureImageConfig is the image config of img's Dockerfile.
func fixtureImageConfig(t *testing.T, img imageSpec, arch string) string {
	t.Helper()
	return string(marshal(t, object{"architecture": arch, "os": "linux", "config": object{
		"User": img.User, "Env": []string{img.Env}, "Entrypoint": []string{img.binaryPath()}, "Cmd": img.Cmd,
	}}))
}

// sbomPackage is one package of a syft SBOM.
type sbomPackage struct{ Name, Version, PURL string }

// fixtureImagePackages is what syft lists for fixtureImage: the dpkg
// entries, the modules of the Go programs and the copied Debian files it
// recognizes (packages.txt of the image).
func fixtureImagePackages(t *testing.T, img imageSpec, arch string) []sbomPackage {
	t.Helper()
	goVersion := runtime.Version()
	pkgs := []sbomPackage{
		{"base-files", "13.8+deb13u7", "pkg:deb/debian/base-files@13.8%2Bdeb13u7?arch=" + arch + "&distro=debian-13.7"},
		{"netbase", "6.5", "pkg:deb/debian/netbase@6.5?arch=all&distro=debian-13.7"},
		{"github.com/halvo/halvo", "UNKNOWN", "pkg:golang/github.com/halvo/halvo"},
		{"stdlib", goVersion, "pkg:golang/stdlib@" + strings.TrimPrefix(goVersion, "go")},
	}
	if img.Name == daemonImage.Name {
		for _, p := range debianPackages(t) {
			pkgs = append(pkgs, sbomPackage{p.Name, p.Version, "pkg:deb/debian/" + p.Name + "@" + url.PathEscape(p.Version)})
		}
		return append(pkgs,
			sbomPackage{"github.com/restic/restic", "UNKNOWN", "pkg:golang/github.com/restic/restic"},
			sbomPackage{"util-linux", "2.41.5-0+deb13u1", "pkg:deb/Debian/util-linux@2.41.5-0%2Bdeb13u1?distro=Debian"})
	}
	return append(pkgs,
		sbomPackage{"krb5", "1.21.3", "pkg:generic/krb5@1.21.3"},
		sbomPackage{"libzstd", "1.5.7+dfsg-1", "pkg:deb/Debian/libzstd@1.5.7%2Bdfsg-1?distro=Debian"})
}

// syftDocument has the shape of syft's spdx-json for a docker-archive,
// including members the check does not read.
func syftDocument(name, digest string, pkgs []sbomPackage) map[string]any {
	root := "SPDXRef-DocumentRoot-Image-" + name
	list := []any{}
	for i, p := range pkgs {
		list = append(list, map[string]any{
			"name": p.Name, "SPDXID": fmt.Sprintf("SPDXRef-Package-%d", i), "versionInfo": p.Version,
			"supplier": "NOASSERTION", "downloadLocation": "NOASSERTION", "filesAnalyzed": false,
			"externalRefs": []any{
				map[string]any{"referenceCategory": "SECURITY", "referenceType": "cpe23Type", "referenceLocator": "cpe:2.3:a:x:x:*:*:*:*:*:*:*:*"},
				map[string]any{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": p.PURL},
			},
		})
	}
	list = append(list, map[string]any{
		"name": name, "SPDXID": root, "versionInfo": "sha256:" + digest, "primaryPackagePurpose": "CONTAINER",
		"checksums":    []any{map[string]any{"algorithm": "SHA256", "checksumValue": digest}},
		"externalRefs": []any{map[string]any{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": "pkg:oci/" + url.PathEscape(name) + "@sha256%3A" + digest + "?arch=amd64"}},
	})
	return map[string]any{
		"spdxVersion": "SPDX-2.3", "dataLicense": "CC0-1.0", "SPDXID": "SPDXRef-DOCUMENT", "name": name,
		// Random and time-dependent, so no rebuild can repeat the file.
		"documentNamespace": fmt.Sprintf("https://anchore.com/syft/image/%s-%d", name, time.Now().UnixNano()),
		"creationInfo":      map[string]any{"licenseListVersion": "3.29", "creators": []any{"Tool: syft-1.57.0"}, "created": time.Now().UTC().Format(time.RFC3339)},
		"packages":          list,
		"files":             []any{map[string]any{"fileName": "usr/bin/halvo", "SPDXID": "SPDXRef-File-1"}},
		"relationships": []any{
			map[string]any{"spdxElementId": root, "relationshipType": "CONTAINS", "relatedSpdxElement": "SPDXRef-Package-0"},
			map[string]any{"spdxElementId": "SPDXRef-DOCUMENT", "relationshipType": "DESCRIBES", "relatedSpdxElement": root},
		},
	}
}

func writeSyftDocument(t *testing.T, p, digest string, pkgs []sbomPackage) {
	t.Helper()
	data, err := json.Marshal(syftDocument("dist/releases/x/"+strings.TrimSuffix(filepath.Base(p), ".spdx.json")+".tar", digest, pkgs))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, string(data))
}

// writeFixtureImageSBOMs writes the SBOMs syft would write for the images of
// arch in the release directory rel.
func writeFixtureImageSBOMs(t *testing.T, rel, version, arch string) {
	t.Helper()
	for _, img := range releaseImages {
		writeSyftDocument(t, filepath.Join(rel, img.sbomName(version, arch)), imageSBOMDigest(t, rel, img, version, arch), fixtureImagePackages(t, img, arch))
	}
}

func imageSBOMDigest(t *testing.T, rel string, img imageSpec, version, arch string) string {
	t.Helper()
	v, err := readImage(filepath.Join(rel, img.archiveName(version, arch)), keepSmall)
	if err != nil {
		t.Fatal(err)
	}
	return v.SyftDigest
}

// reassemble writes the manifest and index of a changed release directory,
// as release.yml's assemble job would.
func reassemble(t *testing.T, src, out, version string) {
	t.Helper()
	epoch, err := parseEpochValue(t.Context(), src, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := assemble(assembleOptions{Dir: out, Version: version, Src: src, Epoch: epoch, Validity: release.MaxIndexValidity, Now: time.Now}, io.Discard); err != nil {
		t.Fatal(err)
	}
}

// The digest syft names an image by, checked against syft itself: the
// constants are the CONTAINER checksums syft v1.57.0 wrote for exactly these
// archives.
func TestSyftDigest(t *testing.T) {
	t.Parallel()
	for padding, want := range map[int]string{
		0:       "4189aaef9c95f64ff635fcfc5372d2159943a17f7d613aa18d512cf679189940",
		9 << 10: "c41c2d646e96e0f093ee14247861a9138a833eacaf46645e4754f41e64217a0f",
	} {
		v, err := readImage(syftReferenceArchive(t, padding), keepSmall)
		if err != nil {
			t.Fatal(err)
		}
		if v.SyftDigest != want {
			t.Errorf("padding %d: digest %s, syft wrote %s", padding, v.SyftDigest, want)
		}
	}
}

// syftReferenceArchive is a deterministic two-layer archive; the first layer
// has padding extra zero bytes after its end.
func syftReferenceArchive(t *testing.T, padding int) string {
	t.Helper()
	layers := [][]byte{
		layerTar(t, tarFile{Name: "var/lib/dpkg/status.d/netbase", Mode: 0o644, Body: "Package: netbase\nVersion: 6.5\nArchitecture: all\n"}),
		layerTar(t, tarFile{Name: "etc/x", Mode: 0o644, Body: "x"}),
	}
	layers[0] = append(layers[0], make([]byte, padding)...)
	config := `{"architecture":"amd64","os":"linux","config":{},"rootfs":{"type":"layers","diff_ids":["sha256:` + sha256Hex(layers[0]) + `","sha256:` + sha256Hex(layers[1]) + `"]}}`
	// Stored, so the blobs do not depend on Go's compression.
	return imageArchive(t, config, layers, &archiveChanges{Blob: func(i int, _ []byte) []byte { return gzipLevel(layers[i], gzip.NoCompression) }})
}

// The check follows syft's way to name an image and to find packages, so a
// new syft version needs a look at this check before a tag: compare its SBOM
// of a release candidate with checkImageSBOM, then change syftVersion.
func TestImageSBOMSyftVersion(t *testing.T) {
	t.Parallel()
	for _, w := range []string{"release.yml", "release-candidate.yml"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, ".github", "workflows", w)) //nolint:gosec // repository file
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "\n  SYFT_VERSION: "+syftVersion+"\n") {
			t.Errorf("%s does not use syft %s, which checkImageSBOM follows", w, syftVersion)
		}
	}
}

// A draft of release.yml carries image SBOMs no rebuild can repeat. Both
// comparisons accept the right one and refuse every other.
func TestCompareReleaseImageSBOM(t *testing.T) {
	parallelFixtureTest(t)
	const version = "2.0.0"
	src, draft, _, _ := cachedFixtureRelease(t, version, fixtureOptions{Scripts: true}, false)
	// The local rebuild: the same files without SBOMs of the images.
	local := copyFixtureDir(t, draft)
	name, image := panelImage.sbomName(version, "amd64"), panelImage.archiveName(version, "amd64")
	for _, arch := range []string{"amd64", "arm64"} {
		for _, img := range releaseImages {
			if err := os.Remove(filepath.Join(releaseDir(local, version), img.sbomName(version, arch))); err != nil {
				t.Fatal(err)
			}
		}
	}
	reassemble(t, src, local, version)

	imagePackages := func(img imageSpec, change func([]sbomPackage) []sbomPackage) func(*testing.T, string) {
		return func(t *testing.T, rel string) {
			writeSyftDocument(t, filepath.Join(rel, img.sbomName(version, "amd64")), imageSBOMDigest(t, rel, img, version, "amd64"), change(fixtureImagePackages(t, img, "amd64")))
		}
	}
	packages := func(change func([]sbomPackage) []sbomPackage) func(*testing.T, string) {
		return imagePackages(panelImage, change)
	}
	without := func(pkg string) func(*testing.T, string) {
		return packages(func(l []sbomPackage) []sbomPackage {
			return slices.DeleteFunc(l, func(p sbomPackage) bool { return p.Name == pkg })
		})
	}
	document := func(change func(map[string]any)) func(*testing.T, string) {
		return func(t *testing.T, rel string) {
			var doc map[string]any
			data, err := os.ReadFile(filepath.Join(rel, name)) //nolint:gosec // test file
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}
			change(doc)
			if data, err = json.Marshal(doc); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(rel, name), string(data))
		}
	}
	text := func(change func(string) string) func(*testing.T, string) {
		return func(t *testing.T, rel string) {
			data, err := os.ReadFile(filepath.Join(rel, name)) //nolint:gosec // test file
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(rel, name), change(string(data)))
		}
	}
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, rel string)
		want   []string // nil: accepted
	}{
		{"as syft writes it", func(*testing.T, string) {}, nil},
		{"SBOM of the other architecture", func(t *testing.T, rel string) {
			data, err := os.ReadFile(filepath.Join(rel, panelImage.sbomName(version, "arm64"))) //nolint:gosec // test file
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(rel, name), string(data))
		}, []string{name, "describes image sha256:", image}},
		{"SBOM of another image with the same packages", func(t *testing.T, rel string) {
			writeSyftDocument(t, filepath.Join(rel, name), strings.Repeat("ab", 32), fixtureImagePackages(t, panelImage, "amd64"))
		}, []string{name, "describes image sha256:" + strings.Repeat("ab", 32)}},
		{"no SBOM", func(t *testing.T, rel string) {
			if err := os.Remove(filepath.Join(rel, name)); err != nil {
				t.Fatal(err)
			}
		}, []string{image, "no SBOM " + name}},
		{"missing Debian package", without("base-files"), []string{name, "missing: base-files 13.8+deb13u7"}},
		{"missing copied library", without("krb5"), []string{name, "missing: krb5 1.21.3"}},
		{"missing Go standard library", without("stdlib"), []string{name, "missing: stdlib go"}},
		{"extra package", packages(func(l []sbomPackage) []sbomPackage {
			return append(l, sbomPackage{"openssl", "3.5.7", "pkg:generic/openssl@3.5.7"})
		}), []string{name, "not in the image: openssl 3.5.7"}},
		{"wrong version", packages(func(l []sbomPackage) []sbomPackage {
			l[1].Version, l[1].PURL = "6.4", strings.Replace(l[1].PURL, "6.5", "6.4", 1)
			return l
		}), []string{name, "missing: netbase 6.5", "not in the image: netbase 6.4"}},
		{"wrong version only in the package URL", packages(func(l []sbomPackage) []sbomPackage {
			l[1].PURL = strings.Replace(l[1].PURL, "6.5", "6.4", 1)
			return l
		}), []string{name, "not in the image: netbase 6.5 (pkg:deb/debian/netbase@6.4)"}},
		{"package without a package URL", document(func(d map[string]any) {
			delete(d["packages"].([]any)[1].(map[string]any), "externalRefs")
		}), []string{name, "netbase", "package URL"}},
		{"describes two packages", document(func(d map[string]any) {
			d["relationships"] = append(d["relationships"].([]any), map[string]any{"spdxElementId": "SPDXRef-DOCUMENT", "relationshipType": "DESCRIBES", "relatedSpdxElement": "SPDXRef-Package-0"})
		}), []string{name, "describe exactly one"}},
		{"image package with another version", document(func(d map[string]any) {
			l := d["packages"].([]any)
			l[len(l)-1].(map[string]any)["versionInfo"] = "sha256:" + strings.Repeat("ab", 32)
		}), []string{name, "image package has version"}},
		{"image package URL with another digest", document(func(d map[string]any) {
			l := d["packages"].([]any)
			ref := l[len(l)-1].(map[string]any)["externalRefs"].([]any)[0].(map[string]any)
			ref["referenceLocator"] = "pkg:oci/x@sha256%3A" + strings.Repeat("ab", 32) + "?arch=amd64"
		}), []string{name, "image package has package URL"}},
		{"other SPDX version", document(func(d map[string]any) { d["spdxVersion"] = "SPDX-2.2" }), []string{name, `"SPDX-2.2"`}},
		{"not JSON", text(func(string) string { return "{" }), []string{name, "invalid JSON"}},
		{"trailing data", text(func(s string) string { return s + "{}" }), []string{name, "data after the JSON value"}},
		{"duplicate member", text(func(s string) string { return `{"packages":[],` + s[1:] }), []string{name, "duplicate"}},
		{"oversized", text(func(s string) string { return s + strings.Repeat(" ", maxImageSBOMBytes) }), []string{name, "large"}},
		{"SBOM under another name", func(t *testing.T, rel string) {
			data, err := os.ReadFile(filepath.Join(rel, name)) //nolint:gosec // test file
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(rel, panelImage.sbomName(version, "riscv64")), string(data))
		}, []string{panelImage.sbomName(version, "riscv64"), "not in the local rebuild"}},
		{"SBOM without its image", func(t *testing.T, rel string) {
			if err := os.Remove(filepath.Join(rel, image)); err != nil {
				t.Fatal(err)
			}
		}, []string{name, "not in the local rebuild"}},
		// Task: TASK-0684 AC-01. The daemon image takes the same way.
		{"daemon image without its SBOM", func(t *testing.T, rel string) {
			if err := os.Remove(filepath.Join(rel, daemonImage.sbomName(version, "amd64"))); err != nil {
				t.Fatal(err)
			}
		}, []string{daemonImage.archiveName(version, "amd64"), "no SBOM"}},
		{"daemon SBOM without restic", imagePackages(daemonImage, func(l []sbomPackage) []sbomPackage {
			return slices.DeleteFunc(l, func(p sbomPackage) bool { return p.Name == "github.com/restic/restic" })
		}), []string{daemonImage.sbomName(version, "amd64"), "missing: github.com/restic/restic"}},
		{"daemon SBOM of the panel image", func(t *testing.T, rel string) {
			data, err := os.ReadFile(filepath.Join(rel, name)) //nolint:gosec // test file
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(rel, daemonImage.sbomName(version, "amd64")), string(data))
		}, []string{daemonImage.sbomName(version, "amd64"), "it describes image"}},
		{"daemon SBOM without its image", func(t *testing.T, rel string) {
			if err := os.Remove(filepath.Join(rel, daemonImage.archiveName(version, "amd64"))); err != nil {
				t.Fatal(err)
			}
		}, []string{daemonImage.sbomName(version, "amd64"), "not in the local rebuild"}},
		{"missing tarball SBOM", func(t *testing.T, rel string) {
			if err := os.Remove(filepath.Join(rel, sbomName(version, "amd64"))); err != nil {
				t.Fatal(err)
			}
		}, []string{sbomName(version, "amd64"), "missing in the draft"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := copyFixtureDir(t, draft)
			rel := releaseDir(out, version)
			tc.change(t, rel)
			reassemble(t, src, out, version)
			m := readManifest(t, out, version)
			for _, images := range []bool{true, false} { // rebuild, verify
				err := compareRelease(m, releaseDir(local, version), rel, images)
				if tc.want == nil && err != nil {
					t.Errorf("images %t: %v", images, err)
				}
				for _, w := range tc.want {
					if err == nil || !strings.Contains(err.Error(), w) {
						t.Errorf("images %t: error %v, want it to contain %q", images, err, w)
					}
				}
			}
		})
	}
	// Only size and SHA-256 of an image entry may differ from the rebuild's.
	// (With another architecture, its SBOM has no image and is refused first.)
	for field, change := range map[string]func(*release.Artifact){
		"os":           func(a *release.Artifact) { a.OS = "windows" },
		"distribution": func(a *release.Artifact) { a.Distro = "noble" },
		"url":          func(a *release.Artifact) { a.URL = "x.tar" },
	} {
		m := readManifest(t, draft, version)
		change(&m.Artifacts[slices.IndexFunc(m.Artifacts, func(a release.Artifact) bool { return a.Name == image })])
		for _, images := range []bool{true, false} {
			if err := compareRelease(m, releaseDir(local, version), releaseDir(draft, version), images); err == nil || !strings.Contains(err.Error(), image+": the manifest entry differs") {
				t.Errorf("%s, images %t: error %v", field, images, err)
			}
		}
	}
	// The bytes checked are the manifest's, not whatever the file holds.
	out := copyFixtureDir(t, draft)
	p := filepath.Join(releaseDir(out, version), name)
	data, err := os.ReadFile(p) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, string(data)+" ")
	mustContain(t, compareRelease(readManifest(t, out, version), releaseDir(local, version), releaseDir(out, version), false), name)
}

// The same through the commands: rebuild and verify accept a draft with
// image SBOMs (TestSignWithTestKeys, TestVerifyWithTestKeys) and refuse one
// whose image has none, and one whose index.json leads to another image.
func TestImageRefusedByCommands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, rel, version string)
		want   func(version string) string
	}{
		{"no SBOM", func(t *testing.T, rel, version string) {
			if err := os.Remove(filepath.Join(rel, panelImage.sbomName(version, "arm64"))); err != nil {
				t.Fatal(err)
			}
		}, func(version string) string { return "no SBOM " + panelImage.sbomName(version, "arm64") }},
		{"second image", func(t *testing.T, rel, version string) {
			replaceWithSecondImage(t, version, filepath.Join(rel, panelImage.archiveName(version, "amd64")))
		}, func(version string) string {
			return panelImage.archiveName(version, "amd64") + ": image: manifest.json describes another image than index.json"
		}},
	} {
		t.Run("rebuild/"+tc.name, func(t *testing.T) {
			parallelFixtureTest(t)
			const version = "1.4.0"
			key := newFixtureKey(t)
			src, out, _, _ := cachedFixtureRelease(t, version, fixtureOptions{KeyIDs: []string{key.KeyIDString()}}, false)
			tc.change(t, releaseDir(out, version), version)
			reassemble(t, src, out, version)
			c := signCaseFor(t, version, key, src, draftFrom(t, out, version, identityFor(testRepo, version)))
			mustContain(t, c.rebuild(), tc.want(version))
			assertNoReport(t, c)
		})
		t.Run("verify/"+tc.name, func(t *testing.T) {
			parallelFixtureTest(t)
			const version = "2.0.0"
			c := newVerifyCase(t, version)
			tc.change(t, releaseDir(c.out, version), version)
			reassemble(t, c.opts.Src, c.out, version)
			signLayout(t, c.out, version, c.key)
			mustContain(t, verifyRelease(t.Context(), c.opts), tc.want(version))
		})
	}
}
