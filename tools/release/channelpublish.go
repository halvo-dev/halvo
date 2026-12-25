package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
)

type publicationPair struct {
	Data, Sigs []byte
}

// The caller holds release.yml's global publication lock across this
// entire interface, including Latest and the final readback. A process
// mutex cannot serialize separate GitHub Actions runners.
type publicationTransport interface {
	Read(context.Context, string) (publicationPair, error)
	MakePublic(context.Context) error
	Upload(context.Context, string, publicationPair) error
	Retain(string, publicationPair) error
}

// Current documents may have expired while Jonas was offline. Authenticate
// and validate them anyway: expiry must never erase their high-water mark.
// Candidates still pass the normal client verifier, including freshness.
func publishedIndex(v *release.Verifier, p publicationPair, channel string) (*release.ChannelIndex, error) {
	if _, err := v.VerifySigned(p.Data, p.Sigs, release.MaxIndexBytes); err != nil {
		return nil, err
	}
	idx, err := release.ParseChannelIndex(p.Data)
	if err != nil {
		return nil, err
	}
	if idx.Channel != channel {
		return nil, errors.New("published index has the wrong channel")
	}
	return idx, nil
}

func decideChannel(v *release.Verifier, candidate, current publicationPair, channel string) (bool, error) {
	nv, err := v.VerifyIndex(candidate.Data, candidate.Sigs, release.IndexCheck{Channel: channel})
	if err != nil {
		return false, fmt.Errorf("candidate index: %w", err)
	}
	if current.Data == nil {
		return true, nil
	}
	cur, err := publishedIndex(v, current, channel)
	if err != nil {
		return false, fmt.Errorf("published index: %w", err)
	}
	next := nv.Index()
	if bytes.Equal(candidate.Data, current.Data) {
		return false, nil
	}
	if !next.IssuedAt.After(cur.IssuedAt) {
		return false, errors.New("candidate index is older or has different content at equal issued_at; Jonas must re-sign a fresh index")
	}
	latest, err := release.ParseVersion(next.Latest)
	if err != nil {
		return false, err
	}
	// Retain the authenticated history and manifest bindings, not just Latest.
	// A recently signed stale draft must not drop a concurrently added release.
	for _, r := range cur.Releases {
		old, err := release.ParseVersion(r.Version)
		if err != nil {
			return false, err
		}
		kept, ok := next.Lookup(r.Version)
		if old.Compare(latest) > 0 || !ok || kept.ManifestSHA256 != r.ManifestSHA256 {
			return false, fmt.Errorf("candidate index drops or changes published release %s; Jonas must re-sign a fresh index", r.Version)
		}
	}
	return true, nil
}

func decideSharedAdvisories(v *release.Verifier, candidate, current publicationPair) (bool, error) {
	next, err := v.VerifyRuntimeAdvisories(candidate.Data, candidate.Sigs, time.Time{})
	if err != nil {
		return false, fmt.Errorf("candidate advisories: %w", err)
	}
	if current.Data == nil {
		return true, nil
	}
	if _, err := v.VerifySigned(current.Data, current.Sigs, release.MaxAdvisoriesBytes); err != nil {
		return false, fmt.Errorf("published advisories: %w", err)
	}
	cur, err := release.ParseRuntimeAdvisories(current.Data)
	if err != nil {
		return false, fmt.Errorf("published advisories: %w", err)
	}
	// Equal timestamps with different bytes are deliberately kept too. A
	// beta/backport must not replace the global list on ambiguous ordering.
	return !bytes.Equal(candidate.Data, current.Data) && next.List().IssuedAt.After(cur.IssuedAt), nil
}

func publishChannel(ctx context.Context, tr publicationTransport, v *release.Verifier, channel string, index, advisories publicationPair, stdout io.Writer) error {
	indexName := channel + ".json"
	curIndex, err := tr.Read(ctx, indexName)
	if err != nil {
		return err
	}
	curAdv, err := tr.Read(ctx, "advisories-runtime.json")
	if err != nil {
		return err
	}
	indexUpload, err := decideChannel(v, index, curIndex, channel)
	if err != nil {
		return err
	}
	advUpload, err := decideSharedAdvisories(v, advisories, curAdv)
	if err != nil {
		return err
	}
	// All checks precede any shared mutation, including GitHub's Latest.
	if err := tr.MakePublic(ctx); err != nil {
		return err
	}
	for _, f := range []struct {
		name          string
		next, current publicationPair
		upload        bool
	}{
		{indexName, index, curIndex, indexUpload},
		{"advisories-runtime.json", advisories, curAdv, advUpload},
	} {
		expected := f.current
		decision := "keep (same index, or same/newer advisories including equal-time conflicts)"
		if f.upload {
			expected = f.next
			decision = "upload"
			// GitHub has no atomic pair replacement. During this interval
			// clients fail closed; the lock prevents another writer interleaving.
			if err := tr.Upload(ctx, f.name, expected); err != nil {
				return fmt.Errorf("upload %s: %w", f.name, err)
			}
		} else if err := tr.Retain(f.name, expected); err != nil {
			return fmt.Errorf("retain %s for readback repair: %w", f.name, err)
		}
		got, err := tr.Read(ctx, f.name)
		if err != nil {
			return fmt.Errorf("readback %s: %w", f.name, err)
		}
		if !bytes.Equal(got.Data, expected.Data) || !bytes.Equal(got.Sigs, expected.Sigs) {
			return fmt.Errorf("readback %s differs from the selected signed pair", f.name)
		}
		if f.name == indexName {
			_, err = publishedIndex(v, got, channel)
		} else {
			_, err = v.VerifySigned(got.Data, got.Sigs, release.MaxAdvisoriesBytes)
		}
		if err != nil {
			return fmt.Errorf("readback %s does not verify: %w", f.name, err)
		}
		if _, err := fmt.Fprintf(stdout, "%s: %s; readback verified\n", f.name, decision); err != nil {
			return err
		}
	}
	return nil
}

type ghPublication struct {
	// notes is the file with the published body: the validated
	// docs/release/notes/<version>.md with absolute links. It replaces the
	// draft's internal signing text (TASK-0516).
	repo, version, target, work, notes string
	channelsExist                      bool
	assets                             map[string]bool
	repairs                            []string
	run                                func(context.Context, ...string) ([]byte, error)
}

func (g *ghPublication) Read(ctx context.Context, name string) (publicationPair, error) {
	data, sigs := g.assets[name], g.assets[name+".sigs"]
	if !data && !sigs {
		return publicationPair{}, nil
	}
	if !data || !sigs {
		return publicationPair{}, fmt.Errorf("published %s pair is incomplete; restore the last verified pair before retrying", name)
	}
	dir, err := os.MkdirTemp(g.work, "read-")
	if err != nil {
		return publicationPair{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if _, err := g.run(ctx, "release", "download", "channels", "--repo", g.repo, "--dir", dir, "--pattern", name, "--pattern", name+".sigs"); err != nil {
		return publicationPair{}, err
	}
	limit := int64(release.MaxIndexBytes)
	if name == "advisories-runtime.json" {
		limit = release.MaxAdvisoriesBytes
	}
	return readPublicationPair(filepath.Join(dir, name), limit)
}

func (g *ghPublication) MakePublic(ctx context.Context) error {
	// Use the full published release list, not error-message matching: an
	// API/authentication failure must never mean "no Latest" or "no channels".
	b, err := g.run(ctx, "release", "list", "--repo", g.repo, "--limit", "1000", "--json", "tagName,isLatest")
	if err != nil {
		return err
	}
	var releases []struct {
		TagName  string
		IsLatest bool
	}
	if err := json.Unmarshal(b, &releases); err != nil {
		return err
	}
	if len(releases) >= 1000 {
		return errors.New("release list reached its limit; refusing an incomplete Latest decision")
	}
	current := ""
	for _, r := range releases {
		if r.IsLatest {
			current = r.TagName
		}
	}
	latest, err := decideLatest(g.version, current)
	if err != nil {
		return err
	}
	if g.notes == "" {
		return errors.New("publish-channel: no release notes; the draft body is never published")
	}
	if _, err := g.run(ctx, "release", "edit", "v"+g.version, "--repo", g.repo, "--notes-file", g.notes, "--draft=false", fmt.Sprintf("--latest=%t", latest)); err != nil {
		return err
	}
	if !g.channelsExist {
		_, err = g.run(ctx, "release", "create", "channels", "--repo", g.repo, "--target", g.target, "--prerelease", "--latest=false", "--title", "Halvo channel indexes", "--notes", "Signed channel indexes and runtime advisories behind https://get.halvo.dev (ADR-0041).")
	}
	return err
}

func (g *ghPublication) Upload(ctx context.Context, name string, pair publicationPair) error {
	if err := g.Retain(name, pair); err != nil {
		return err
	}
	p := filepath.Join(g.work, name)
	if _, err := g.run(ctx, "release", "upload", "channels", "--repo", g.repo, "--clobber", "--", p); err != nil {
		return err
	}
	if _, err := g.run(ctx, "release", "upload", "channels", "--repo", g.repo, "--clobber", "--", p+".sigs"); err != nil {
		return err
	}
	g.assets[name] = true
	g.assets[name+".sigs"] = true
	return nil
}

func (g *ghPublication) Retain(name string, pair publicationPair) error {
	p := filepath.Join(g.work, name)
	// Retain both halves before the first network write, including when that
	// very first write fails or the job cannot finish the signature upload.
	if err := os.WriteFile(p, pair.Data, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(p+".sigs", pair.Sigs, 0o600); err != nil {
		return err
	}
	quote := func(path string) string { return "'" + strings.ReplaceAll(path, "'", "'\\''") + "'" }
	g.repairs = append(g.repairs, fmt.Sprintf("gh release upload channels --repo %s --clobber -- %s && gh release upload channels --repo %s --clobber -- %s", g.repo, quote(p), g.repo, quote(p+".sigs")))
	return nil
}

func readPublicationPair(path string, limit int64) (publicationPair, error) {
	data, err := readLimitedFile(path, limit)
	if err != nil {
		return publicationPair{}, err
	}
	sigs, err := readLimitedFile(path+".sigs", release.MaxSigsBytes)
	return publicationPair{data, sigs}, err
}

func runPublishChannel(ctx context.Context, args []string, stdout io.Writer) error {
	fs := newFlags("publish-channel")
	version := fs.String("version", "", "verified release version")
	repo := fs.String("repo", "", "GitHub owner/name")
	dir := fs.String("dir", "../../dist", "verified download layout")
	target := fs.String("target", "", "tag commit for the channels release (required on first publication)")
	notes := fs.String("notes", "", "docs/release/notes/<version>.md, published as the release body")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkReleaseVersion(*version); err != nil {
		return err
	}
	// Validate before any network call: a release is never published with
	// the draft body or unwritten notes.
	if *notes == "" {
		return errors.New("publish-channel: -notes docs/release/notes/<version>.md is required")
	}
	text, err := readReleaseNotes(*notes, *version)
	if err != nil {
		return err
	}
	if !repoName.MatchString(*repo) || strings.Contains(*repo, "..") {
		return errors.New("publish-channel: -repo owner/name is required")
	}
	body, err := releaseBody(string(text), *repo, *version)
	if err != nil {
		return err
	}
	channel := channelOf(*version)
	index, err := readPublicationPair(filepath.Join(*dir, "channels", channel+".json"), release.MaxIndexBytes)
	if err != nil {
		return err
	}
	adv, err := readPublicationPair(filepath.Join(*dir, "advisories", "runtime.json"), release.MaxAdvisoriesBytes)
	if err != nil {
		return err
	}
	keys, err := sourceKeys()
	if err != nil {
		return err
	}
	v, err := release.NewVerifier(keys)
	if err != nil {
		return err
	}
	// All checks precede any shared mutation (publishChannel).
	scripts, err := filepath.Abs(releaseDir(*dir, *version))
	if err != nil {
		return err
	}
	if err := verifyChannelScripts(v, scripts); err != nil {
		return err
	}
	repairBase, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp(repairBase, "publication-repair-")
	if err != nil {
		return err
	}
	notesPath := filepath.Join(work, "release-body.md")
	if err := os.WriteFile(notesPath, []byte(body), 0o600); err != nil {
		_ = os.RemoveAll(work)
		return err
	}
	g := &ghPublication{repo: *repo, version: *version, target: *target, work: work, notes: notesPath, assets: make(map[string]bool)}
	g.run = func(ctx context.Context, args ...string) ([]byte, error) {
		var output bytes.Buffer
		err := runTool(ctx, "gh", args, nil, &output)
		return output.Bytes(), err
	}
	// A successful list query distinguishes absence from transport failures.
	b, err := g.run(ctx, "release", "list", "--repo", *repo, "--limit", "1000", "--json", "tagName,isDraft")
	if err != nil {
		_ = os.RemoveAll(work)
		return err
	}
	var releases []githubRelease
	if err := json.Unmarshal(b, &releases); err != nil {
		_ = os.RemoveAll(work)
		return err
	}
	if len(releases) >= 1000 {
		_ = os.RemoveAll(work)
		return errors.New("release list reached its limit")
	}
	newest, err := newestRelease(*version, releases)
	if err != nil {
		_ = os.RemoveAll(work)
		return err
	}
	for _, r := range releases {
		if r.TagName == "channels" {
			g.channelsExist = true
		}
	}
	if g.channelsExist {
		b, err = g.run(ctx, "release", "view", "channels", "--repo", *repo, "--json", "assets")
		var info struct{ Assets []struct{ Name string } }
		if err == nil {
			err = json.Unmarshal(b, &info)
		}
		if err != nil {
			_ = os.RemoveAll(work)
			return err
		}
		for _, a := range info.Assets {
			g.assets[a.Name] = true
		}
	} else if *target == "" {
		_ = os.RemoveAll(work)
		return errors.New("first publication requires -target")
	}
	err = publishChannel(ctx, g, v, channel, index, adv, stdout)
	if err == nil {
		if newest {
			// The index is published: a failure here needs no repair of the
			// signed pairs, only another run of the job.
			if err := g.UploadScripts(ctx, v, scripts, stdout); err != nil {
				_ = os.RemoveAll(work)
				return fmt.Errorf("the release and its index are published, the scripts of the channels release are not; retry the job: %w", err)
			}
		} else if _, err := fmt.Fprintln(stdout, "install.sh, node.sh: keep (a newer version is published)"); err != nil {
			return err
		}
		return os.RemoveAll(work)
	}
	// Preserve only signed public metadata for repair. Never guess which half
	// survived a failed upload; restore a reviewed, matching pair under the lock.
	if len(g.repairs) == 0 {
		_ = os.RemoveAll(work)
		return fmt.Errorf("%w; no pair uploads attempted; restore any damaged published pair from the last verified copy under the release-shared-publication lock (docs/release.md)", err)
	}
	return fmt.Errorf("%w; publication stopped: repair under the release-shared-publication lock (docs/release.md), then retry the job; retained signed pairs in %s; repair commands: %s", err, work, strings.Join(g.repairs, " ; "))
}
