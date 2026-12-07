package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
)

// Files of a release directory that are not artifacts: the manifest, the
// draft's copies of the channel index and the advisory list, signatures and the cosign bundles of
// release.yml.
func notArtifact(name string) bool {
	return name == "manifest.json" || strings.HasPrefix(name, "channel-") || strings.HasPrefix(name, "advisories-") || strings.HasSuffix(name, ".sigs") || strings.HasSuffix(name, ".minisig") ||
		strings.HasSuffix(name, ".sigstore.json")
}

var (
	reVer     = `(?P<v>[0-9][0-9A-Za-z.-]*)`
	reTarball = regexp.MustCompile(`^halvo_` + reVer + `_linux_(?P<arch>[a-z0-9]+)\.tar\.gz$`)
	reSBOM    = regexp.MustCompile(`^halvo(?:-panel|-packages)?_` + reVer + `_linux_(?P<arch>[a-z0-9]+)\.spdx\.json$`)
	reImage   = regexp.MustCompile(`^halvo-panel_` + reVer + `_linux_(?P<arch>[a-z0-9]+)\.tar$`)
	reDeb     = regexp.MustCompile(`^(?:halvo|halvod)_` + reVer + `_(?P<distro>[a-z0-9]+)_(?P<arch>[a-z0-9]+)\.deb$`)
)

// classify returns the manifest entry for a release file name, from the
// naming scheme of build.go.
func classify(name, version string) (release.Artifact, error) {
	a := release.Artifact{Name: name, URL: name, OS: "linux"}
	match := func(re *regexp.Regexp) (map[string]string, bool) {
		m := re.FindStringSubmatch(name)
		if m == nil {
			return nil, false
		}
		out := map[string]string{}
		for i, n := range re.SubexpNames() {
			if n != "" {
				out[n] = m[i]
			}
		}
		return out, out["v"] == version
	}
	if slices.Contains(installScripts, name) {
		a.Kind, a.Arch = release.KindScript, "all"
		return a, nil
	}
	for _, c := range []struct {
		re   *regexp.Regexp
		kind string
	}{{reTarball, release.KindBinary}, {reSBOM, release.KindSBOM}, {reImage, release.KindImage}, {reDeb, release.KindDeb}} {
		if m, ok := match(c.re); ok {
			a.Kind, a.Arch, a.Distro = c.kind, m["arch"], m["distro"]
			return a, nil
		} else if m != nil {
			return a, fmt.Errorf("%s: version %s, release is %s", name, m["v"], version)
		}
	}
	return a, fmt.Errorf("%s: not a release artifact", name)
}

// assembleOptions are the inputs of the manifest and index (D1, D2).
type assembleOptions struct {
	Dir            string // release layout root
	Version        string
	Src            string // for the contract version, changelog and min_upgrade_from
	Epoch          time.Time
	Changelog      string
	MinUpgradeFrom string
	Previous       string
	Validity       time.Duration
	Now            func() time.Time
}

// assemble writes the unsigned manifest of every artifact in
// releases/<version>/, the unsigned channel index and the unsigned runtime
// advisory list (SPEC-0012 D54).
func assemble(o assembleOptions, stdout io.Writer) (buildResult, error) {
	if err := checkReleaseVersion(o.Version); err != nil {
		return buildResult{}, err
	}
	contract, err := contractVersion(o.Src)
	if err != nil {
		return buildResult{}, err
	}
	meta, err := releaseMeta(buildOptions{buildSpec: buildSpec{Src: o.Src, Version: o.Version}, Changelog: o.Changelog, MinUpgradeFrom: o.MinUpgradeFrom})
	if err != nil {
		return buildResult{}, err
	}
	rel := releaseDir(o.Dir, o.Version)
	ents, err := os.ReadDir(rel)
	if err != nil {
		return buildResult{}, err
	}
	var arts []release.Artifact
	for _, e := range ents {
		if notArtifact(e.Name()) {
			continue
		}
		if !e.Type().IsRegular() {
			return buildResult{}, fmt.Errorf("%s: not a regular file", e.Name())
		}
		a, err := classify(e.Name(), o.Version)
		if err != nil {
			return buildResult{}, err
		}
		if a.SHA256, a.Size, err = sha256File(filepath.Join(rel, e.Name())); err != nil {
			return buildResult{}, err
		}
		arts = append(arts, a)
	}
	if len(arts) == 0 {
		return buildResult{}, errors.New("assemble: no artifacts")
	}
	m := release.Manifest{
		Schema: 1, Product: release.Product, Version: o.Version, Channel: channelOf(o.Version),
		ReleasedAt: o.Epoch.UTC(), MinUpgradeFrom: meta.minUpgradeFrom, ContractVersion: contract,
		Changelog: meta.changelog, Artifacts: arts,
	}
	mPath := filepath.Join(rel, "manifest.json")
	mData, err := writeManifest(m, mPath)
	if err != nil {
		return buildResult{}, err
	}
	idx := indexPath(o.Dir, m.Channel)
	if err := writeIndex(idx, m.Channel, o.Version, sha256Hex(mData), o.Previous, o.Now(), o.Validity); err != nil {
		return buildResult{}, err
	}
	// SPEC-0012 D54: the runtime advisory list ships with every release.
	adv, err := writeAdvisories(o.Src, o.Dir, o.Version, o.Now(), o.Validity)
	if err != nil {
		return buildResult{}, err
	}
	_, _ = fmt.Fprintf(stdout, "unsigned manifest %s (%d artifacts)\nunsigned index %s\nunsigned advisory list %s\n", mPath, len(arts), idx, adv)
	return buildResult{Manifest: mPath, Index: idx, Channel: m.Channel}, nil
}

// runAssemble is `release assemble`: release.yml runs it after the image
// jobs added their archives (and syft their SBOMs) to the build's files.
func runAssemble(ctx context.Context, args []string, stdout io.Writer) error {
	fs := newFlags("assemble")
	o := assembleOptions{Now: time.Now}
	fs.StringVar(&o.Dir, "dir", "../../dist", "release layout")
	fs.StringVar(&o.Version, "version", "", "release version")
	fs.StringVar(&o.Src, "src", "../..", "source checkout")
	epoch := fs.String("epoch", "", "SOURCE_DATE_EPOCH (default: the commit time)")
	fs.StringVar(&o.Changelog, "changelog", "", "plain-text changelog file")
	fs.StringVar(&o.MinUpgradeFrom, "min-upgrade-from", "", "oldest version that may update to this one")
	fs.StringVar(&o.Previous, "previous", "", "previous channel index (its <file>.sigs must verify with the release keys)")
	fs.DurationVar(&o.Validity, "index-validity", release.MaxIndexValidity, "index validity")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var err error
	if o.Src, err = filepath.Abs(o.Src); err != nil {
		return err
	}
	if o.Epoch, err = parseEpoch(ctx, o.Src, *epoch); err != nil {
		return err
	}
	if o.Previous != "" {
		keys, err := sourceKeys()
		if err != nil {
			return fmt.Errorf("assemble: the previous index cannot be checked: %w", err)
		}
		if err := checkPreviousIndex(o.Previous, o.Previous+".sigs", keys); err != nil {
			return err
		}
	}
	_, err = assemble(o, stdout)
	return err
}

// checkPreviousIndex requires the previous channel index, whose releases
// the new one keeps listing, to carry a valid signature by the release keys
// (review F6); its age does not matter here.
func checkPreviousIndex(p, sigsPath string, keys []release.PublicKey) error {
	data, err := readLimitedFile(p, release.MaxIndexBytes)
	if err != nil {
		return err
	}
	sigs, err := readLimitedFile(sigsPath, release.MaxSigsBytes)
	if err != nil {
		return fmt.Errorf("previous index signatures: %w", err)
	}
	v, err := release.NewVerifier(keys)
	if err != nil {
		return err
	}
	if _, err := v.VerifySigned(data, sigs, release.MaxIndexBytes); err != nil {
		return fmt.Errorf("previous index: %w", err)
	}
	return nil
}

// runImage is `release image`: the panel image of one architecture from a
// release tarball's halvo binary (release.yml builds each architecture on a
// native runner).
func runImage(ctx context.Context, args []string) error {
	fs := newFlags("image")
	var o buildOptions
	fs.StringVar(&o.Src, "src", "../..", "source checkout")
	fs.StringVar(&o.Out, "dir", "../../dist", "release layout")
	fs.StringVar(&o.Version, "version", "", "release version")
	fs.StringVar(&o.Commit, "commit", "", "commit (default: HEAD of -src)")
	arch := fs.String("arch", "", "architecture")
	epoch := fs.String("epoch", "", "SOURCE_DATE_EPOCH")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkReleaseVersion(o.Version); err != nil {
		return err
	}
	var err error
	if o.Src, err = filepath.Abs(o.Src); err != nil {
		return err
	}
	if o.Commit == "" {
		if o.Commit, err = gitOutput(ctx, o.Src, "rev-parse", "HEAD"); err != nil {
			return err
		}
	}
	if o.Epoch, err = parseEpoch(ctx, o.Src, *epoch); err != nil {
		return err
	}
	rel := releaseDir(o.Out, o.Version)
	f, err := os.Open(filepath.Join(rel, tarballName(o.Version, *arch))) //nolint:gosec // release tool and test files
	if err != nil {
		return err
	}
	data, err := readTarGzFile(f, "halvo", maxMemberBytes)
	_ = f.Close()
	if err != nil {
		return err
	}
	bins, err := os.MkdirTemp("", "halvo-image-bin-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(bins) }()
	if err := os.WriteFile(filepath.Join(bins, "halvo"), data, 0o755); err != nil { //nolint:gosec // executable
		return err
	}
	return buildImage(ctx, o, bins, *arch, filepath.Join(rel, imageName(o.Version, *arch)))
}
