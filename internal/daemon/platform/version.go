package platform

import (
	"encoding/json"
	"fmt"
	"io"
	goruntime "runtime"
	"strings"

	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/version"
)

// VersionInfo is `halvod version --json` (SPEC-0012 D32, D45(2)): the
// built-in release key IDs let release:sign and release:verify refuse a
// binary with test or foreign keys. The fields match `halvo version --json`
// plus the binary name.
type VersionInfo struct {
	Product         string   `json:"product"`
	Binary          string   `json:"binary"`
	Version         string   `json:"version"`
	Commit          string   `json:"commit"`
	Built           string   `json:"built"`
	ContractVersion string   `json:"contract_version"`
	ReleaseKeyIDs   []string `json:"release_key_ids"`
	TestKeys        bool     `json:"test_keys"`
	OS              string   `json:"os"`
	Arch            string   `json:"arch"`
}

// CurrentVersion is this binary's VersionInfo; the version carries no
// leading v.
func CurrentVersion() VersionInfo {
	out := VersionInfo{Product: release.Product, Binary: "halvod", Version: strings.TrimPrefix(version.Version, "v"), Commit: version.Commit, Built: version.Date,
		ContractVersion: enroll.ContractVersion, ReleaseKeyIDs: []string{}, TestKeys: release.TestKeyBuild(), OS: goruntime.GOOS, Arch: goruntime.GOARCH}
	for _, id := range release.BuiltinKeyIDs() {
		if id != "" {
			out.ReleaseKeyIDs = append(out.ReleaseKeyIDs, id)
		}
	}
	return out
}

// PrintVersion is `halvod version [--json]`.
func PrintVersion(w io.Writer, asJSON bool) error {
	if !asJSON {
		_, err := fmt.Fprintln(w, version.String("halvod"))
		return err
	}
	return json.NewEncoder(w).Encode(CurrentVersion())
}
