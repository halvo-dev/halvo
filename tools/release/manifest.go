package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
)

// writeManifest writes the unsigned manifest.json (D1) and checks it with
// the verifier's own parser, so a manifest the clients would refuse never
// leaves the build. The returned bytes are exactly what gets signed.
func writeManifest(m release.Manifest, p string) ([]byte, error) {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if _, err := release.ParseManifest(data); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // public release layout
		return nil, err
	}
	return data, os.WriteFile(p, data, 0o644) //nolint:gosec // public release file
}

// writeIndex writes the unsigned channel index channels/<channel>.json
// (D2): the new release as latest plus every release of the previous index
// of the same channel, issued now and valid for validity (≤ 30 days).
func writeIndex(p, channel, version, manifestSHA, previous string, now time.Time, validity time.Duration) error {
	if validity <= 0 || validity > release.MaxIndexValidity {
		return fmt.Errorf("index validity must be within (0, %s]", release.MaxIndexValidity)
	}
	issued := now.UTC().Truncate(time.Second)
	idx := release.ChannelIndex{Schema: 1, Channel: channel, Latest: version, IssuedAt: issued, ExpiresAt: issued.Add(validity)}
	if previous != "" {
		data, err := os.ReadFile(previous) //nolint:gosec // operator-given file
		if err != nil {
			return err
		}
		prev, err := release.ParseChannelIndex(data)
		if err != nil {
			return fmt.Errorf("previous index: %w", err)
		}
		if prev.Channel != channel {
			return fmt.Errorf("previous index is for channel %q, not %q", prev.Channel, channel)
		}
		if !issued.After(prev.IssuedAt) {
			return errors.New("previous index is not older than now: check the clock")
		}
		for _, r := range prev.Releases {
			if r.Version != version {
				idx.Releases = append(idx.Releases, r)
			}
		}
	}
	idx.Releases = append(idx.Releases, release.IndexRelease{Version: version, ManifestSHA256: manifestSHA})
	slices.SortFunc(idx.Releases, func(a, b release.IndexRelease) int {
		va, _ := release.ParseVersion(a.Version)
		vb, _ := release.ParseVersion(b.Version)
		return va.Compare(vb)
	})
	if latest, _ := release.ParseVersion(idx.Releases[len(idx.Releases)-1].Version); latest.String() != version {
		return fmt.Errorf("version %s is older than %s in the previous index", version, latest)
	}
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if _, err := release.ParseChannelIndex(data); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // public release layout
		return err
	}
	return os.WriteFile(p, data, 0o644) //nolint:gosec // public release file
}

// runIndex re-issues the channel index of an existing release layout, for
// example before the previous one expires (D2: at most 30 days).
func runIndex(args []string, stdout io.Writer) error {
	fs := newFlags("index")
	dir := fs.String("dir", "../../dist", "release layout")
	version := fs.String("version", "", "latest release version")
	previous := fs.String("previous", "", "previous channel index to carry forward")
	validity := fs.Duration("index-validity", release.MaxIndexValidity, "validity (at most 30 days)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkReleaseVersion(*version); err != nil {
		return err
	}
	mData, err := os.ReadFile(filepath.Join(releaseDir(*dir, *version), "manifest.json"))
	if err != nil {
		return err
	}
	m, err := release.ParseManifest(mData)
	if err != nil {
		return err
	}
	if m.Version != *version {
		return fmt.Errorf("manifest is for %s, not %s", m.Version, *version)
	}
	p := indexPath(*dir, m.Channel)
	if err := writeIndex(p, m.Channel, *version, sha256Hex(mData), *previous, time.Now(), *validity); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "unsigned index %s\n", p)
	return err
}
