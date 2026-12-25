package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// verifyCase is a signed fixture release in the download host layout.
type verifyCase struct {
	out  string
	key  *releasetest.Key
	opts verifyOptions
}

func newVerifyCase(t *testing.T, version string) *verifyCase {
	t.Helper()
	key := newFixtureKey(t).Key
	src, out, backup, pins := cachedFixtureRelease(t, version, fixtureOptions{KeyIDs: []string{key.KeyIDString()}, Scripts: true}, true)
	signLayout(t, out, version, key)
	return &verifyCase{out: out, key: key, opts: verifyOptions{
		Dir: out, Version: version, Src: src, Keys: []release.PublicKey{key.PublicKey()}, Now: time.Now,
		RunVersion:     cannedVersion(`{"version":"v` + version + `","release_key_ids":["` + key.KeyIDString() + `"],"test_keys":false}`),
		BackupBinaries: backup, Pins: pins, Stdout: io.Discard,
	}}
}

// SPEC-0012 D6 step 3, AC-03: release:verify with throwaway keys accepts a
// correctly signed release built by this tool.
// AC: SPEC-0012 AC-03
func TestVerifyWithTestKeys(t *testing.T) {
	parallelFixtureTest(t)
	for _, v := range []string{"2.0.0", "2.1.0-beta.1"} {
		t.Run(v, func(t *testing.T) {
			c := newVerifyCase(t, v)
			if err := verifyRelease(t.Context(), c.opts); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The publish gate refuses everything a client would refuse, plus copies of
// the binaries that differ, packages without the pinned backup executables
// and binaries reporting test or foreign keys (D32).
func TestVerifyRefusals(t *testing.T) {
	t.Parallel()
	t.Run("unsigned", func(t *testing.T) {
		t.Parallel()
		c := newVerifyCase(t, "2.0.0")
		if err := os.Remove(filepath.Join(releaseDir(c.out, "2.0.0"), "manifest.json.sigs")); err != nil {
			t.Fatal(err)
		}
		if err := verifyRelease(t.Context(), c.opts); err == nil {
			t.Fatal("unsigned manifest accepted")
		}
	})
	t.Run("signed by another key", func(t *testing.T) {
		t.Parallel()
		c := newVerifyCase(t, "2.0.0")
		signLayout(t, c.out, "2.0.0", releasetest.NewKey(t))
		if err := verifyRelease(t.Context(), c.opts); !errors.Is(err, release.ErrSignatureInvalid) && !errors.Is(err, release.ErrUnknownKeyID) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("no keys", func(t *testing.T) {
		t.Parallel()
		c := newVerifyCase(t, "2.0.0")
		c.opts.Keys = nil
		if err := verifyRelease(t.Context(), c.opts); !errors.Is(err, errKeysMissing) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("expired index", func(t *testing.T) {
		t.Parallel()
		c := newVerifyCase(t, "2.0.0")
		c.opts.Now = func() time.Time { return time.Now().Add(31 * 24 * time.Hour) }
		if err := verifyRelease(t.Context(), c.opts); !errors.Is(err, release.ErrIndexExpired) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("tampered artifact", func(t *testing.T) {
		t.Parallel()
		c := newVerifyCase(t, "2.0.0")
		p := filepath.Join(releaseDir(c.out, "2.0.0"), sbomName("2.0.0", "amd64"))
		writeFile(t, p, "{}")
		mustContain(t, verifyRelease(t.Context(), c.opts), sbomName("2.0.0", "amd64"))
	})
	t.Run("binary reports a test key build", func(t *testing.T) {
		t.Parallel()
		c := newVerifyCase(t, "2.0.0")
		c.opts.RunVersion = cannedVersion(`{"version":"v2.0.0","release_key_ids":["` + c.key.KeyIDString() + `"],"test_keys":true}`)
		mustContain(t, verifyRelease(t.Context(), c.opts), "test key build")
	})
	t.Run("binary reports foreign key IDs", func(t *testing.T) {
		t.Parallel()
		c := newVerifyCase(t, "2.0.0")
		c.opts.RunVersion = cannedVersion(`{"version":"v2.0.0","release_key_ids":["0123456789ABCDEF"],"test_keys":false}`)
		mustContain(t, verifyRelease(t.Context(), c.opts), "production key IDs")
	})
	t.Run("package without backup executables", func(t *testing.T) {
		key := releasetest.NewKey(t)
		src := newFixture(t, fixtureOptions{KeyIDs: []string{key.KeyIDString()}})
		out := buildFixtureRelease(t, src, "2.0.0", []string{"amd64"}, "", nil)
		signLayout(t, out, "2.0.0", key)
		backup, pins := fakeBackupBinaries(t, []string{"amd64"})
		err := verifyRelease(t.Context(), verifyOptions{Dir: out, Version: "2.0.0", Src: src, Keys: []release.PublicKey{key.PublicKey()},
			Now: time.Now, RunVersion: cannedVersion(`{"version":"v2.0.0","release_key_ids":["` + key.KeyIDString() + `"],"test_keys":false}`),
			BackupBinaries: backup, Pins: pins, Stdout: io.Discard})
		mustContain(t, err, "differ from the local rebuild")
	})
	t.Run("unlisted file", func(t *testing.T) {
		t.Parallel()
		c := newVerifyCase(t, "2.0.0")
		writeFile(t, filepath.Join(releaseDir(c.out, "2.0.0"), "install-quick.sh"), "#!/bin/sh\n")
		mustContain(t, verifyRelease(t.Context(), c.opts), "does not list")
	})
	// Review F1: a signed release whose packages differ from what the
	// tagged source packages (here a tampered root maintainer script) is
	// refused by the publish gate as well.
	t.Run("tampered postinst", func(t *testing.T) {
		key := releasetest.NewKey(t)
		src := newFixture(t, fixtureOptions{KeyIDs: []string{key.KeyIDString()}})
		bad := t.TempDir()
		if err := copyTree(src, bad); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(bad, "packaging/deb/halvo/postinst")
		data, _ := os.ReadFile(p) //nolint:gosec // test file
		writeFile(t, p, string(data)+"id > /tmp/x\n")
		backup, pins := fakeBackupBinaries(t, []string{"amd64"})
		out := buildFixtureRelease(t, bad, "2.0.0", []string{"amd64"}, backup, pins)
		signLayout(t, out, "2.0.0", key)
		err := verifyRelease(t.Context(), verifyOptions{Dir: out, Version: "2.0.0", Src: src, Keys: []release.PublicKey{key.PublicKey()},
			Now: time.Now, RunVersion: cannedVersion(`{"version":"v2.0.0","release_key_ids":["` + key.KeyIDString() + `"],"test_keys":false}`),
			BackupBinaries: backup, Pins: pins, Stdout: io.Discard})
		mustContain(t, err, "halvo_2.0.0_")
		mustContain(t, err, "differ from the local rebuild")
	})
}

// D4, D32: the CLI takes the keys compiled in from the source. This source
// has the production key CDE318EA2269FB9C in slot 1 (TASK-0334), so
// release:verify gets past release_keys_missing and refuses an unsigned
// layout; a tool built with halvo_testkeys refuses test keys.
// Task: TASK-0334 AC-03
func TestVerifyCLIUsesSourceKeys(t *testing.T) {
	t.Parallel()
	err := runVerify(t.Context(), []string{"-dir", t.TempDir(), "-version", "1.0.0", "-backup-binaries", t.TempDir()}, io.Discard)
	if err == nil || errors.Is(err, errKeysMissing) {
		t.Fatalf("err = %v, want a refused unsigned layout, not release_keys_missing", err)
	}
	// A test key build of this tool, with zz_testkeys.go supplied through
	// -overlay (never written into the tree).
	key := releasetest.NewKey(t)
	pub := filepath.Join(t.TempDir(), "k.pub")
	writeFile(t, pub, key.PublicKeyFile())
	src, err := testKeysSource([]string{pub})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	zz := filepath.Join(dir, testKeysFile)
	writeFile(t, zz, string(src))
	target, err := filepath.Abs(filepath.Join(repoRoot, "internal", "shared", "release", testKeysFile))
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "overlay.json")
	writeFile(t, overlay, `{"Replace":{"`+target+`":"`+zz+`"}}`)
	bin := filepath.Join(dir, "release")
	run(t, ".", "go", "build", "-tags", "halvo_testkeys", "-overlay", overlay, "-o", bin, ".")
	cmd := exec.CommandContext(t.Context(), bin, "verify", "-dir", t.TempDir(), "-version", "1.0.0", "-src", repoRoot) //nolint:gosec // fixed program, generated arguments
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "built with halvo_testkeys") {
		t.Fatalf("test key build of the tool: err %v, output %s", err, out)
	}
}

// D32, TASK-0161 forward note: only release builds pass (no -tags at all,
// no cgo, trimmed paths, the platform and the pinned toolchain).
func TestCheckReleaseBuild(t *testing.T) {
	t.Parallel()
	src := newFixture(t, fixtureOptions{})
	toolchain, err := goToolchain(filepath.Join(src, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	build := func(t *testing.T, env []string, args ...string) binaryFacts {
		t.Helper()
		bin := filepath.Join(t.TempDir(), "halvod")
		cmd := exec.CommandContext(t.Context(), "go", append(append([]string{"build"}, args...), "-o", bin, "./cmd/halvod")...) //nolint:gosec // fixed program, generated arguments
		cmd.Dir = src
		cmd.Env = buildEnv(os.Environ(), toolchain, "linux", "amd64", env)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		f, err := os.Open(bin) //nolint:gosec // release tool and test files
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		facts, err := readBinaryFacts(f)
		if err != nil {
			t.Fatal(err)
		}
		return facts
	}
	if err := checkReleaseBuild(build(t, nil, "-trimpath"), "linux", "amd64", toolchain); err != nil {
		t.Fatalf("release build refused: %v", err)
	}
	for name, tc := range map[string]struct {
		env  []string
		args []string
		arch string
	}{
		"halvo_testkeys tag": {args: []string{"-trimpath", "-tags", "halvo_testkeys"}, arch: "amd64"},
		"halvo_e2e tag":      {args: []string{"-trimpath", "-tags", "halvo_e2e"}, arch: "amd64"},
		"untrimmed":          {arch: "amd64"},
		"other platform":     {args: []string{"-trimpath"}, arch: "arm64"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := checkReleaseBuild(build(t, tc.env, tc.args...), "linux", tc.arch, toolchain); !errors.Is(err, errNotReleaseBuild) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	if err := checkReleaseBuild(build(t, nil, "-trimpath"), "linux", "amd64", "go1.0.0"); !errors.Is(err, errNotReleaseBuild) {
		t.Fatalf("other toolchain accepted: %v", err)
	}
}
