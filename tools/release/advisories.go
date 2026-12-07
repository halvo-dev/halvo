package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
)

// The runtime advisory list (SPEC-0012 D54, S-14, ADR-0030) ships with
// every release next to the channel index:
//
//	<out>/advisories/runtime.json(.sigs)
//
// Its source is deploy/advisories/runtime.json in the tagged tree (schema
// and advisories only); assemble stamps issued_at and expires_at like the
// index. The draft carries it as releases/<version>/advisories-runtime.json
// (as channel-<channel>.json for the index), so release.yml uploads it with
// every other file; the publish job moves it back into the layout.
const (
	advisoriesSource    = "deploy/advisories/runtime.json"
	draftAdvisoriesName = "advisories-runtime.json"
)

func advisoriesPath(out string) string {
	return filepath.Join(out, filepath.FromSlash(release.AdvisoriesPath))
}

// advisoriesSourceDoc is deploy/advisories/runtime.json.
type advisoriesSourceDoc struct {
	Schema     int                       `json:"schema"`
	Advisories []release.RuntimeAdvisory `json:"advisories"`
}

// writeAdvisories stamps the source list with issued_at = now and
// expires_at = now + validity (at most 30 days), validates it exactly as
// clients will and writes the layout file and the draft copy.
func writeAdvisories(src, out, version string, now time.Time, validity time.Duration) (string, error) {
	if validity <= 0 || validity > release.MaxAdvisoriesValidity {
		validity = release.MaxAdvisoriesValidity
	}
	raw, err := readLimitedFile(filepath.Join(src, advisoriesSource), release.MaxAdvisoriesBytes)
	if err != nil {
		return "", fmt.Errorf("advisories: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var doc advisoriesSourceDoc
	if err := dec.Decode(&doc); err != nil {
		return "", fmt.Errorf("advisories: %s: %w", advisoriesSource, err)
	}
	issued := now.UTC().Truncate(time.Second)
	list := release.RuntimeAdvisories{Schema: doc.Schema, IssuedAt: issued, ExpiresAt: issued.Add(validity), Advisories: doc.Advisories}
	if list.Advisories == nil {
		list.Advisories = []release.RuntimeAdvisory{}
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	if _, err := release.ParseRuntimeAdvisories(data); err != nil {
		return "", fmt.Errorf("advisories: %s: %w", advisoriesSource, err)
	}
	p := advisoriesPath(out)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // public download layout
		return "", err
	}
	if err := os.WriteFile(p, data, 0o644); err != nil { //nolint:gosec // public download file
		return "", err
	}
	if err := os.WriteFile(filepath.Join(releaseDir(out, version), draftAdvisoriesName), data, 0o644); err != nil { //nolint:gosec // public download file
		return "", err
	}
	return p, nil
}

// checkDraftAdvisories parses the draft's advisory list and refuses an
// expired one or one issued in the future (what clients refuse or flag).
func checkDraftAdvisories(data []byte, now time.Time) error {
	l, err := release.ParseRuntimeAdvisories(data)
	if err != nil {
		return fmt.Errorf("draft advisory list: %w", err)
	}
	switch {
	case !now.Before(l.ExpiresAt):
		return fmt.Errorf("draft advisory list expired at %s: rebuild the draft", l.ExpiresAt.Format(time.RFC3339))
	case l.IssuedAt.After(now.Add(release.MaxIndexClockSkew)):
		return errors.New("draft advisory list is issued in the future")
	}
	return nil
}

// verifyAdvisories verifies a signed advisory list with the release keys
// exactly as halvod does; an outdated list is refused here (a release never
// publishes one).
func verifyAdvisories(v *release.Verifier, p string) error {
	data, err := readLimitedFile(p, release.MaxAdvisoriesBytes)
	if err != nil {
		return err
	}
	sigs, err := readLimitedFile(p+".sigs", release.MaxSigsBytes)
	if err != nil {
		return err
	}
	va, err := v.VerifyRuntimeAdvisories(data, sigs, time.Time{})
	if err != nil {
		return fmt.Errorf("advisory list: %w", err)
	}
	if va.Outdated() {
		return errors.New("advisory list: expired")
	}
	return nil
}
