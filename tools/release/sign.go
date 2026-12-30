package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/release"
)

// Sigstore identity of release.yml's keyless signatures (D5, D6 step 2).
const (
	oidcIssuer   = "https://token.actions.githubusercontent.com"
	workflowPath = ".github/workflows/release.yml"
)

// Draft asset names. GitHub release assets are flat, so the channel index
// channels/<channel>.json travels as channel-<channel>.json.
func draftIndexName(channel string) string { return "channel-" + channel + ".json" }

// signOptions are the inputs of `release rebuild` and `release sign`
// (D6 step 2, D32; TASK-0337 split them).
type signOptions struct {
	Version  string
	Repo     string   // owner/name on GitHub
	PubKeys  []string // Jonas's production public key files
	SecKey   string   // minisign secret key (offline; sign only)
	Work     string   // working directory (draft, rebuild, signatures)
	Src      string   // rebuild: source at the tag; "" = a fresh git worktree of RepoDir
	RepoDir  string
	Report   string // the rebuild report (rebuild writes it, sign reads it)
	WebUI    bool
	Yes      bool
	Upload   bool
	GH       string
	Cosign   string
	Minisign string
	Git      string
	Now      func() time.Time
	Stdin    io.Reader
	Stdout   io.Writer
	// BuildEnv adds environment variables to the rebuild (tests).
	BuildEnv []string
	// BackupBinaries holds verified backup executables per architecture;
	// "" fetches and verifies them (SPEC-0006 D14). Tests set Pins and,
	// for a fixture built without them, noBackupBinaries.
	BackupBinaries string
	// SourcePackages is buildOptions.SourcePackages of the rebuild; "" is a
	// directory below Work.
	SourcePackages   string
	Pins             map[string]binaries.Pin
	noBackupBinaries bool
	buildImage       imageBuilder // replaces the Docker build (tests)
	// trustAnyTool skips the ownership and PATH checks of the signing
	// context (tests run fake tools from temporary directories).
	trustAnyTool bool
}

// runFunc starts an external program: runTool in the rebuild, a pinned
// program in sign.
type runFunc func(ctx context.Context, name string, args []string, stdin io.Reader, stdout io.Writer) error

func runSign(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := newFlags("sign")
	o := signOptions{Now: time.Now, Stdin: stdin, Stdout: stdout}
	fs.StringVar(&o.Version, "version", "", "release version (SemVer without a leading v)")
	fs.StringVar(&o.Repo, "repo", "", "GitHub repository owner/name")
	pubkeys := fs.String("pubkeys", "", "comma-separated production minisign public key files")
	fs.StringVar(&o.SecKey, "seckey", "", "minisign secret key file (offline key)")
	fs.StringVar(&o.Work, "work", "", "working directory (default: a new temporary directory)")
	fs.StringVar(&o.Report, "report", "", "the rebuild report `release rebuild` wrote (required)")
	fs.StringVar(&o.RepoDir, "repo-dir", "../..", "local clone with the tag (read with git only, nothing is built)")
	fs.BoolVar(&o.Yes, "yes", false, "do not ask for confirmation")
	fs.BoolVar(&o.Upload, "upload", false, "upload the signatures to the draft with gh")
	fs.StringVar(&o.GH, "gh", "gh", "gh executable (root-owned)")
	fs.StringVar(&o.Cosign, "cosign", "cosign", "cosign executable (root-owned)")
	fs.StringVar(&o.Minisign, "minisign", "minisign", "minisign executable (root-owned)")
	fs.StringVar(&o.Git, "git", defaultGit(), "git executable (root-owned; on macOS the Command Line Tools' git, not the /usr/bin/git shim)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	o.PubKeys = splitList(*pubkeys)
	return sign(ctx, o)
}

// signedFiles are the documents Jonas signs (D1, D2, D54).
type signedFiles struct {
	Manifest, Index string // paths
	Channel         string
	// Advisories is the runtime advisory list (SPEC-0012 D54); "" skips it.
	Advisories string
}

// checkedDraft is what checkDraft proved, kept in memory: every later step
// works from these bytes, never from the draft files again (review F2).
type checkedDraft struct {
	Manifest      *release.Manifest
	Index         *release.ChannelIndex
	ManifestBytes []byte
	IndexBytes    []byte
	// AdvisoriesBytes is the draft's runtime advisory list (D54).
	AdvisoriesBytes []byte
	Channel         string
	Scripts         map[string][]byte // checked script bytes
}

// fetchAndCheckDraft downloads the draft, checks it and the cosign
// identity of every file (D1, D2, D5): both commands start with it.
func fetchAndCheckDraft(ctx context.Context, o signOptions, run runFunc, tag, draft string) (*checkedDraft, error) {
	if err := fetchDraft(ctx, o, run, tag, draft); err != nil {
		return nil, err
	}
	cd, err := checkDraft(o, draft)
	if err != nil {
		return nil, err
	}
	identity := "https://github.com/" + o.Repo + "/" + workflowPath + "@refs/tags/" + tag
	toCheck := []string{filepath.Join(draft, "manifest.json"), filepath.Join(draft, draftIndexName(cd.Channel)), filepath.Join(draft, draftAdvisoriesName)}
	for _, a := range cd.Manifest.Artifacts {
		toCheck = append(toCheck, filepath.Join(draft, a.Name))
	}
	for _, f := range toCheck {
		if err := cosignVerify(ctx, run, o.Cosign, f, identity); err != nil {
			return nil, err
		}
	}
	return cd, nil
}

// checkCommon checks the flags both commands share.
func checkCommon(o *signOptions, cmd string) ([]release.PublicKey, error) {
	if err := checkReleaseVersion(o.Version); err != nil {
		return nil, err
	}
	if o.Repo == "" || strings.Count(o.Repo, "/") != 1 {
		return nil, fmt.Errorf("%s: -repo owner/name is required", cmd)
	}
	keys, err := loadPublicKeys(o.PubKeys)
	if err != nil {
		return nil, err
	}
	if o.Work == "" {
		if o.Work, err = os.MkdirTemp("", "halvo-"+cmd+"-"); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

// sign runs D6 step 2's signing half (TASK-0337 AC-01) as the dedicated
// signing user: it runs no build code of the tag. It pins gh, cosign, git
// and minisign (root-owned, hashed; re-checked before every start) and
// refuses an unsafe PATH, downloads and checks the draft and its cosign
// identities itself, requires the report of `release rebuild` to name
// exactly the checked bytes, the tag's commit and the production key IDs,
// checks the draft binaries' build information statically, shows a
// summary, then signs the in-memory bytes with minisign and verifies the
// result.
func sign(ctx context.Context, o signOptions) error {
	keys, err := checkCommon(&o, "sign")
	if err != nil {
		return err
	}
	if o.SecKey == "" {
		return errors.New("sign: -seckey is required")
	}
	if o.Report == "" {
		return errors.New("sign: -report is required: run `release rebuild` first (docs/release.md)")
	}
	pins := &toolPins{trustAny: o.trustAnyTool}
	if err := checkLoaderEnv(os.Environ()); err != nil {
		return err
	}
	if !o.trustAnyTool {
		if err := checkSigningContext(os.Getenv("PATH")); err != nil {
			return err
		}
	}
	for _, name := range []string{o.GH, o.Cosign, o.Git, o.Minisign} {
		if _, err := pins.pinTool(name); err != nil {
			return err
		}
	}
	run := pins.runPinned
	tag := "v" + o.Version
	draft := filepath.Join(o.Work, "draft")
	cd, err := fetchAndCheckDraft(ctx, o, run, tag, draft)
	if err != nil {
		return err
	}
	summary, err := checkReport(ctx, o, pins, tag, draft, cd, keys)
	if err != nil {
		return err
	}
	ids := keyIDStrings(keys)
	if err := confirm(o, cd, summary, ids); err != nil {
		return err
	}
	signDir, err := os.MkdirTemp(o.Work, "sign-")
	if err != nil {
		return err
	}
	files := signedFiles{Manifest: filepath.Join(signDir, "manifest.json"), Index: filepath.Join(signDir, draftIndexName(cd.Channel)), Channel: cd.Channel,
		Advisories: filepath.Join(signDir, draftAdvisoriesName)}
	out := filepath.Join(o.Work, "signatures")
	if err := os.MkdirAll(out, 0o700); err != nil {
		return err
	}
	var sigsFiles []string
	for _, f := range []struct {
		path string
		data []byte
	}{{files.Manifest, cd.ManifestBytes}, {files.Index, cd.IndexBytes}, {files.Advisories, cd.AdvisoriesBytes}} {
		p, err := minisignBytes(ctx, o, run, f.path, f.data, out, keys)
		if err != nil {
			return err
		}
		sigsFiles = append(sigsFiles, p)
	}
	for _, a := range cd.Manifest.Artifacts {
		if a.Kind != release.KindScript {
			continue
		}
		p := filepath.Join(signDir, a.Name)
		sp, err := minisignBytes(ctx, o, run, p, cd.Scripts[a.Name], out, keys)
		if err != nil {
			return err
		}
		raw, err := readLimitedFile(p+".minisig", release.MaxMinisigBytes)
		if err != nil {
			return err
		}
		mp := filepath.Join(out, a.Name+".minisig")
		if err := os.WriteFile(mp, raw, 0o644); err != nil { //nolint:gosec // public signature
			return err
		}
		sigsFiles = append(sigsFiles, sp, mp)
	}
	if err := verifyScriptSignatures(keys, signDir, cd.Manifest); err != nil {
		return fmt.Errorf("sign: %w", err)
	}
	if err := verifySigned(keys, files, o.Version, o.Now); err != nil {
		return fmt.Errorf("sign: the new signatures do not verify: %w", err)
	}
	_, _ = fmt.Fprintf(o.Stdout, "signed manifest.json, %s, %s and install scripts with key %s\n", draftIndexName(cd.Channel), draftAdvisoriesName, strings.Join(ids, ", "))
	upload := append([]string{"release", "upload", tag, "--repo", o.Repo, "--clobber"}, sigsFiles...)
	if !o.Upload {
		_, _ = fmt.Fprintf(o.Stdout, "upload: %s %s\n", o.GH, strings.Join(upload, " "))
		return nil
	}
	return run(ctx, o.GH, upload, nil, o.Stdout)
}

func loadPublicKeys(files []string) ([]release.PublicKey, error) {
	if len(files) == 0 || len(files) > len(release.BuiltinKeys) {
		return nil, errors.New("sign: give one or two production public key files with -pubkeys")
	}
	var keys []release.PublicKey
	for _, f := range files {
		data, err := os.ReadFile(f) //nolint:gosec // operator-given key file
		if err != nil {
			return nil, err
		}
		k, err := release.ParsePublicKey(string(data))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// fetchDraft downloads every asset of the draft release (it must still be
// a draft: a published release is never re-signed by this tool).
func fetchDraft(ctx context.Context, o signOptions, run runFunc, tag, dir string) error {
	var view bytes.Buffer
	if err := run(ctx, o.GH, []string{"release", "view", tag, "--repo", o.Repo, "--json", "isDraft,tagName"}, nil, &view); err != nil {
		return err
	}
	var v struct {
		IsDraft bool   `json:"isDraft"`
		TagName string `json:"tagName"`
	}
	if err := json.Unmarshal(view.Bytes(), &v); err != nil {
		return fmt.Errorf("gh release view: %w", err)
	}
	if !v.IsDraft || v.TagName != tag {
		return fmt.Errorf("sign: %s is not a draft release (draft=%t, tag %q)", tag, v.IsDraft, v.TagName)
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return run(ctx, o.GH, []string{"release", "download", tag, "--repo", o.Repo, "--dir", dir}, nil, io.Discard)
}

// checkDraft checks manifest, index and every artifact of the draft (D1,
// D2): SemVer, product, channel, the index listing exactly this manifest as
// latest, freshness, every artifact's size and SHA-256, and no draft file
// outside the manifest (besides signatures and cosign bundles).
func checkDraft(o signOptions, draft string) (*checkedDraft, error) {
	ch := channelOf(o.Version)
	cd := &checkedDraft{Channel: ch, Scripts: map[string][]byte{}}
	var err error
	if cd.ManifestBytes, err = readLimitedFile(filepath.Join(draft, "manifest.json"), release.MaxManifestBytes); err != nil {
		return nil, err
	}
	if cd.Manifest, err = release.ParseManifest(cd.ManifestBytes); err != nil {
		return nil, fmt.Errorf("draft manifest: %w", err)
	}
	m := cd.Manifest
	if m.Version != o.Version || m.Channel != ch {
		return nil, fmt.Errorf("draft manifest is %s on %s, want %s on %s", m.Version, m.Channel, o.Version, ch)
	}
	if cd.IndexBytes, err = readLimitedFile(filepath.Join(draft, draftIndexName(ch)), release.MaxIndexBytes); err != nil {
		return nil, err
	}
	if cd.Index, err = release.ParseChannelIndex(cd.IndexBytes); err != nil {
		return nil, fmt.Errorf("draft index: %w", err)
	}
	idx := cd.Index
	now := o.Now()
	entry, ok := idx.Lookup(o.Version)
	switch {
	case idx.Channel != ch || idx.Latest != o.Version:
		return nil, fmt.Errorf("draft index is %s/latest %s, want %s/latest %s", idx.Channel, idx.Latest, ch, o.Version)
	case !ok || entry.ManifestSHA256 != sha256Hex(cd.ManifestBytes):
		return nil, errors.New("draft index does not list this manifest's SHA-256")
	case !now.Before(idx.ExpiresAt):
		return nil, fmt.Errorf("draft index expired at %s: re-issue it with `release index`", idx.ExpiresAt.Format(time.RFC3339))
	case idx.IssuedAt.After(now.Add(release.MaxIndexClockSkew)):
		return nil, errors.New("draft index is issued in the future")
	}
	for _, a := range m.Artifacts {
		if err := verifyArtifactFile(filepath.Join(draft, a.Name), a); err != nil {
			return nil, err
		}
	}
	for _, a := range m.Artifacts {
		if a.Kind != release.KindScript {
			continue
		}
		data, err := readLimitedFile(filepath.Join(draft, a.Name), maxScriptBytes)
		if err != nil {
			return nil, err
		}
		if err := release.VerifyArtifact(bytes.NewReader(data), a); err != nil {
			return nil, fmt.Errorf("script %s: %w", a.Name, err)
		}
		cd.Scripts[a.Name] = data
	}
	// SPEC-0012 D54: the runtime advisory list Jonas signs with the release.
	if cd.AdvisoriesBytes, err = readLimitedFile(filepath.Join(draft, draftAdvisoriesName), release.MaxAdvisoriesBytes); err != nil {
		return nil, err
	}
	if err := checkDraftAdvisories(cd.AdvisoriesBytes, now); err != nil {
		return nil, err
	}
	extra, err := unlistedFiles(draft, m)
	if err != nil {
		return nil, err
	}
	for _, n := range extra {
		if n != draftIndexName(ch) && n != draftIndexName(ch)+".sigs" && n != draftAdvisoriesName && n != draftAdvisoriesName+".sigs" {
			return nil, fmt.Errorf("sign: the draft holds %s, which the manifest does not list: refusing", n)
		}
	}
	return cd, nil
}

func readLimitedFile(p string, limit int64) ([]byte, error) {
	f, err := os.Open(p) //nolint:gosec // release files
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return readLimited(f, limit)
}

func verifyArtifactFile(p string, a release.Artifact) error {
	fh, err := os.Open(p) //nolint:gosec // release files
	if err != nil {
		return fmt.Errorf("artifact %s: %w", a.Name, err)
	}
	defer func() { _ = fh.Close() }()
	if err := release.VerifyArtifact(fh, a); err != nil {
		return fmt.Errorf("artifact %s: %w", a.Name, err)
	}
	return nil
}

// cosignVerify checks the keyless signature of release.yml at this tag.
func cosignVerify(ctx context.Context, run runFunc, cosign, file, identity string) error {
	args := []string{"verify-blob", "--bundle", file + ".sigstore.json",
		"--certificate-identity", identity, "--certificate-oidc-issuer", oidcIssuer, "--", file}
	if err := run(ctx, cosign, args, nil, io.Discard); err != nil {
		return fmt.Errorf("sign: cosign identity check of %s: %w", filepath.Base(file), err)
	}
	return nil
}

// tagSource returns the source at the tag: a fresh detached git worktree
// of the tag's commit, or -src, which must be a clean checkout whose HEAD
// is the tag's commit (review F20).
func tagSource(ctx context.Context, o signOptions, tag string) (string, func(), error) {
	if o.Src != "" {
		abs, err := filepath.Abs(o.Src)
		if err != nil {
			return "", nil, err
		}
		head, err := gitOutput(ctx, abs, "rev-parse", "HEAD")
		if err != nil {
			return "", nil, err
		}
		want, err := gitOutput(ctx, abs, "rev-parse", tag+"^{commit}")
		if err != nil {
			return "", nil, fmt.Errorf("sign: -src has no tag %s: %w", tag, err)
		}
		if head != want {
			return "", nil, fmt.Errorf("sign: -src is at %s, not at %s (%s)", head, tag, want)
		}
		st, err := gitOutput(ctx, abs, "status", "--porcelain")
		if err != nil {
			return "", nil, err
		}
		if st != "" {
			return "", nil, fmt.Errorf("sign: -src has local changes: %q", st)
		}
		return abs, func() {}, nil
	}
	dir := filepath.Join(o.Work, "src")
	gitEnv := append(os.Environ(), gitConfigEnv...)
	if err := runToolEnv(ctx, "git", slices.Concat([]string{"-C", o.RepoDir}, gitSafeArgs, []string{"worktree", "add", "--detach", "--", dir, tag + "^{commit}"}), gitEnv, nil, io.Discard); err != nil {
		return "", nil, err
	}
	cleanup := func() {
		_ = runToolEnv(context.Background(), "git", slices.Concat([]string{"-C", o.RepoDir}, gitSafeArgs, []string{"worktree", "remove", "--force", "--", dir}), gitEnv, nil, io.Discard)
	}
	return dir, cleanup, nil
}

// commitTime is SOURCE_DATE_EPOCH of a rebuild: the commit time of HEAD,
// never the environment (review F20).
func commitTime(ctx context.Context, src string) (time.Time, error) {
	return parseEpochValue(ctx, src, "", false)
}

// rebuildSummary is what the summary shows of the rebuild.
type rebuildSummary struct {
	Epoch    time.Time
	Binaries map[string]string // "<arch>/<binary>" → SHA-256
	Images   map[string]string // artifact → manifest digest in the archive
}

// rebuildAndCompare rebuilds the whole release from the tag (binaries,
// tarballs, SBOMs, packages, scripts and, with Docker, the images)
// and refuses any difference from the checked manifest (D32, review F1):
// every image must be identical in config and flattened file system and have
// an SBOM that describes it (checkImageSBOM), every other artifact must be
// byte-identical.
func rebuildAndCompare(ctx context.Context, o signOptions, src, draft string, m *release.Manifest) (rebuildSummary, error) {
	var sum rebuildSummary
	commit, err := gitOutput(ctx, src, "rev-parse", "HEAD")
	if err != nil {
		return sum, err
	}
	if sum.Epoch, err = commitTime(ctx, src); err != nil {
		return sum, err
	}
	arches, distros, images := releaseShape(m)
	if len(arches) == 0 {
		return sum, errors.New("sign: the release has no binary tarball")
	}
	backup := o.BackupBinaries
	if backup == "" && !o.noBackupBinaries {
		backup = filepath.Join(o.Work, "backup-binaries")
		if err := fetchBackupBinaries(ctx, backup, arches); err != nil {
			return sum, err
		}
	}
	sources := o.SourcePackages
	if sources == "" {
		sources = filepath.Join(o.Work, "source-packages")
	}
	out := filepath.Join(o.Work, "rebuild")
	bo := buildOptions{
		buildSpec: buildSpec{Src: src, Version: o.Version, Commit: commit, Epoch: sum.Epoch, Env: o.BuildEnv},
		Out:       out, Arches: arches, Distros: distros, BackupBinaries: backup, Pins: o.Pins, SourcePackages: sources,
		Images: images, WebUI: o.WebUI, Validity: release.MaxIndexValidity, Now: o.Now,
		buildImage: o.buildImage,
	}
	if _, err := buildRelease(ctx, bo, io.Discard); err != nil {
		return sum, fmt.Errorf("sign: rebuild: %w", err)
	}
	rel := releaseDir(out, o.Version)
	if err := compareRelease(m, rel, draft, true); err != nil {
		return sum, fmt.Errorf("sign: %w: refusing to sign", err)
	}
	sum.Binaries, sum.Images = map[string]string{}, map[string]string{}
	toolchain, err := goToolchain(filepath.Join(src, "go.mod"))
	if err != nil {
		return sum, err
	}
	for _, a := range m.Artifacts {
		switch a.Kind {
		case release.KindBinary:
			copies, err := binaryCopies(filepath.Join(rel, a.Name), a)
			if err != nil {
				return sum, err
			}
			for bin, c := range copies {
				if err := checkReleaseBuild(c.Facts, "linux", a.Arch, toolchain); err != nil {
					return sum, fmt.Errorf("sign: %s in %s: %w", bin, a.Name, err)
				}
				sum.Binaries[a.Arch+"/"+bin] = c.SHA256
			}
		case release.KindImage:
			v, err := readImage(filepath.Join(draft, a.Name), keepSmall)
			if err != nil {
				return sum, err
			}
			sum.Images[a.Name] = v.ManifestDigest
		}
	}
	return sum, nil
}

// binaryCopy is one copy of halvo or halvod inside an artifact.
type binaryCopy struct {
	SHA256 string
	Facts  binaryFacts
	Data   []byte
}

// binaryCopies returns the halvo/halvod copies inside an artifact: both from
// a tarball, /usr/bin/<pkg> from a .deb, the one an image runs.
func binaryCopies(p string, a release.Artifact) (map[string]binaryCopy, error) {
	out := map[string]binaryCopy{}
	addData := func(name string, data []byte) error {
		facts, err := readBinaryFacts(bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("%s: %s: %w", a.Name, name, err)
		}
		out[name] = binaryCopy{SHA256: sha256Hex(data), Facts: facts, Data: data}
		return nil
	}
	switch a.Kind {
	case release.KindBinary:
		for _, c := range commands {
			f, err := os.Open(p) //nolint:gosec // release files
			if err != nil {
				return nil, err
			}
			data, err := readTarGzFile(f, c, maxMemberBytes)
			_ = f.Close()
			if err != nil {
				return nil, fmt.Errorf("%s: %w", a.Name, err)
			}
			if err := addData(c, data); err != nil {
				return nil, err
			}
		}
	case release.KindDeb:
		pkg := strings.SplitN(a.Name, "_", 2)[0]
		data, err := debFileBytes(p, "/usr/bin/"+pkg)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", a.Name, err)
		}
		if err := addData(pkg, data); err != nil {
			return nil, err
		}
	case release.KindImage:
		img, ok := imageByName(a.Name)
		if !ok {
			return nil, fmt.Errorf("%s: not an image of a release", a.Name)
		}
		data, err := imageFileBytes(p, img.binaryPath())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", a.Name, err)
		}
		if err := addData(img.Binary, data); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// versionInfo is the part of `halvo version --json` / `halvod version
// --json` the release checks read (SPEC-0012 D32, D45(2), D45(3)).
type versionInfo struct {
	Version       string   `json:"version"`
	ReleaseKeyIDs []string `json:"release_key_ids"`
	TestKeys      bool     `json:"test_keys"`
}

// checkVersionInfo refuses a binary that reports test keys or key IDs other
// than want (D32).
func checkVersionInfo(name string, out []byte, version string, want []string) error {
	var v versionInfo
	dec := json.NewDecoder(bytes.NewReader(out))
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("%s version --json: %w", name, err)
	}
	// An empty slot may be reported as "" or omitted.
	got := slices.DeleteFunc(slices.Clone(v.ReleaseKeyIDs), func(id string) bool { return id == "" })
	slices.Sort(got)
	w := slices.Clone(want)
	slices.Sort(w)
	switch {
	case v.TestKeys:
		return fmt.Errorf("%s reports a test key build (halvo_testkeys): refusing", name)
	case !slices.Equal(got, w):
		return fmt.Errorf("%s reports release key IDs %v, want the production key IDs %v: refusing", name, got, w)
	case strings.TrimPrefix(v.Version, "v") != version:
		return fmt.Errorf("%s reports version %q, want %s", name, v.Version, version)
	}
	return nil
}

func keyIDStrings(keys []release.PublicKey) []string {
	ids := make([]string, 0, len(keys))
	for _, k := range keys {
		ids = append(ids, k.KeyID().String())
	}
	return ids
}

// checkHostKeyIDs builds halvo and halvod from the tag for this machine with
// the release flags and requires `version --json` to report exactly the
// production key IDs and no test keys (D32). The release binaries are the
// same source and flags for linux, which rebuildAndCompare proved.
func checkHostKeyIDs(ctx context.Context, o signOptions, src string, keys []release.PublicKey) ([]string, error) {
	commit, err := gitOutput(ctx, src, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	epoch, err := commitTime(ctx, src)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(o.Work, "host")
	spec := buildSpec{Src: src, Version: o.Version, Commit: commit, Epoch: epoch, Env: o.BuildEnv}
	if err := goBuild(ctx, spec, runtime.GOOS, runtime.GOARCH, dir); err != nil {
		return nil, err
	}
	want := keyIDStrings(keys)
	for _, c := range commands {
		var out bytes.Buffer
		if err := runTool(ctx, filepath.Join(dir, c), []string{"version", "--json"}, nil, &out); err != nil {
			return nil, err
		}
		if err := checkVersionInfo(c, out.Bytes(), o.Version, want); err != nil {
			return nil, err
		}
	}
	return want, nil
}

// confirm prints the summary and, without -yes, asks Jonas to type the
// version.
func confirm(o signOptions, cd *checkedDraft, s rebuildSummary, ids []string) error {
	w := o.Stdout
	m, idx := cd.Manifest, cd.Index
	p := func(f string, a ...any) { _, _ = fmt.Fprintf(w, f, a...) }
	p("Halvo %s (%s), contract %s, released %s (SOURCE_DATE_EPOCH %d)\n", m.Version, m.Channel, m.ContractVersion, m.ReleasedAt.Format(time.RFC3339), s.Epoch.Unix())
	p("production key IDs: %s\n", strings.Join(ids, ", "))
	p("every tarball, package, SBOM and script equals the local rebuild byte for byte; every image equals it in config and files, and its SBOM describes it\n")
	keys := make([]string, 0, len(s.Binaries))
	for k := range s.Binaries {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		p("rebuilt %-16s %s\n", k, s.Binaries[k])
	}
	for _, a := range m.Artifacts {
		p("  %-6s %-48s %s\n", a.Kind, a.Name, a.SHA256)
		if d := s.Images[a.Name]; d != "" {
			p("         image manifest digest (registry digest of the exact push) %s\n", d)
		}
	}
	p("channel index %s: issued %s, expires %s, releases:\n", idx.Channel, idx.IssuedAt.Format(time.RFC3339), idx.ExpiresAt.Format(time.RFC3339))
	for _, r := range idx.Releases {
		p("  %-24s %s\n", r.Version, r.ManifestSHA256)
	}
	p("will sign manifest.json, %s, %s and every script artifact (.sigs and .minisig)\n", draftIndexName(cd.Channel), draftAdvisoriesName)
	if o.Yes {
		return nil
	}
	p("Type the version (%s) to sign: ", o.Version)
	line, err := bufio.NewReader(o.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if strings.TrimSpace(line) != o.Version {
		return errors.New("sign: not confirmed")
	}
	return nil
}

// minisignBytes writes the checked bytes to path (a fresh 0700 directory),
// signs them with minisign (prehashed, the only algorithm minisign ≥ 0.10
// writes), refuses if the file changed while signing, checks the key ID and
// writes "<name>.sigs" (D1) next to it and into out, adding to an existing
// document in out (a release signed by both keys).
func minisignBytes(ctx context.Context, o signOptions, run runFunc, path string, data []byte, out string, keys []release.PublicKey) (string, error) {
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", err
	}
	want := sha256Hex(data)
	name := filepath.Base(path)
	sigPath := path + ".minisig"
	tc := "halvo " + o.Version + " " + name
	args := []string{"-S", "-s", o.SecKey, "-m", path, "-x", sigPath, "-t", tc}
	if err := run(ctx, o.Minisign, args, o.Stdin, o.Stdout); err != nil {
		return "", err
	}
	if got, _, err := sha256File(path); err != nil || got != want {
		return "", fmt.Errorf("sign: %s changed while it was signed: refusing", name)
	}
	raw, err := readLimitedFile(sigPath, 4<<10)
	if err != nil {
		return "", err
	}
	sig, err := release.ParseMinisig(raw)
	if err != nil {
		return "", fmt.Errorf("minisign output: %w", err)
	}
	if sig.Algorithm != "ED" {
		return "", errors.New("sign: minisign wrote a legacy (non-prehashed) signature")
	}
	if !slices.ContainsFunc(keys, func(k release.PublicKey) bool { return k.KeyID() == sig.KeyID }) {
		return "", fmt.Errorf("sign: the secret key's ID %s is not a production key ID", sig.KeyID)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	entry := sigsEntry{Alg: release.AlgMinisignEd25519, KeyID: sig.KeyID.String(), Signature: lines[1],
		TrustedComment: strings.TrimPrefix(lines[2], "trusted comment: "), GlobalSignature: lines[3]}
	sigsPath := filepath.Join(out, name+".sigs")
	var doc sigsDoc
	if prev, err := os.ReadFile(sigsPath); err == nil { //nolint:gosec // our own output
		if err := json.Unmarshal(prev, &doc); err != nil {
			return "", fmt.Errorf("%s: %w", sigsPath, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	doc.Signatures = slices.DeleteFunc(doc.Signatures, func(e sigsEntry) bool { return e.KeyID == entry.KeyID })
	doc.Signatures = append(doc.Signatures, entry)
	enc, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	enc = append(enc, '\n')
	if err := os.WriteFile(sigsPath, enc, 0o644); err != nil { //nolint:gosec // public signature
		return "", err
	}
	if err := os.WriteFile(path+".sigs", enc, 0o600); err != nil {
		return "", err
	}
	return sigsPath, nil
}

// sigsDoc and sigsEntry are "<file>.sigs" (D1), as the verifier reads it.
type sigsDoc struct {
	Signatures []sigsEntry `json:"signatures"`
}

type sigsEntry struct {
	Alg             string `json:"alg"`
	KeyID           string `json:"key_id"`
	Signature       string `json:"signature"`
	TrustedComment  string `json:"trusted_comment"`
	GlobalSignature string `json:"global_signature"`
}

// verifySigned verifies the signed index, manifest and advisory list
// exactly as clients will (internal/shared/release), with the production keys.
func verifySigned(keys []release.PublicKey, f signedFiles, version string, now func() time.Time) error {
	v, err := release.NewVerifier(keys, release.WithClock(now))
	if err != nil {
		return err
	}
	read := func(p string) ([]byte, []byte, error) {
		data, err := os.ReadFile(p) //nolint:gosec // release files
		if err != nil {
			return nil, nil, err
		}
		sigs, err := os.ReadFile(p + ".sigs") //nolint:gosec // release files
		return data, sigs, err
	}
	iData, iSigs, err := read(f.Index)
	if err != nil {
		return err
	}
	vi, err := v.VerifyIndex(iData, iSigs, release.IndexCheck{Channel: f.Channel})
	if err != nil {
		return err
	}
	mData, mSigs, err := read(f.Manifest)
	if err != nil {
		return err
	}
	if _, err = v.VerifyManifest(mData, mSigs, vi, release.ManifestCheck{Version: version, Installed: "0.0.0"}); err != nil {
		return err
	}
	if f.Advisories == "" {
		return nil
	}
	return verifyAdvisories(v, f.Advisories)
}

// runTool runs an external program with fixed arguments (S-12: values
// after "--" where the program supports it).
func runTool(ctx context.Context, name string, args []string, stdin io.Reader, stdout io.Writer) error {
	return runToolEnv(ctx, name, args, nil, stdin, stdout)
}

// runToolEnv is runTool with an environment (nil: the process's).
func runToolEnv(ctx context.Context, name string, args, env []string, stdin io.Reader, stdout io.Writer) error {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // operator-chosen tool, generated arguments
	cmd.Env = env
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	var stderr bytes.Buffer
	cmd.Stderr = io.MultiWriter(&stderr, os.Stderr)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", filepath.Base(name), firstArg(args), err)
	}
	return nil
}

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}
