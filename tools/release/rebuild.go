package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
)

// The rebuild half of D6 step 2 (TASK-0337 AC-01): `release rebuild` runs
// the tag's build code (pnpm, Vite, go build) and must therefore run in
// another context than `release sign`, which never sees build code: in a
// container, a VM or at least another macOS user than the signing user
// (docs/release.md). It writes the rebuild report; sign accepts the report
// only for exactly the bytes it downloaded and checked itself.

// reportSchema names the report format.
const reportSchema = "halvo-rebuild-report/1"

// maxReportBytes bounds the report sign reads (S-07).
const maxReportBytes = 1 << 20

// rebuildReport is what `release rebuild` proved: the draft with these
// checked bytes equals the local rebuild of the tag's commit, and the
// tag's halvo and halvod report exactly these key IDs and no test keys.
type rebuildReport struct {
	Schema           string            `json:"schema"`
	Version          string            `json:"version"`
	Repo             string            `json:"repo"`
	Commit           string            `json:"commit"`
	SourceDir        string            `json:"source_dir"` // the tree the build code ran in
	SourceDateEpoch  int64             `json:"source_date_epoch"`
	ManifestSHA256   string            `json:"manifest_sha256"`
	IndexSHA256      string            `json:"index_sha256"`
	AdvisoriesSHA256 string            `json:"advisories_sha256"`
	Artifacts        map[string]string `json:"artifacts"` // name → SHA-256, every one compared with the rebuild (image SBOMs with their image)
	Binaries         map[string]string `json:"binaries"`  // "<arch>/<binary>" → SHA-256
	Images           map[string]string `json:"images"`    // artifact → manifest digest
	KeyIDs           []string          `json:"key_ids"`
	CreatedAt        time.Time         `json:"created_at"`
}

func runRebuild(ctx context.Context, args []string, stdout io.Writer) error {
	fs := newFlags("rebuild")
	o := signOptions{Now: time.Now, Stdout: stdout}
	fs.StringVar(&o.Version, "version", "", "release version (SemVer without a leading v)")
	fs.StringVar(&o.Repo, "repo", "", "GitHub repository owner/name")
	pubkeys := fs.String("pubkeys", "", "comma-separated production minisign public key files")
	fs.StringVar(&o.Work, "work", "", "working directory (default: a new temporary directory)")
	fs.StringVar(&o.Report, "report", "", "where to write the rebuild report (default: <work>/rebuild-report.json)")
	fs.StringVar(&o.Src, "src", "", "source checkout of the tag (default: a git worktree of -repo-dir at the tag)")
	fs.StringVar(&o.RepoDir, "repo-dir", "../..", "local clone used for the worktree")
	fs.StringVar(&o.BackupBinaries, "backup-binaries", "", "directory with linux_<arch>/ backup executables (default: fetch and verify them)")
	fs.BoolVar(&o.WebUI, "webui", true, "build the SPA in the rebuild")
	fs.StringVar(&o.GH, "gh", "gh", "gh executable")
	fs.StringVar(&o.Cosign, "cosign", "cosign", "cosign executable")
	if err := fs.Parse(args); err != nil {
		return err
	}
	o.PubKeys = splitList(*pubkeys)
	return rebuild(ctx, o)
}

// rebuild downloads and checks the draft, rebuilds the whole release from
// the tag and refuses any difference (D32, review F1), checks the key IDs
// of a host build of the tag, and writes the rebuild report. It never
// reads a secret key.
func rebuild(ctx context.Context, o signOptions) error {
	keys, err := checkCommon(&o, "rebuild")
	if err != nil {
		return err
	}
	if o.Report == "" {
		o.Report = filepath.Join(o.Work, "rebuild-report.json")
	}
	tag := "v" + o.Version
	draft := filepath.Join(o.Work, "draft")
	cd, err := fetchAndCheckDraft(ctx, o, runTool, tag, draft)
	if err != nil {
		return err
	}
	src, cleanup, err := tagSource(ctx, o, tag)
	if err != nil {
		return err
	}
	defer cleanup()
	commit, err := gitOutput(ctx, src, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	// From here on build code of the tag (pnpm, Vite and their plugins)
	// runs; nothing below trusts a draft file it does not re-hash against
	// the in-memory manifest.
	summary, err := rebuildAndCompare(ctx, o, src, draft, cd.Manifest)
	if err != nil {
		return err
	}
	ids, err := checkHostKeyIDs(ctx, o, src, keys)
	if err != nil {
		return err
	}
	rep := rebuildReport{
		Schema: reportSchema, Version: o.Version, Repo: o.Repo, Commit: commit, SourceDir: src, SourceDateEpoch: summary.Epoch.Unix(),
		ManifestSHA256: sha256Hex(cd.ManifestBytes), IndexSHA256: sha256Hex(cd.IndexBytes), AdvisoriesSHA256: sha256Hex(cd.AdvisoriesBytes),
		Artifacts: map[string]string{}, Binaries: summary.Binaries, Images: summary.Images, KeyIDs: sortedCopy(ids), CreatedAt: o.Now().UTC(),
	}
	for _, a := range cd.Manifest.Artifacts {
		rep.Artifacts[a.Name] = a.SHA256
	}
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(o.Report, append(data, '\n'), 0o644); err != nil { //nolint:gosec // public facts about a public draft
		return err
	}
	_, _ = fmt.Fprintf(o.Stdout, "the draft of %s equals the rebuild of %s; key IDs %s\nrebuild report: %s\nnext: hand the report to the signing user and run `task release:sign` there (docs/release.md)\n",
		tag, commit, strings.Join(rep.KeyIDs, ", "), o.Report)
	return nil
}

func sortedCopy(s []string) []string {
	c := slices.Clone(s)
	slices.Sort(c)
	return c
}

// readReport reads a rebuild report strictly (bounded, no unknown field,
// one document).
func readReport(p string) (*rebuildReport, error) {
	data, err := readLimitedFile(p, maxReportBytes)
	if err != nil {
		return nil, fmt.Errorf("sign: rebuild report: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var r rebuildReport
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("sign: rebuild report: %w", err)
	}
	if dec.More() {
		return nil, errors.New("sign: rebuild report: trailing data")
	}
	if r.Schema != reportSchema {
		return nil, fmt.Errorf("sign: rebuild report has schema %q, want %q", r.Schema, reportSchema)
	}
	return &r, nil
}

// checkReport binds the rebuild report to what sign checked itself
// (TASK-0337 AC-01): version, repository, the tag's commit and commit
// time (read with the pinned git, nothing built), the SHA-256 of the
// in-memory manifest, index and advisory list, every artifact, the
// binaries and image digests sign reads from the draft itself, and the
// production key IDs. Each draft binary's build information must also be
// a release build (no tags, so no halvo_testkeys; no cgo; trimmed; the
// tag's Go release), read without running it. It returns the summary sign
// shows.
func checkReport(ctx context.Context, o signOptions, pins *toolPins, tag, draft string, cd *checkedDraft, keys []release.PublicKey) (rebuildSummary, error) {
	var sum rebuildSummary
	rep, err := readReport(o.Report)
	if err != nil {
		return sum, err
	}
	if !o.trustAnyTool {
		if err := checkSignerLocation(rep.SourceDir); err != nil {
			return sum, err
		}
	}
	git := func(args ...string) (string, error) {
		return pins.pinnedOutput(ctx, o.Git, slices.Concat([]string{"-C", o.RepoDir}, gitSafeArgs, args)...)
	}
	commit, err := git("rev-parse", "--verify", "--end-of-options", tag+"^{commit}")
	if err != nil {
		return sum, fmt.Errorf("sign: -repo-dir has no tag %s: %w", tag, err)
	}
	epochText, err := git("log", "-1", "--format=%ct", commit)
	if err != nil {
		return sum, err
	}
	epoch, err := strconv.ParseInt(epochText, 10, 64)
	if err != nil {
		return sum, fmt.Errorf("sign: commit time %q: %w", epochText, err)
	}
	goMod, err := git("cat-file", "blob", commit+":go.mod")
	if err != nil {
		return sum, err
	}
	modPath := filepath.Join(o.Work, "tag-go.mod")
	if err := os.WriteFile(modPath, []byte(goMod+"\n"), 0o600); err != nil {
		return sum, err
	}
	toolchain, err := goToolchain(modPath)
	if err != nil {
		return sum, err
	}
	wantArts := map[string]string{}
	for _, a := range cd.Manifest.Artifacts {
		wantArts[a.Name] = a.SHA256
	}
	mismatch := func(what string) error {
		return fmt.Errorf("sign: the rebuild report's %s does not match what sign checked: rebuild again (refusing to sign)", what)
	}
	switch {
	case rep.Version != o.Version:
		return sum, mismatch("version")
	case rep.Repo != o.Repo:
		return sum, mismatch("repository")
	case rep.Commit != commit:
		return sum, mismatch("commit (not the tag's)")
	case rep.SourceDateEpoch != epoch:
		return sum, mismatch("SOURCE_DATE_EPOCH")
	case rep.ManifestSHA256 != sha256Hex(cd.ManifestBytes):
		return sum, mismatch("manifest SHA-256")
	case rep.IndexSHA256 != sha256Hex(cd.IndexBytes):
		return sum, mismatch("channel index SHA-256")
	case rep.AdvisoriesSHA256 != sha256Hex(cd.AdvisoriesBytes):
		return sum, mismatch("advisory list SHA-256")
	case !maps.Equal(rep.Artifacts, wantArts):
		return sum, mismatch("artifact list")
	case !slices.Equal(sortedCopy(rep.KeyIDs), sortedCopy(keyIDStrings(keys))):
		return sum, mismatch("key IDs (not the production key IDs of -pubkeys)")
	}
	sum.Epoch = time.Unix(epoch, 0).UTC()
	sum.Binaries, sum.Images = map[string]string{}, map[string]string{}
	for _, a := range cd.Manifest.Artifacts {
		switch a.Kind {
		case release.KindBinary:
			copies, err := binaryCopies(filepath.Join(draft, a.Name), a)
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
	if !maps.Equal(rep.Binaries, sum.Binaries) {
		return sum, mismatch("binary hashes")
	}
	if !maps.Equal(rep.Images, sum.Images) {
		return sum, mismatch("image digests")
	}
	return sum, nil
}

// checkSignerLocation refuses to sign when the running release binary or
// the working directory lies in a tree where build code ran (coordinator
// decision on TASK-0337 AC-01): inside the rebuild report's source tree, or
// in a checkout with installed npm packages (node_modules), which only a
// pnpm install creates. The signing user's clone is only read with git and
// builds tools/release with go build.
func checkSignerLocation(sourceDir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	return checkSignerPaths(map[string]string{"the release binary": exe, "the working directory": cwd}, sourceDir)
}

func checkSignerPaths(paths map[string]string, sourceDir string) error {
	if sourceDir != "" {
		if r, err := filepath.EvalSymlinks(sourceDir); err == nil {
			sourceDir = r
		}
	}
	for what, p := range paths {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = r
		}
		if sourceDir != "" && within(p, filepath.Clean(sourceDir)) {
			return fmt.Errorf("sign: %s (%s) lies in the rebuild tree %s: run sign from the signing user's own checkout with a tools/release binary built there (docs/release.md)", what, p, sourceDir)
		}
		for dir := p; ; dir = filepath.Dir(dir) {
			if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
				for _, nm := range []string{"node_modules", filepath.Join("web", "app", "node_modules")} {
					if _, err := os.Lstat(filepath.Join(dir, nm)); err == nil {
						return fmt.Errorf("sign: %s (%s) lies in %s, which holds %s: build code ran in that tree; sign from a clean checkout (docs/release.md)", what, p, dir, nm)
					}
				}
				break
			}
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	return nil
}

// within reports whether p is dir or below it (both clean and absolute).
func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
