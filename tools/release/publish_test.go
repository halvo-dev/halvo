package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// S2 (TASK-0326 review): only a stable release that is at least the
// current "Latest" becomes Latest, so get.halvo.dev/install.sh never moves
// back to an older installer when a backport is published.
// Task: TASK-0326 AC-03
func TestDecideLatest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		version, current string
		want             bool
	}{
		{"1.0.0", "", true},
		{"1.2.0", "v1.1.9", true},
		{"1.2.0", "v1.2.0", true}, // re-publishing the same version
		{"1.10.0", "v1.9.3", true},
		{"2.0.0", "v1.99.99", true},
		{"1.1.5", "v1.2.0", false}, // backport
		{"1.2.0", "v1.10.0", false},
		{"1.3.0-beta.1", "v1.2.0", false},
		{"1.3.0-beta.1", "", false},
	} {
		got, err := decideLatest(tc.version, tc.current)
		if err != nil || got != tc.want {
			t.Errorf("decideLatest(%q, %q) = %v, %v; want %v", tc.version, tc.current, got, err, tc.want)
		}
	}
	for _, tc := range [][2]string{{"1.2", ""}, {"v1.2.0", ""}, {"1.2.0", "channels"}, {"1.2.0", "1.1.0"}, {"1.2.0", "vx"}} {
		if _, err := decideLatest(tc[0], tc[1]); err == nil {
			t.Errorf("decideLatest(%q, %q) accepted", tc[0], tc[1])
		}
	}
}

func advisoryList(t *testing.T, k *releasetest.Key, issued time.Time) (data, sigs []byte) {
	t.Helper()
	l := release.RuntimeAdvisories{Schema: 1, IssuedAt: issued, ExpiresAt: issued.Add(30 * 24 * time.Hour), Advisories: []release.RuntimeAdvisory{}}
	data = releasetest.Marshal(l)
	return data, k.Sign(data)
}

// S1 (TASK-0326 review): a publish replaces the shared advisory list behind
// get.halvo.dev only when the published one is missing, does not verify or
// is strictly older; a beta or backport carrying an older list keeps the
// newer one.
// Task: TASK-0326 AC-03
func TestDecideAdvisories(t *testing.T) {
	t.Parallel()
	k := releasetest.NewKey(t)
	other := releasetest.NewKey(t)
	v, err := release.NewVerifier([]release.PublicKey{k.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	newData, newSigs := advisoryList(t, k, now.Add(-time.Hour))
	olderData, olderSigs := advisoryList(t, k, now.Add(-48*time.Hour))
	newerData, newerSigs := advisoryList(t, k, now.Add(-time.Minute))
	foreignData, foreignSigs := advisoryList(t, other, now.Add(-72*time.Hour))
	for name, tc := range map[string]struct {
		cur, curSigs []byte
		upload       bool
	}{
		"none published":         {nil, nil, true},
		"published is older":     {olderData, olderSigs, true},
		"published is newer":     {newerData, newerSigs, false},
		"published is the same":  {newData, newSigs, false},
		"published unsigned":     {olderData, nil, true},
		"published by other key": {foreignData, foreignSigs, true},
		"published is garbage":   {[]byte("{"), olderSigs, true},
	} {
		d, err := decideAdvisories(v, newData, newSigs, tc.cur, tc.curSigs)
		if err != nil || d.Upload != tc.upload || d.Reason == "" {
			t.Errorf("%s: %+v, %v; want upload %v", name, d, err, tc.upload)
		}
	}
	// The same issued_at with other content keeps the published list.
	sameTime := releasetest.Marshal(release.RuntimeAdvisories{Schema: 1, IssuedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour), Advisories: []release.RuntimeAdvisory{}})
	if d, err := decideAdvisories(v, newData, newSigs, sameTime, k.Sign(sameTime)); err != nil || d.Upload {
		t.Errorf("same issued_at, other content: %+v, %v", d, err)
	}
	// The new list must verify.
	if _, err := decideAdvisories(v, newData, olderSigs, nil, nil); err == nil {
		t.Error("an unverified new list was accepted")
	}
	if _, err := decideAdvisories(v, foreignData, foreignSigs, nil, nil); err == nil {
		t.Error("a new list by another key was accepted")
	}

	// Files: a missing published list uploads; an oversized one too.
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	np := write("new.json", newData)
	write("new.json.sigs", newSigs)
	if d, err := decideAdvisoriesFiles(v, np, filepath.Join(dir, "missing.json")); err != nil || !d.Upload {
		t.Errorf("missing published list: %+v, %v", d, err)
	}
	cp := write("cur.json", newerData)
	write("cur.json.sigs", newerSigs)
	if d, err := decideAdvisoriesFiles(v, np, cp); err != nil || d.Upload {
		t.Errorf("newer published list: %+v, %v", d, err)
	}
	big := write("big.json", []byte(strings.Repeat(" ", release.MaxAdvisoriesBytes+1)))
	if d, err := decideAdvisoriesFiles(v, np, big); err != nil || !d.Upload {
		t.Errorf("oversized published list: %+v, %v", d, err)
	}
}
