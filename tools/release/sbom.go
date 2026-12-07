package main

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// spdxDocument is the subset of SPDX 2.3 (JSON) the release SBOMs use. The
// SBOM of a binary tarball lists both binaries and every Go module linked
// into them, read from the binaries' embedded build information; it is
// reproducible like the binaries (D5). The panel image's SBOM, which also
// covers its Debian files, comes from syft in release.yml.
type spdxDocument struct {
	SPDXVersion       string             `json:"spdxVersion"`
	DataLicense       string             `json:"dataLicense"`
	SPDXID            string             `json:"SPDXID"`
	Name              string             `json:"name"`
	DocumentNamespace string             `json:"documentNamespace"`
	CreationInfo      spdxCreationInfo   `json:"creationInfo"`
	Packages          []spdxPackage      `json:"packages"`
	Relationships     []spdxRelationship `json:"relationships"`
}

type spdxCreationInfo struct {
	Created  string   `json:"created"`
	Creators []string `json:"creators"`
}

type spdxPackage struct {
	Name             string         `json:"name"`
	SPDXID           string         `json:"SPDXID"`
	VersionInfo      string         `json:"versionInfo,omitempty"`
	DownloadLocation string         `json:"downloadLocation"`
	FilesAnalyzed    bool           `json:"filesAnalyzed"`
	LicenseConcluded string         `json:"licenseConcluded"`
	LicenseDeclared  string         `json:"licenseDeclared"`
	CopyrightText    string         `json:"copyrightText"`
	Checksums        []spdxChecksum `json:"checksums,omitempty"`
	ExternalRefs     []spdxRef      `json:"externalRefs,omitempty"`
}

type spdxChecksum struct {
	Algorithm     string `json:"algorithm"`
	ChecksumValue string `json:"checksumValue"`
}

type spdxRef struct {
	ReferenceCategory string `json:"referenceCategory"`
	ReferenceType     string `json:"referenceType"`
	ReferenceLocator  string `json:"referenceLocator"`
}

type spdxRelationship struct {
	SPDXElementID      string `json:"spdxElementId"`
	RelationshipType   string `json:"relationshipType"`
	RelatedSPDXElement string `json:"relatedSpdxElement"`
}

var spdxIDUnsafe = regexp.MustCompile(`[^A-Za-z0-9.-]+`)

// sbomBinary is one binary of a tarball.
type sbomBinary struct {
	Name string
	Data []byte
}

// buildSBOM returns the SPDX document of the binaries of one tarball.
func buildSBOM(docName, version string, epoch time.Time, bins []sbomBinary) ([]byte, error) {
	doc := spdxDocument{
		SPDXVersion: "SPDX-2.3", DataLicense: "CC0-1.0", SPDXID: "SPDXRef-DOCUMENT", Name: docName,
		CreationInfo: spdxCreationInfo{Created: epoch.UTC().Format(time.RFC3339), Creators: []string{"Tool: halvo-tools-release"}},
	}
	var digests []string
	mods := map[string]spdxPackage{}
	for _, b := range bins {
		bi, err := buildinfo.Read(bytes.NewReader(b.Data))
		if err != nil {
			return nil, fmt.Errorf("sbom %s: %w", b.Name, err)
		}
		sum := sha256Hex(b.Data)
		digests = append(digests, sum)
		id := "SPDXRef-Binary-" + b.Name
		doc.Packages = append(doc.Packages, spdxPackage{
			Name: b.Name, SPDXID: id, VersionInfo: version, DownloadLocation: "NOASSERTION",
			LicenseConcluded: debLicense, LicenseDeclared: debLicense, CopyrightText: "NOASSERTION",
			Checksums: []spdxChecksum{{"SHA256", sum}},
		})
		doc.Relationships = append(doc.Relationships, spdxRelationship{"SPDXRef-DOCUMENT", "DESCRIBES", id})
		goID := "SPDXRef-Go-" + spdxIDUnsafe.ReplaceAllString(strings.TrimPrefix(bi.GoVersion, "go"), "-")
		mods[goID] = spdxPackage{
			Name: "go", SPDXID: goID, VersionInfo: bi.GoVersion, DownloadLocation: "https://go.dev/dl/",
			LicenseConcluded: "NOASSERTION", LicenseDeclared: "NOASSERTION", CopyrightText: "NOASSERTION",
			ExternalRefs: []spdxRef{{"PACKAGE-MANAGER", "purl", "pkg:golang/stdlib@" + bi.GoVersion}},
		}
		doc.Relationships = append(doc.Relationships, spdxRelationship{id, "CONTAINS", goID})
		for _, d := range bi.Deps {
			m := d
			if d.Replace != nil {
				m = d.Replace
			}
			mid := "SPDXRef-Module-" + spdxIDUnsafe.ReplaceAllString(m.Path+"-"+m.Version, "-")
			mods[mid] = spdxPackage{
				Name: m.Path, SPDXID: mid, VersionInfo: m.Version, DownloadLocation: "NOASSERTION",
				LicenseConcluded: "NOASSERTION", LicenseDeclared: "NOASSERTION", CopyrightText: "NOASSERTION",
				ExternalRefs: []spdxRef{{"PACKAGE-MANAGER", "purl", "pkg:golang/" + m.Path + "@" + m.Version}},
			}
			doc.Relationships = append(doc.Relationships, spdxRelationship{id, "CONTAINS", mid})
		}
	}
	ids := make([]string, 0, len(mods))
	for id := range mods {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		doc.Packages = append(doc.Packages, mods[id])
	}
	sort.SliceStable(doc.Relationships, func(i, j int) bool {
		a, b := doc.Relationships[i], doc.Relationships[j]
		if a.SPDXElementID != b.SPDXElementID {
			return a.SPDXElementID < b.SPDXElementID
		}
		return a.RelatedSPDXElement < b.RelatedSPDXElement
	})
	// The namespace is unique per content, as SPDX requires, and stable.
	doc.DocumentNamespace = "https://spdx.halvo.invalid/" + docName + "-" + sha256Hex([]byte(strings.Join(digests, ",")))[:16]
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// buildPackagesSBOM returns the SPDX document of the .deb packages of one
// architecture (review F17): each package with its SHA-256, the Go binary
// it carries (whose modules the tarball SBOM lists) and the pinned backup
// executables with their version, license and SHA-256 (SPEC-0006 D14).
func buildPackagesSBOM(docName, version string, epoch time.Time, debs map[string][]byte, binSHA map[string]string, backup []backupFile) ([]byte, error) {
	doc := spdxDocument{
		SPDXVersion: "SPDX-2.3", DataLicense: "CC0-1.0", SPDXID: "SPDXRef-DOCUMENT", Name: docName,
		CreationInfo: spdxCreationInfo{Created: epoch.UTC().Format(time.RFC3339), Creators: []string{"Tool: halvo-tools-release"}},
	}
	names := make([]string, 0, len(debs))
	for n := range debs {
		names = append(names, n)
	}
	sort.Strings(names)
	var digests []string
	for _, n := range names {
		sum := sha256Hex(debs[n])
		digests = append(digests, sum)
		id := "SPDXRef-Package-" + spdxIDUnsafe.ReplaceAllString(n, "-")
		doc.Packages = append(doc.Packages, spdxPackage{
			Name: n, SPDXID: id, VersionInfo: version, DownloadLocation: "NOASSERTION",
			LicenseConcluded: debLicense, LicenseDeclared: debLicense, CopyrightText: "NOASSERTION",
			Checksums:    []spdxChecksum{{"SHA256", sum}},
			ExternalRefs: []spdxRef{{"PACKAGE-MANAGER", "purl", "pkg:deb/halvo/" + n + "@" + version}},
		})
		doc.Relationships = append(doc.Relationships, spdxRelationship{"SPDXRef-DOCUMENT", "DESCRIBES", id})
		binID := "SPDXRef-Binary-" + n
		doc.Packages = append(doc.Packages, spdxPackage{
			Name: n, SPDXID: binID, VersionInfo: version, DownloadLocation: "NOASSERTION",
			LicenseConcluded: debLicense, LicenseDeclared: debLicense, CopyrightText: "NOASSERTION",
			Checksums: []spdxChecksum{{"SHA256", binSHA[n]}},
		})
		doc.Relationships = append(doc.Relationships, spdxRelationship{id, "CONTAINS", binID})
		for _, b := range backup {
			if !slices.Contains(b.Packages, n) {
				continue
			}
			bid := "SPDXRef-Executable-" + spdxIDUnsafe.ReplaceAllString(n+"-"+b.Name, "-")
			doc.Packages = append(doc.Packages, spdxPackage{
				Name: b.Name, SPDXID: bid, VersionInfo: b.Version, DownloadLocation: b.URL,
				LicenseConcluded: b.License, LicenseDeclared: b.License, CopyrightText: "NOASSERTION",
				Checksums: []spdxChecksum{{"SHA256", b.SHA256}},
			})
			doc.Relationships = append(doc.Relationships, spdxRelationship{id, "CONTAINS", bid})
		}
	}
	doc.DocumentNamespace = "https://spdx.halvo.invalid/" + docName + "-" + sha256Hex([]byte(strings.Join(digests, ",")))[:16]
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// backupFile is one pinned backup executable shipped in the packages.
type backupFile struct {
	Name, Version, License, URL, SHA256 string
	Packages                            []string
}
