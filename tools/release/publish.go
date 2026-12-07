package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
)

// Publish-time decisions of release.yml's publish job (ADR-0041,
// TASK-0326): which release GitHub marks "Latest" (get.halvo.dev/install.sh
// and node.sh redirect to it) and whether the shared advisory list behind
// get.halvo.dev is replaced. Both must never move backwards when an older
// backport or a beta is published.

// decideLatest reports whether version becomes GitHub's "Latest" release:
// only a stable version that is at least the current Latest (currentTag,
// "vX.Y.Z", or "" when no release is marked Latest yet).
func decideLatest(version, currentTag string) (bool, error) {
	if err := checkReleaseVersion(version); err != nil {
		return false, fmt.Errorf("latest: %w", err)
	}
	v, err := release.ParseVersion(version)
	if err != nil {
		return false, fmt.Errorf("latest: version: %w", err)
	}
	if strings.Contains(version, "-") {
		return false, nil // a pre-release is never "Latest"
	}
	if currentTag == "" {
		return true, nil
	}
	cur, ok := strings.CutPrefix(currentTag, "v")
	if !ok {
		return false, fmt.Errorf("latest: current Latest %q is not a version tag", currentTag)
	}
	if err := checkReleaseVersion(cur); err != nil {
		return false, fmt.Errorf("latest: current Latest %q: %w", currentTag, err)
	}
	c, err := release.ParseVersion(cur)
	if err != nil {
		return false, fmt.Errorf("latest: current Latest %q: %w", currentTag, err)
	}
	return v.Compare(c) >= 0, nil
}

// advisoryDecision is the outcome of decideAdvisories.
type advisoryDecision struct {
	Upload bool
	Reason string
}

// decideAdvisories decides whether the verified new advisory list replaces
// the one currently published (cur, nil when none is published yet). The
// new list must verify with v. The current list is replaced only when it is
// missing, does not verify (clients refuse it anyway) or is strictly older
// than the new one; an equal or newer list stays, so a beta or a backport
// never rolls the advisory list back for everyone.
func decideAdvisories(v *release.Verifier, newData, newSigs, curData, curSigs []byte) (advisoryDecision, error) {
	nv, err := v.VerifyRuntimeAdvisories(newData, newSigs, time.Time{})
	if err != nil {
		return advisoryDecision{}, fmt.Errorf("advisories: the new list: %w", err)
	}
	if curData == nil {
		return advisoryDecision{Upload: true, Reason: "no advisory list is published yet"}, nil
	}
	cv, problem := verifyPublished(v, curData, curSigs)
	if cv == nil {
		return advisoryDecision{Upload: true, Reason: "the published advisory list does not verify: " + problem}, nil
	}
	newAt, curAt := nv.List().IssuedAt, cv.List().IssuedAt
	switch {
	case bytes.Equal(newData, curData):
		return advisoryDecision{Reason: "the published advisory list is the same"}, nil
	case newAt.After(curAt):
		return advisoryDecision{Upload: true, Reason: fmt.Sprintf("the new list (issued %s) is newer than the published one (%s)",
			newAt.UTC().Format(time.RFC3339), curAt.UTC().Format(time.RFC3339))}, nil
	default:
		return advisoryDecision{Reason: fmt.Sprintf("the published list (issued %s) is not older than this release's (%s); kept",
			curAt.UTC().Format(time.RFC3339), newAt.UTC().Format(time.RFC3339))}, nil
	}
}

// verifyPublished verifies the published list; a list that does not verify
// is no error here (clients refuse it too), only a reason to replace it.
func verifyPublished(v *release.Verifier, data, sigs []byte) (*release.VerifiedAdvisories, string) {
	va, err := v.VerifyRuntimeAdvisories(data, sigs, time.Time{})
	if err != nil {
		return nil, err.Error()
	}
	return va, ""
}

// runLatest prints "true" or "false" for gh release edit --latest.
func runLatest(args []string, stdout io.Writer) error {
	fs := newFlags("latest")
	version := fs.String("version", "", "version being published")
	current := fs.String("current", "", `tag of the release GitHub marks "Latest" now ("" if none)`)
	if err := fs.Parse(args); err != nil {
		return err
	}
	ok, err := decideLatest(*version, *current)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, ok)
	return err
}

// runAdvisories prints "upload" or "keep" for the advisory list behind
// get.halvo.dev; the reason goes to stderr.
func runAdvisories(args []string, stdout io.Writer) error {
	fs := newFlags("advisories")
	newPath := fs.String("new", "", "the verified advisory list of this release (with .sigs next to it)")
	curPath := fs.String("current", "", "the published advisory list (with .sigs next to it); a missing file means none is published")
	if err := fs.Parse(args); err != nil {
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
	d, err := decideAdvisoriesFiles(v, *newPath, *curPath)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "advisories:", d.Reason)
	word := "keep"
	if d.Upload {
		word = "upload"
	}
	_, err = fmt.Fprintln(stdout, word)
	return err
}

func decideAdvisoriesFiles(v *release.Verifier, newPath, curPath string) (advisoryDecision, error) {
	newData, err := readLimitedFile(newPath, release.MaxAdvisoriesBytes)
	if err != nil {
		return advisoryDecision{}, err
	}
	newSigs, err := readLimitedFile(newPath+".sigs", release.MaxSigsBytes)
	if err != nil {
		return advisoryDecision{}, err
	}
	var curData, curSigs []byte
	if curPath != "" {
		var missing bool
		curData, missing = readPublished(curPath, release.MaxAdvisoriesBytes)
		if missing {
			curData = nil
		} else {
			// A missing or oversized .sigs leaves curSigs empty: the list
			// does not verify below and is replaced.
			curSigs, _ = readPublished(curPath+".sigs", release.MaxSigsBytes)
		}
	}
	return decideAdvisories(v, newData, newSigs, curData, curSigs)
}

// readPublished reads a downloaded file of the channels release. missing
// is true when it does not exist. An unreadable or oversized file yields
// empty, non-nil data, which never verifies (clients refuse it too).
func readPublished(p string, limit int64) (data []byte, missing bool) {
	data, err := readLimitedFile(p, limit)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, true
	case err != nil:
		return []byte{}, false
	}
	return data, false
}
