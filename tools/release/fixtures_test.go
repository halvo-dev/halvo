package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/halvo/halvo/internal/shared/binaries"
)

// Rebuild/compression cases can otherwise allocate one zstd encoder per
// CPU at once. Allow four independent cases while bounding that footprint:
// with GOMAXPROCS=4 the peak stays at 0.8 GiB, the same as with two.
var fixtureWorkSlots = make(chan struct{}, 4)

func parallelFixtureTest(t *testing.T) {
	t.Helper()
	t.Parallel()
	fixtureWorkSlots <- struct{}{}
	t.Cleanup(func() { <-fixtureWorkSlots })
}

// Reusing the throwaway fixture key makes the fixture source and its
// binaries identical. Every caller gets separate key objects and files;
// foreign-key tests still generate unrelated keys with newFakeKey.
type fixtureKeySeed struct {
	seed [32]byte
	id   [8]byte
}

var fixtureKeyMaterial = sync.OnceValues(func() (fixtureKeySeed, error) {
	var material fixtureKeySeed
	if _, err := rand.Read(material.seed[:]); err != nil {
		return material, err
	}
	_, err := rand.Read(material.id[:])
	return material, err
})

func newFixtureKey(t *testing.T) fakeKey {
	t.Helper()
	material, err := fixtureKeyMaterial()
	if err != nil {
		t.Fatal(err)
	}
	return fakeKeyFromSeed(t, material.seed, material.id)
}

type cachedRelease struct {
	src, out, rebuilt string
}

type fixtureID struct {
	version, keyIDs           string
	testKeys, scripts, backup bool
}

// Templates live until TestMain cleanup, never in the first caller's
// TempDir. Nothing returns a writable template path to a test. The mutex
// also bounds expensive fixture initialization during parallel subtests.
var fixtureCache = struct {
	sync.Mutex
	root     string
	releases map[fixtureID]*cachedRelease
}{releases: make(map[fixtureID]*cachedRelease)}

func releaseFixtureID(version string, fo fixtureOptions, backup bool) fixtureID {
	return fixtureID{version, fmt.Sprintf("%q", fo.KeyIDs), fo.TestKeys, fo.Scripts, backup}
}

func copyFixtureDir(t *testing.T, from string) string {
	t.Helper()
	to := t.TempDir()
	if err := copyTree(from, to); err != nil {
		t.Fatal(err)
	}
	return to
}

// cachedFixtureRelease builds each distinct two-architecture release once
// with the production builder, compression and defaults. It returns full
// copies, never hardlinks, so mutations cannot affect another test.
func cachedFixtureRelease(t *testing.T, version string, fo fixtureOptions, backup bool) (src, out, backupDir string, pins map[string]binaries.Pin) {
	t.Helper()
	if backup {
		backupDir, pins = fakeBackupBinaries(t, []string{"amd64", "arm64"})
	}
	fixtureCache.Lock()
	defer fixtureCache.Unlock()
	id := releaseFixtureID(version, fo, backup)
	f := fixtureCache.releases[id]
	if f == nil {
		if fixtureCache.root == "" {
			var err error
			fixtureCache.root, err = os.MkdirTemp("", "halvo-release-test-fixtures-")
			if err != nil {
				t.Fatal(err)
			}
		}
		source := newFixture(t, fo)
		run(t, source, "git", "tag", "v"+version)
		built := buildFixtureRelease(t, source, version, []string{"amd64", "arm64"}, backupDir, pins)
		dir, err := os.MkdirTemp(fixtureCache.root, "release-")
		if err != nil {
			t.Fatal(err)
		}
		f = &cachedRelease{src: filepath.Join(dir, "src"), out: filepath.Join(dir, "out")}
		for from, to := range map[string]string{source: f.src, built: f.out} {
			if err := copyTree(from, to); err != nil {
				t.Fatal(err)
			}
		}
		fixtureCache.releases[id] = f
	}
	return copyFixtureDir(t, f.src), copyFixtureDir(t, f.out), backupDir, pins
}

// newRebuiltSignCase is setup for sign tests. The first call runs the real
// rebuild in its separate context; later calls copy that successful
// report and all rebuilt artifacts. Rebuild rejection tests keep calling
// c.rebuild against their own mutated source or draft.
func newRebuiltSignCase(t *testing.T, version string, fo fixtureOptions, key fakeKey) *signCase {
	t.Helper()
	c := newSignCase(t, version, fo, key)
	fixtureCache.Lock()
	defer fixtureCache.Unlock()
	f := fixtureCache.releases[releaseFixtureID(version, fo, false)]
	if f.rebuilt == "" {
		c.mustRebuild()
		dir := filepath.Join(filepath.Dir(f.src), "rebuilt")
		if err := copyTree(c.rebuildWork, dir); err != nil {
			t.Fatal(err)
		}
		f.rebuilt = dir
	} else if err := copyTree(f.rebuilt, c.rebuildWork); err != nil {
		t.Fatal(err)
	}
	report, err := readReport(c.opts.Report)
	if err != nil {
		t.Fatal(err)
	}
	// The report's hashes and tag facts remain untouched; only its source
	// location follows the independent copy handed to this test.
	report.SourceDir = c.src
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, c.opts.Report, string(data))
	return c
}

// Task: TASK-0481 AC-02
// A test may corrupt any fixture file, including its secret key, without
// changing the next test's release, report, source or signing context.
// Cleanup of the first caller must not remove the cached template either.
func TestReleaseFixtureIsolation(t *testing.T) {
	parallelFixtureTest(t)
	key := newFixtureKey(t)
	fo := fixtureOptions{KeyIDs: []string{key.KeyIDString()}}
	var oldPaths []string
	t.Run("mutate first copy", func(t *testing.T) {
		c := newRebuiltSignCase(t, "1.4.0", fo, key)
		oldPaths = []string{c.src, c.draft, c.rebuildWork, c.opts.Work, c.opts.SecKey, c.opts.Minisign, c.uploads}
		for _, p := range []string{
			filepath.Join(c.src, "LICENSE"), filepath.Join(c.draft, "manifest.json"),
			c.opts.Report, c.opts.SecKey, c.opts.PubKeys[0], c.opts.Minisign, c.uploads,
		} {
			writeFile(t, p, "corrupted")
		}
	})
	t.Run("fresh copy after cleanup", func(t *testing.T) {
		c := newRebuiltSignCase(t, "1.4.0", fo, key)
		paths := []string{c.src, c.draft, c.rebuildWork, c.opts.Work, c.opts.SecKey, c.opts.Minisign, c.uploads}
		for i, p := range paths {
			// A -run filter may select only this subtest.
			if len(oldPaths) != 0 && p == oldPaths[i] {
				t.Errorf("shared mutable path: %s", p)
			}
		}
		if dirty := strings.TrimSpace(run(t, c.src, "git", "status", "--porcelain")); dirty != "" {
			t.Fatalf("fixture source changed: %s", dirty)
		}
		report, err := readReport(c.opts.Report)
		if err != nil || report.SourceDir != c.src {
			t.Fatalf("report not bound to copied source: %v", err)
		}
		if other := newFakeKey(t); other.KeyIDString() == c.key.KeyIDString() {
			t.Fatal("foreign key equals the fixture key")
		}
		if err := sign(t.Context(), c.opts); err != nil {
			t.Fatal(err)
		}
	})
}
