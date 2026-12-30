package main

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

const (
	// syftVersion is SYFT_VERSION of release.yml and release-candidate.yml.
	// SyftDigest and imagePackages follow this version (TestImageSBOMSyftVersion).
	syftVersion = "v1.57.0"
	// maxImageSBOMBytes bounds an image SBOM (S-07); syft writes about 800 KB.
	maxImageSBOMBytes = 8 << 20
)

// isImageSBOM reports whether a is the SBOM syft wrote for an image of m:
// exactly the entry `release assemble` creates for
// <image>_<version>_linux_<arch>.spdx.json, next to that image for the same
// architecture.
func isImageSBOM(m *release.Manifest, a release.Artifact) bool {
	img, ok := imageByName(a.Name)
	if !ok {
		return false
	}
	want, err := classify(img.sbomName(m.Version, a.Arch), m.Version)
	if err != nil {
		return false
	}
	want.Size, want.SHA256 = a.Size, a.SHA256
	return a == want && slices.ContainsFunc(m.Artifacts, func(i release.Artifact) bool {
		return i.Kind == release.KindImage && i.Arch == a.Arch && i.Name == img.archiveName(m.Version, a.Arch)
	})
}

// checkImageSBOM checks the SBOM of the image img of m; dir holds both
// files, which are re-hashed against m first. release.yml creates the SBOM
// with syft, whose output (random namespace, creation time) no rebuild can
// repeat, so its content is compared with the image instead:
//
//   - The described CONTAINER package carries the digest syft computes from
//     the archive's config and layers (syftDigest). It binds the SBOM to this
//     archive, so an SBOM of any other image fails, also one with the same
//     packages.
//   - The packages are exactly those of the image (imagePackages). The digest
//     says nothing about them, so this is what a removed, an added and a
//     changed package fail.
//
// This is the smallest set that covers both. The SBOM's file list, licenses,
// CPEs and the qualifiers of the package URLs (architecture, distribution)
// are not checked. The image itself is compared by compareImages and
// checkImageContent.
func checkImageSBOM(m *release.Manifest, img release.Artifact, dir string) error {
	spec, ok := imageByName(img.Name)
	if !ok {
		return fmt.Errorf("%s: not an image of a release", img.Name)
	}
	name := spec.sbomName(m.Version, img.Arch)
	i := slices.IndexFunc(m.Artifacts, func(a release.Artifact) bool { return a.Name == name && isImageSBOM(m, a) })
	if i < 0 {
		return fmt.Errorf("%s: the manifest lists no SBOM %s for this image", img.Name, name)
	}
	data, err := readLimitedFile(filepath.Join(dir, name), maxImageSBOMBytes)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := release.VerifyArtifact(bytes.NewReader(data), m.Artifacts[i]); err != nil {
		return fmt.Errorf("artifact %s: %w", name, err)
	}
	var doc spdxDocument
	if err := strictjson.Unmarshal(data, &doc, strictjson.Limits{MaxBytes: maxImageSBOMBytes, MaxDepth: 8}); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	p := filepath.Join(dir, img.Name)
	if err := verifyArtifactFile(p, img); err != nil {
		return err
	}
	v, err := readImage(p, keepPath(spec.goBinaries()...))
	if err != nil {
		return fmt.Errorf("%s: %w", img.Name, err)
	}
	if err := compareImageSBOM(&doc, v); err != nil {
		return fmt.Errorf("%s does not match %s: %w", name, img.Name, err)
	}
	return nil
}

// compareImageSBOM compares the parsed SBOM with the image.
func compareImageSBOM(doc *spdxDocument, v *imageView) error {
	if doc.SPDXVersion != "SPDX-2.3" {
		return fmt.Errorf("SPDX version %q, want SPDX-2.3", doc.SPDXVersion)
	}
	var described []string
	for _, r := range doc.Relationships {
		if r.SPDXElementID == "SPDXRef-DOCUMENT" && r.RelationshipType == "DESCRIBES" {
			described = append(described, r.RelatedSPDXElement)
		}
	}
	isImage := func(p spdxPackage) bool { return len(described) == 1 && p.SPDXID == described[0] }
	i := slices.IndexFunc(doc.Packages, isImage)
	if i < 0 {
		return fmt.Errorf("the document must describe exactly one package, it describes %q", described)
	}
	if c := doc.Packages[i].Checksums; !slices.Equal(c, []spdxChecksum{{"SHA256", v.SyftDigest}}) {
		got := "without a SHA256"
		if len(c) > 0 {
			got = strings.ToLower(c[0].Algorithm) + ":" + c[0].ChecksumValue
		}
		return fmt.Errorf("it describes image %s, the archive is sha256:%s", got, v.SyftDigest)
	}
	// The same digest once more, where scanners read it.
	if got := doc.Packages[i].VersionInfo; got != "sha256:"+v.SyftDigest {
		return fmt.Errorf("the image package has version %q, the archive is sha256:%s", got, v.SyftDigest)
	}
	purl, err := packageURL(doc.Packages[i])
	if err != nil {
		return err
	}
	if !strings.HasPrefix(purl, "pkg:oci/") || !strings.HasSuffix(purl, "@sha256:"+v.SyftDigest) {
		return fmt.Errorf("the image package has package URL %s, the archive is sha256:%s", purl, v.SyftDigest)
	}
	want, err := imagePackages(v)
	if err != nil {
		return err
	}
	var diffs []string
	got := map[string]bool{}
	for j, p := range doc.Packages {
		if j == i {
			continue
		}
		purl, err := packageURL(p)
		if err != nil {
			return err
		}
		k := packageKey(p.Name, p.VersionInfo, purl)
		if got[k] = true; !want[k] {
			diffs = append(diffs, "not in the image: "+k)
		}
	}
	for k := range want {
		if !got[k] {
			diffs = append(diffs, "missing: "+k)
		}
	}
	if len(diffs) > 0 {
		slices.Sort(diffs)
		return fmt.Errorf("the packages differ:\n  %s", strings.Join(diffs, "\n  "))
	}
	return nil
}

func packageKey(name, version, purl string) string {
	return fmt.Sprintf("%s %s (%s)", name, version, purl)
}

// packageURL returns the package URL of p, which scanners read, unescaped
// and without qualifiers (architecture, distribution).
func packageURL(p spdxPackage) (string, error) {
	var urls []string
	for _, r := range p.ExternalRefs {
		if r.ReferenceType == "purl" {
			urls = append(urls, r.ReferenceLocator)
		}
	}
	if len(urls) != 1 {
		return "", fmt.Errorf("package %s %s has %d package URLs, want one", p.Name, p.VersionInfo, len(urls))
	}
	base, _, _ := strings.Cut(urls[0], "?")
	u, err := url.PathUnescape(base)
	if err != nil {
		return "", fmt.Errorf("package %s %s: package URL: %w", p.Name, p.VersionInfo, err)
	}
	return u, nil
}

// imagePackages returns the packages syft finds in an image, as packageKey,
// each read from the image's own files:
//
//   - the Debian packages with a dpkg entry (var/lib/dpkg/status.d): those of
//     the distroless base and, in the daemon image, those of the copied files;
//   - the main module, the modules and the standard library in the build
//     information of every Go program;
//   - of the Debian files the Dockerfile copies, those syft recognizes by
//     their content, with the source version of the image's packages.txt. The
//     panel image has no other entry of them.
func imagePackages(v *imageView) (map[string]bool, error) {
	out := map[string]bool{}
	add := func(name, version, purl string) { out[packageKey(name, version, purl)] = true }
	for p, e := range v.Files {
		if !isDpkgStatus(p, e) {
			continue
		}
		field := controlFields(e.Data)
		name, version := field["Package"], field["Version"]
		if name == "" || version == "" {
			return nil, fmt.Errorf("image: %s has no package name or version", p)
		}
		add(name, version, "pkg:deb/debian/"+name+"@"+version)
	}
	for _, p := range v.Spec.goBinaries() {
		bi, err := buildinfo.Read(bytes.NewReader(v.Files[p].Data))
		if err != nil {
			return nil, fmt.Errorf("image: %s: %w", p, err)
		}
		// Neither a release build (-buildvcs=false) nor the pinned restic has
		// a main module version.
		add(bi.Main.Path, "UNKNOWN", "pkg:golang/"+bi.Main.Path)
		add("stdlib", bi.GoVersion, "pkg:golang/stdlib@"+strings.TrimPrefix(bi.GoVersion, "go"))
		for _, d := range bi.Deps {
			if d.Replace != nil {
				d = d.Replace
			}
			add(d.Path, d.Version, "pkg:golang/"+d.Path+"@"+d.Version)
		}
	}
	list := v.Spec.docPath("packages.txt")
	if len(v.Files[list].Data) == 0 {
		return nil, errors.New("image: no " + list)
	}
	for line := range strings.Lines(string(v.Files[list].Data)) {
		f := strings.Fields(line) // package, version, source, source version
		if len(f) != 4 {
			return nil, fmt.Errorf("image: %s: malformed line %q", list, line)
		}
		switch source, version := f[2], f[3]; source {
		case "libzstd", "util-linux": // the package note in libzstd.so.1, in nsenter and losetup
			add(source, version, "pkg:deb/Debian/"+source+"@"+version)
		case "krb5": // the upstream version in libkrb5.so.3
			if i := strings.LastIndex(version, "-"); i > 0 {
				version = version[:i]
			}
			add(source, version, "pkg:generic/"+source+"@"+version)
		}
	}
	return out, nil
}

// syftDigest returns the digest syft (stereoscope) names a docker-archive
// image by: the SHA-256 of a Docker manifest it generates from the config
// blob and, for each layer, the digest of the uncompressed and the size of
// the stored blob. The layer digests are those of the layers read, not the
// ones the config claims.
func syftDigest(config []byte, layers []imageLayer) (string, error) {
	type descriptor struct {
		MediaType string `json:"mediaType"`
		Size      int64  `json:"size"`
		Digest    string `json:"digest"`
	}
	man := struct {
		SchemaVersion int          `json:"schemaVersion"`
		MediaType     string       `json:"mediaType"`
		Config        descriptor   `json:"config"`
		Layers        []descriptor `json:"layers"`
	}{
		2, "application/vnd.docker.distribution.manifest.v2+json",
		descriptor{"application/vnd.docker.container.image.v1+json", int64(len(config)), "sha256:" + sha256Hex(config)}, nil,
	}
	for _, l := range layers {
		man.Layers = append(man.Layers, descriptor{"application/vnd.docker.image.rootfs.diff.tar.gzip", l.Size, "sha256:" + l.DiffSHA256})
	}
	data, err := json.Marshal(man)
	if err != nil {
		return "", err
	}
	return sha256Hex(data), nil
}
