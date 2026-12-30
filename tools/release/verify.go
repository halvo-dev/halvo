package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/release"
)

// verifyOptions are the inputs of `release verify`.
type verifyOptions struct {
	Dir     string // release layout (download host layout)
	Version string
	Src     string // source at the tag: the toolchain to expect
	Keys    []release.PublicKey
	Now     func() time.Time
	// RunVersion runs `<binary> version --json`; nil runs it when this
	// machine can execute the binary (the publish job: linux/amd64).
	RunVersion func(ctx context.Context, arch, path string) ([]byte, bool, error)
	// BackupBinaries holds the pinned backup executables per architecture;
	// "" fetches and verifies them.
	BackupBinaries string
	// Pins replaces the embedded backup binary lock (tests).
	Pins   map[string]binaries.Pin
	Stdout io.Writer
}

func runVerify(ctx context.Context, args []string, stdout io.Writer) error {
	fs := newFlags("verify")
	o := verifyOptions{Now: time.Now, Stdout: stdout}
	fs.StringVar(&o.Dir, "dir", "../../dist", "release layout with releases/<version>/ and channels/")
	fs.StringVar(&o.Version, "version", "", "release version")
	fs.StringVar(&o.Src, "src", "../..", "source checkout of the tag")
	fs.StringVar(&o.BackupBinaries, "backup-binaries", "", "directory with linux_<arch>/ backup executables (default: fetch and verify them)")
	from := fs.String("from", "", "first download the published release into -dir (empty or missing) from this download host (e.g. "+DefaultDownloadHost+") or github:<owner>/<repo> (ADR-0041)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	keys, err := sourceKeys()
	if err != nil {
		return err
	}
	o.Keys = keys
	if *from != "" {
		if err := fetchLayout(ctx, fetchOptions{From: *from, Dir: o.Dir, Version: o.Version, Keys: keys, Now: o.Now, Stdout: stdout}); err != nil {
			return err
		}
	}
	return verifyRelease(ctx, o)
}

// errKeysMissing is release_keys_missing (D4): the source has no production
// keys, so nothing can be verified or published.
var errKeysMissing = errors.New("release_keys_missing: internal/shared/release/keys.go has no production key")

// sourceKeys are the production keys compiled into this tool from the
// source it was built from: in the publish job, the tagged source (D6).
// A test key build (halvo_testkeys) is refused (D32).
func sourceKeys() ([]release.PublicKey, error) {
	if release.TestKeyBuild() {
		return nil, errors.New("verify: this tool was built with halvo_testkeys: refusing test keys")
	}
	var keys []release.PublicKey
	for _, k := range release.BuiltinKeys {
		if !k.IsZero() {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, errKeysMissing
	}
	return keys, nil
}

// verifyRelease is the publish gate (D6 step 3): the signed index and
// manifest verify with the source's keys exactly as clients verify them;
// every artifact matches its size and SHA-256 and nothing unlisted sits next
// to them; halvo and halvod in the tarballs are release builds (no -tags, no
// cgo, trimmed, the pinned Go) and, where this machine runs them, report the
// source's key IDs and no test keys (D32); repackaging the tarballs'
// binaries with the tagged source's packaging and the pinned backup
// executables reproduces every tarball, package, SBOM and install script byte
// for byte (review F1); and every image runs the tarball's program with the
// expected config and has an SBOM that describes it (checkImageSBOM).
func verifyRelease(ctx context.Context, o verifyOptions) error {
	if err := checkReleaseVersion(o.Version); err != nil {
		return err
	}
	if len(o.Keys) == 0 {
		return errKeysMissing
	}
	toolchain, err := goToolchain(filepath.Join(o.Src, "go.mod"))
	if err != nil {
		return err
	}
	ch := channelOf(o.Version)
	files := signedFiles{
		Manifest: filepath.Join(releaseDir(o.Dir, o.Version), "manifest.json"),
		Index:    indexPath(o.Dir, ch),
		Channel:  ch,
		// SPEC-0012 D54: the runtime advisory list of the layout.
		Advisories: advisoriesPath(o.Dir),
	}
	if err := verifySigned(o.Keys, files, o.Version, o.Now); err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	mData, err := readLimitedFile(files.Manifest, release.MaxManifestBytes)
	if err != nil {
		return err
	}
	m, err := release.ParseManifest(mData)
	if err != nil {
		return err
	}
	rel := releaseDir(o.Dir, o.Version)
	for _, a := range m.Artifacts {
		if err := verifyArtifactFile(filepath.Join(rel, filepath.FromSlash(a.URL)), a); err != nil {
			return fmt.Errorf("verify: %w", err)
		}
	}
	if err := verifyScriptSignatures(o.Keys, rel, m); err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	if extra, err := unlistedFiles(rel, m); err != nil {
		return err
	} else if extra, err = draftAdvisoryCopies(rel, files.Advisories, extra); err != nil {
		return fmt.Errorf("verify: %w", err)
	} else if len(extra) > 0 {
		return fmt.Errorf("verify: files the manifest does not list: %v", extra)
	}
	want := keyIDStrings(o.Keys)
	run := o.RunVersion
	if run == nil {
		run = runVersionOnHost
	}
	work, err := os.MkdirTemp("", "halvo-verify-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	bins := map[string]string{} // arch → directory with halvo and halvod
	for _, a := range m.Artifacts {
		if a.Kind != release.KindBinary {
			continue
		}
		copies, err := binaryCopies(filepath.Join(rel, a.URL), a)
		if err != nil {
			return err
		}
		dir := filepath.Join(work, "bin", "linux_"+a.Arch)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		for name, c := range copies {
			if err := checkReleaseBuild(c.Facts, "linux", a.Arch, toolchain); err != nil {
				return fmt.Errorf("verify: %s in %s: %w", name, a.Name, err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), c.Data, 0o700); err != nil { //nolint:gosec // executable under test
				return err
			}
			ok, err := checkRunnableVersion(ctx, run, a.Arch, name, c.Data, o.Version, want)
			if err != nil {
				return fmt.Errorf("verify: %w", err)
			}
			if ok {
				_, _ = fmt.Fprintf(o.Stdout, "%s %s: key IDs %s\n", a.Arch, name, strings.Join(want, ", "))
			}
		}
		bins[a.Arch] = dir
	}
	arches, distros, _ := releaseShape(m)
	if len(arches) == 0 {
		return errors.New("verify: the release has no binary tarball")
	}
	backup := o.BackupBinaries
	if backup == "" {
		backup = filepath.Join(work, "backup-binaries")
		if err := fetchBackupBinaries(ctx, backup, arches); err != nil {
			return err
		}
	}
	// The archive's own files, checked against the pins of the tagged source:
	// the gate does not depend on the snapshot archive.
	images, err := readImageSources(o.Src)
	if err != nil {
		return err
	}
	sources := filepath.Join(work, "source-packages")
	if err := os.Mkdir(sources, 0o700); err != nil {
		return err
	}
	if err := unpackSources(filepath.Join(rel, sourceArchiveName(o.Version)), images.Lock, sources); err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	bo := buildOptions{
		buildSpec: buildSpec{Src: o.Src, Version: o.Version, Epoch: m.ReleasedAt.UTC()},
		Out:       filepath.Join(work, "out"), Arches: arches, Distros: distros, BackupBinaries: backup, Pins: o.Pins, SourcePackages: sources,
		Binaries: bins, Validity: release.MaxIndexValidity, Now: time.Now,
	}
	if _, err := buildRelease(ctx, bo, io.Discard); err != nil {
		return fmt.Errorf("verify: repackaging: %w", err)
	}
	if err := compareRelease(m, releaseDir(bo.Out, o.Version), rel, false); err != nil {
		return fmt.Errorf("verify: %w", err)
	}
	for _, a := range m.Artifacts {
		if a.Kind != release.KindImage {
			continue
		}
		p := filepath.Join(rel, a.URL)
		if err := checkImageContent(p, a, o.Src, bins[a.Arch], filepath.Join(backup, "linux_"+a.Arch)); err != nil {
			return fmt.Errorf("verify: %w", err)
		}
		v, err := readImage(p, keepSmall)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(o.Stdout, "%s: image manifest digest %s\n", a.Name, v.ManifestDigest)
	}
	_, _ = fmt.Fprintf(o.Stdout, "verified Halvo %s (%s): %d artifacts, keys %s\n", m.Version, m.Channel, len(m.Artifacts), strings.Join(want, ", "))
	return nil
}

// checkRunnableVersion runs `version --json` of a binary this machine can
// execute and checks its key IDs (D32). It reports whether it ran.
func checkRunnableVersion(ctx context.Context, run func(context.Context, string, string) ([]byte, bool, error),
	arch, name string, data []byte, version string, want []string,
) (bool, error) {
	dir, err := os.MkdirTemp("", "halvo-verify-")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o700); err != nil { //nolint:gosec // executable under test
		return false, err
	}
	out, ran, err := run(ctx, arch, p)
	if err != nil || !ran {
		return false, err
	}
	return true, checkVersionInfo(name, out, version, want)
}

func runVersionOnHost(ctx context.Context, arch, p string) ([]byte, bool, error) {
	if !hostCanRun(arch) {
		return nil, false, nil
	}
	var out bytes.Buffer
	if err := runTool(ctx, p, []string{"version", "--json"}, nil, &out); err != nil {
		return nil, true, err
	}
	return out.Bytes(), true, nil
}

// draftAdvisoryCopies drops the draft copies of the advisory list (D54)
// from extra when they are byte-identical to the verified layout files; a
// differing copy is refused.
func draftAdvisoryCopies(rel, layout string, extra []string) ([]string, error) {
	out := extra[:0]
	for _, n := range extra {
		want := ""
		switch n {
		case draftAdvisoriesName:
			want = layout
		case draftAdvisoriesName + ".sigs":
			want = layout + ".sigs"
		default:
			out = append(out, n)
			continue
		}
		a, err := readLimitedFile(filepath.Join(rel, n), release.MaxAdvisoriesBytes)
		if err != nil {
			return nil, err
		}
		b, err := readLimitedFile(want, release.MaxAdvisoriesBytes)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(a, b) {
			return nil, fmt.Errorf("%s differs from the verified %s", n, filepath.Base(want))
		}
	}
	return out, nil
}
