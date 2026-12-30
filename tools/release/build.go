package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/release"
)

// Release layout below the output directory; it is the layout of the
// download host (decided by TASK-0114 for SPEC-0012 D1, D2):
//
//	<out>/channels/<channel>.json(.sigs)
//	<out>/releases/<version>/manifest.json(.sigs)
//	<out>/releases/<version>/<artifact url>
func releaseDir(out, version string) string { return filepath.Join(out, "releases", version) }
func indexPath(out, channel string) string  { return filepath.Join(out, "channels", channel+".json") }

// Artifact file names.
func tarballName(v, arch string) string { return "halvo_" + v + "_linux_" + arch + ".tar.gz" }
func sbomName(v, arch string) string    { return "halvo_" + v + "_linux_" + arch + ".spdx.json" }
func packagesSBOMName(v, arch string) string {
	return "halvo-packages_" + v + "_linux_" + arch + ".spdx.json"
}
func debName(pkg, v, distro, arch string) string {
	return pkg + "_" + v + "_" + distro + "_" + arch + ".deb"
}

// Install scripts published with each release (D7), when present.
var installScripts = []string{"install.sh", "node.sh"}

type buildOptions struct {
	buildSpec
	Out            string
	Arches         []string
	Distros        []string
	BackupBinaries string // directory with linux_<arch>/ subdirectories
	// SourcePackages holds the Debian source packages of the images;
	// missing files are downloaded into it ("": a temporary directory).
	SourcePackages string
	Images         bool
	WebUI          bool
	Changelog      string
	MinUpgradeFrom string
	Previous       string
	Validity       time.Duration
	Now            func() time.Time
	// Pins replaces the embedded backup binary lock (tests).
	Pins map[string]binaries.Pin
	// Binaries holds already built halvo/halvod per architecture (verify
	// repackages the tarball's binaries); missing architectures are built.
	Binaries map[string]string
	// ImageArches limits the images to these architectures (nil: all).
	ImageArches []string
	// buildImage replaces the Docker build of the images (tests).
	buildImage imageBuilder
}

// imageBuilder writes the archive of the image img for arch, made of files, to
// dst.
type imageBuilder func(ctx context.Context, o buildOptions, img imageSpec, files []imageFile, arch, dst string) error

func runBuild(ctx context.Context, args []string, stdout io.Writer) error {
	fs := newFlags("build")
	o := buildOptions{Now: time.Now}
	fs.StringVar(&o.Src, "src", "../..", "source checkout")
	fs.StringVar(&o.Out, "out", "../../dist", "output directory (the download host layout)")
	fs.StringVar(&o.Version, "version", "", "release version (SemVer without a leading v)")
	fs.StringVar(&o.Commit, "commit", "", "commit of the release (default: git rev-parse HEAD in -src)")
	epoch := fs.String("epoch", "", "SOURCE_DATE_EPOCH (default: the commit time)")
	arches := fs.String("arches", strings.Join(defaultArches, ","), "architectures")
	distros := fs.String("distros", strings.Join(defaultDistros, ","), "distribution codenames")
	fs.StringVar(&o.BackupBinaries, "backup-binaries", "", "directory with linux_<arch>/{restic,rest-server,rclone} from `go run ./tools/binaries fetch`")
	fs.StringVar(&o.SourcePackages, "source-packages", "", "directory with the Debian source packages of the images; missing files are downloaded into it (default: a temporary directory)")
	noBackup := fs.Bool("no-backup-binaries", false, "build packages without the backup executables (tests only; release:verify refuses them)")
	fs.BoolVar(&o.Images, "images", true, "build the image archives with docker (never pushed)")
	fs.BoolVar(&o.WebUI, "webui", true, "build the SPA and embed it (pnpm)")
	fs.StringVar(&o.Changelog, "changelog", "", "plain-text changelog file (default: packaging/release-notes/<version>.txt if present)")
	fs.StringVar(&o.MinUpgradeFrom, "min-upgrade-from", "", "oldest version that may update to this one (default: packaging/min-upgrade-from)")
	fs.StringVar(&o.Previous, "previous", "", "previous channel index whose releases the new index keeps listing")
	fs.DurationVar(&o.Validity, "index-validity", release.MaxIndexValidity, "channel index validity (at most 30 days)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("build: unexpected arguments %q", fs.Args())
	}
	if (o.BackupBinaries == "") != *noBackup {
		return errors.New("build: give exactly one of -backup-binaries and -no-backup-binaries")
	}
	o.Arches, o.Distros = splitList(*arches), splitList(*distros)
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
	_, err = buildRelease(ctx, o, stdout)
	return err
}

// buildResult names what a build produced.
type buildResult struct {
	Manifest string
	Index    string
	Channel  string
}

// buildRelease builds every artifact, the unsigned manifest and the unsigned
// channel index (D6 step 1). Nothing is pushed or signed.
func buildRelease(ctx context.Context, o buildOptions, stdout io.Writer) (buildResult, error) {
	if err := checkReleaseVersion(o.Version); err != nil {
		return buildResult{}, err
	}
	if len(o.Arches) == 0 || len(o.Distros) == 0 {
		return buildResult{}, errors.New("build: no architectures or distributions")
	}
	// The packages and tarballs come from this tool's archive/tar,
	// compress/gzip and nfpm, so the tool itself must run on the pinned Go
	// release too, or a rebuild on another machine could differ (review F13).
	toolchain, err := goToolchain(filepath.Join(o.Src, "go.mod"))
	if err != nil {
		return buildResult{}, err
	}
	if runtime.Version() != toolchain {
		return buildResult{}, fmt.Errorf("build: the release tool runs on %s, the source pins %s: run it with GOTOOLCHAIN=%s", runtime.Version(), toolchain, toolchain)
	}
	// Fail early on bad metadata, before the long build.
	if _, err := contractVersion(o.Src); err != nil {
		return buildResult{}, err
	}
	if _, err := releaseMeta(o); err != nil {
		return buildResult{}, err
	}
	if o.WebUI {
		if err := buildWebUI(ctx, o.Src, stdout); err != nil {
			return buildResult{}, err
		}
	}
	rel := releaseDir(o.Out, o.Version)
	if err := os.RemoveAll(rel); err != nil {
		return buildResult{}, err
	}
	if err := os.MkdirAll(rel, 0o755); err != nil { //nolint:gosec // public release layout
		return buildResult{}, err
	}
	work, err := os.MkdirTemp("", "halvo-release-")
	if err != nil {
		return buildResult{}, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	// Before the long build: a source package may be missing.
	sources := o.SourcePackages
	if sources == "" {
		sources = filepath.Join(work, "source-packages")
	}
	if err := os.MkdirAll(sources, 0o755); err != nil { //nolint:gosec // public files
		return buildResult{}, err
	}
	if err := writeSourceArchive(ctx, o, rel, sources, stdout); err != nil {
		return buildResult{}, err
	}
	for _, arch := range o.Arches {
		bins, prebuilt := o.Binaries[arch]
		if !prebuilt {
			bins = filepath.Join(work, "linux_"+arch)
			_, _ = fmt.Fprintf(stdout, "build halvo, halvod linux/%s\n", arch)
			if err := goBuild(ctx, o.buildSpec, "linux", arch, bins); err != nil {
				return buildResult{}, err
			}
		}
		if err := packageArch(o, rel, bins, arch, work); err != nil {
			return buildResult{}, err
		}
		if o.Images && (o.ImageArches == nil || slices.Contains(o.ImageArches, arch)) {
			backupDir := ""
			if o.BackupBinaries != "" {
				backupDir = filepath.Join(o.BackupBinaries, "linux_"+arch) // checked by packageArch
			}
			if err := buildImages(ctx, o, rel, bins, backupDir, arch, stdout); err != nil {
				return buildResult{}, err
			}
		}
	}
	if err := writeScripts(o.Src, rel); err != nil {
		return buildResult{}, err
	}
	return assemble(assembleOptions{
		Dir: o.Out, Version: o.Version, Src: o.Src, Epoch: o.Epoch, Changelog: o.Changelog,
		MinUpgradeFrom: o.MinUpgradeFrom, Previous: o.Previous, Validity: o.Validity, Now: o.Now,
	}, stdout)
}

// packageArch writes the tarball, its SBOM and the packages of one
// architecture from built binaries. Every byte follows from the binaries,
// the source tree and the epoch, so `sign` and `verify` can repeat it and
// compare whole artifacts (SPEC-0012 D32).
func packageArch(o buildOptions, rel, bins, arch, work string) error {
	if err := writeTarball(o, rel, bins, arch); err != nil {
		return err
	}
	if err := writeSBOM(o, rel, bins, arch); err != nil {
		return err
	}
	backupDir := ""
	if o.BackupBinaries != "" {
		backupDir = filepath.Join(o.BackupBinaries, "linux_"+arch)
		if err := verifyBackupBinaries(backupDir, panelBackupBinaries, o.Pins); err != nil {
			return err
		}
	}
	specs, err := debSpecs(o.Src, bins, backupDir)
	if err != nil {
		return err
	}
	debs := map[string][]byte{}
	for _, spec := range specs {
		data, err := buildDeb(spec, o.Version, arch, o.Epoch, work)
		if err != nil {
			return err
		}
		debs[spec.Name] = data
		for _, d := range o.Distros {
			name := debName(spec.Name, o.Version, d, arch)
			if err := os.WriteFile(filepath.Join(rel, name), data, 0o644); err != nil { //nolint:gosec // public release file
				return err
			}
		}
	}
	return writePackagesSBOM(o, rel, bins, arch, debs, backupDir)
}

// writePackagesSBOM writes the SBOM of one architecture's packages.
func writePackagesSBOM(o buildOptions, rel, bins, arch string, debs map[string][]byte, backupDir string) error {
	binSHA := map[string]string{}
	for _, c := range commands {
		sum, _, err := sha256File(filepath.Join(bins, c))
		if err != nil {
			return err
		}
		binSHA[c] = sum
	}
	var backup []backupFile
	if backupDir != "" {
		pins := o.Pins
		if pins == nil {
			var err error
			if pins, err = binaries.Pins(); err != nil {
				return err
			}
		}
		for _, n := range panelBackupBinaries {
			p := pins[n]
			b := backupFile{Name: n, Version: p.Version, License: p.License, URL: p.Assets["linux/"+arch].URL, SHA256: p.Assets["linux/"+arch].SHA256, Packages: []string{"halvo"}}
			if slices.Contains(daemonBackupBinaries, n) {
				b.Packages = append(b.Packages, "halvod")
			}
			if b.License == "" {
				b.License = "NOASSERTION"
			}
			if b.URL == "" {
				b.URL = "NOASSERTION"
			}
			backup = append(backup, b)
		}
	}
	doc, err := buildPackagesSBOM("halvo-packages-"+o.Version+"-linux-"+arch, o.Version, o.Epoch, debs, binSHA, backup)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(rel, packagesSBOMName(o.Version, arch)), doc, 0o644) //nolint:gosec // public release file
}

// writeScripts copies the install scripts of the source into the release.
func writeScripts(src, rel string) error {
	for _, s := range installScripts {
		data, err := os.ReadFile(filepath.Join(src, "deploy", "install", s)) //nolint:gosec // source file
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(rel, s), data, 0o644); err != nil { //nolint:gosec // public release file
			return err
		}
	}
	return nil
}

type meta struct{ changelog, minUpgradeFrom string }

// releaseMeta reads the changelog and min_upgrade_from (D1).
func releaseMeta(o buildOptions) (meta, error) {
	var m meta
	cl := o.Changelog
	if cl == "" {
		cl = filepath.Join(o.Src, "packaging", "release-notes", o.Version+".txt")
	}
	data, err := os.ReadFile(cl) //nolint:gosec // source file
	switch {
	case errors.Is(err, os.ErrNotExist) && o.Changelog == "":
		m.changelog = "Halvo " + o.Version + "\n"
	case err != nil:
		return m, err
	default:
		m.changelog = string(data)
	}
	m.minUpgradeFrom = o.MinUpgradeFrom
	if m.minUpgradeFrom == "" {
		data, err := os.ReadFile(filepath.Join(o.Src, "packaging", "min-upgrade-from"))
		if err != nil {
			return m, err
		}
		m.minUpgradeFrom = strings.TrimSpace(string(data))
	}
	if err := checkReleaseVersion(m.minUpgradeFrom); err != nil {
		return m, fmt.Errorf("min_upgrade_from: %w", err)
	}
	return m, nil
}

// verifyBackupBinaries checks the named backup executables against the
// embedded lock (SPEC-0006 D14) before they go into a package or an image.
func verifyBackupBinaries(dir string, names []string, pins map[string]binaries.Pin) error {
	if pins == nil {
		var err error
		if pins, err = binaries.Pins(); err != nil {
			return err
		}
	}
	platform := "linux/" + strings.TrimPrefix(filepath.Base(dir), "linux_")
	for _, n := range names {
		sum, _, err := sha256File(filepath.Join(dir, n))
		if err != nil {
			return err
		}
		if want := pins[n].Assets[platform].SHA256; sum != want {
			return fmt.Errorf("%s/%s: sha256 %s, lock %s", dir, n, sum, want)
		}
	}
	return nil
}

func writeTarball(o buildOptions, rel, bins, arch string) error {
	var entries []tarEntry
	for _, c := range commands {
		data, err := os.ReadFile(filepath.Join(bins, c)) //nolint:gosec // build output
		if err != nil {
			return err
		}
		entries = append(entries, tarEntry{c, 0o755, data})
	}
	lic, err := os.ReadFile(filepath.Join(o.Src, "LICENSE"))
	if err != nil {
		return err
	}
	entries = append(entries, tarEntry{"LICENSE", 0o644, lic})
	f, err := os.Create(filepath.Join(rel, tarballName(o.Version, arch))) //nolint:gosec // release file
	if err != nil {
		return err
	}
	root := strings.TrimSuffix(tarballName(o.Version, arch), ".tar.gz")
	if err := writeTarGz(f, root, entries, o.Epoch); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func writeSBOM(o buildOptions, rel, bins, arch string) error {
	var in []sbomBinary
	for _, c := range commands {
		data, err := os.ReadFile(filepath.Join(bins, c)) //nolint:gosec // build output
		if err != nil {
			return err
		}
		in = append(in, sbomBinary{c, data})
	}
	doc, err := buildSBOM("halvo-"+o.Version+"-linux-"+arch, o.Version, o.Epoch, in)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(rel, sbomName(o.Version, arch)), doc, 0o644) //nolint:gosec // public release file
}

// buildImages builds every image of the release for linux/arch into rel.
func buildImages(ctx context.Context, o buildOptions, rel, bins, backupDir, arch string, stdout io.Writer) error {
	build := o.buildImage
	if build == nil {
		build = buildImage
	}
	for _, img := range releaseImages {
		_, _ = fmt.Fprintf(stdout, "build %s linux/%s\n", img.Title, arch)
		if err := build(ctx, o, img, img.files(o.Src, bins, backupDir), arch, filepath.Join(rel, img.archiveName(o.Version, arch))); err != nil {
			return fmt.Errorf("%s: %w", img.Title, err)
		}
	}
	// The release carries the source packages of the images.
	sources, err := readImageSources(o.Src)
	if err != nil {
		return err
	}
	for _, img := range releaseImages {
		v, err := readImage(filepath.Join(rel, img.archiveName(o.Version, arch)), keepSmall)
		if err == nil {
			err = checkImageSources(v, sources)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", img.Title, err)
		}
	}
	return nil
}

// buildImage builds the image img for linux/arch and saves it as a
// `docker save` archive. The image is tagged only locally; nothing is
// pushed (D46(4)).
func buildImage(ctx context.Context, o buildOptions, img imageSpec, files []imageFile, arch, dst string) error {
	ctxDir, err := os.MkdirTemp("", "halvo-image-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(ctxDir) }()
	for _, f := range append(slices.Clone(files), imageFile{Src: filepath.Join(o.Src, filepath.FromSlash(img.Dir), "Dockerfile"), Mode: 0o644}) {
		data, err := os.ReadFile(f.Src)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(ctxDir, filepath.Base(f.Src)), data, f.Mode); err != nil { //nolint:gosec // build context
			return err
		}
	}
	tag := img.Name + ":" + o.Version + "-" + arch
	steps := [][]string{
		{"docker", "build", "--platform", "linux/" + arch, "--pull=false", "--tag", tag,
			"--label", "org.opencontainers.image.version=" + o.Version,
			"--label", "org.opencontainers.image.revision=" + o.Commit,
			"--label", "org.opencontainers.image.licenses=" + debLicense,
			ctxDir},
		{"docker", "save", "--output", dst, tag},
	}
	for _, s := range steps {
		cmd := exec.CommandContext(ctx, s[0], s[1:]...) //nolint:gosec // fixed program, generated arguments
		// BuildKit only: the legacy builder cannot build the multi-stage
		// Dockerfile for another platform.
		cmd.Env = append(os.Environ(), "DOCKER_BUILDKIT=1", "SOURCE_DATE_EPOCH="+strconv.FormatInt(o.Epoch.Unix(), 10))
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(s[:2], " "), err)
		}
	}
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", slices.Concat(gitSafeArgs, args)...) //nolint:gosec // fixed program, generated arguments
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), gitConfigEnv...)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// parseEpoch returns SOURCE_DATE_EPOCH: the flag, the environment, or the
// commit time of HEAD in src.
func parseEpoch(ctx context.Context, src, flagValue string) (time.Time, error) {
	return parseEpochValue(ctx, src, flagValue, true)
}

// parseEpochValue is parseEpoch; fromEnv=false ignores SOURCE_DATE_EPOCH.
func parseEpochValue(ctx context.Context, src, flagValue string, fromEnv bool) (time.Time, error) {
	s := flagValue
	if s == "" && fromEnv {
		s = os.Getenv("SOURCE_DATE_EPOCH")
	}
	if s == "" {
		var err error
		if s, err = gitOutput(ctx, src, "log", "-1", "--format=%ct"); err != nil {
			return time.Time{}, err
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}, fmt.Errorf("invalid SOURCE_DATE_EPOCH %q", s)
	}
	return time.Unix(n, 0).UTC(), nil
}
