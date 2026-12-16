package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/shared/release"
)

type signCase struct {
	opts signOptions
	key  fakeKey
	out  *bytes.Buffer
}

// newSignCase prepares a reference (the "CI artifact", issued earlier) and
// a tree with fresh dates, a fake catalog key and a fake minisign.
func newSignCase(t *testing.T) *signCase {
	t.Helper()
	k := newFakeKey(t)
	out := &bytes.Buffer{}
	return &signCase{key: k, out: out, opts: signOptions{
		Dir:          buildTree(t, testNow.Add(-time.Hour)),
		Reference:    buildTree(t, testIssued),
		PubKey:       k.PublicFile,
		SecKey:       k.SecretFile,
		Minisign:     fakeMinisignTool(t),
		Yes:          true,
		Now:          func() time.Time { return testNow },
		Stdin:        strings.NewReader(""),
		Stdout:       out,
		trustAnyTool: true,
	}}
}

// TestSign: the offline signing step writes index.json.sigs in the D1
// format; the result verifies through the panel's catalog checker with the
// catalog public key; only the signature document is added.
// Task: TASK-0619 AC-03
// AC: SPEC-0012 AC-10
func TestSign(t *testing.T) {
	c := newSignCase(t)
	before := treeBytes(t, c.opts.Dir)
	if err := sign(t.Context(), c.opts); err != nil {
		t.Fatalf("sign: %v\n%s", err, c.out)
	}
	check, err := eggindex.NewCatalogChecker(c.key.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifyTree(treeCheck{Dir: c.opts.Dir, Check: check, Now: testNow}); err != nil {
		t.Fatalf("the signed tree does not verify: %v", err)
	}
	after := treeBytes(t, c.opts.Dir)
	if len(after) != len(before)+1 || after[sigsName] == "" {
		t.Fatalf("sign changed more than index.json.sigs: %d files before, %d after", len(before), len(after))
	}
	for p, content := range before {
		if after[p] != content {
			t.Fatalf("sign changed %s", p)
		}
	}
	sigs, err := release.ParseSignatures([]byte(after[sigsName]))
	if err != nil || len(sigs) != 1 || sigs[0].KeyID != c.key.PublicKey().KeyID() {
		t.Fatalf("signature document: %v %+v", err, sigs)
	}
	if !strings.Contains(c.out.String(), "eggcatalog assets") {
		t.Fatalf("sign does not name the next step:\n%s", c.out)
	}

	// -sigs writes the document elsewhere and leaves the tree untouched
	// (the signing user cannot write the normal user's directory).
	c = newSignCase(t)
	c.opts.Sigs = filepath.Join(t.TempDir(), "index.json.sigs")
	before = treeBytes(t, c.opts.Dir)
	if err := sign(t.Context(), c.opts); err != nil {
		t.Fatalf("sign -sigs: %v\n%s", err, c.out)
	}
	if after := treeBytes(t, c.opts.Dir); len(after) != len(before) {
		t.Fatal("sign -sigs wrote into the tree")
	}
	if check, err = eggindex.NewCatalogChecker(c.key.PublicKey()); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyTree(treeCheck{Dir: c.opts.Dir, Check: check, Now: testNow, SigsPath: c.opts.Sigs}); err != nil {
		t.Fatalf("sign -sigs: %v", err)
	}
}

// TestSignRefuses: sign refuses before minisign runs when the tree differs
// from the reference, the public key is a release key, the environment
// sets a loader variable or the summary is not confirmed, and refuses a
// legacy signature or a secret key that does not match the catalog key.
func TestSignRefuses(t *testing.T) {
	t.Run("tree differs from the reference", func(t *testing.T) {
		c := newSignCase(t)
		ref := treeBytes(t, c.opts.Reference)
		// Replace the reference by a catalog with one egg less.
		alt := catalogWith(t, "schema: 1\nbase_url: https://eggs.halvo.dev\neggs: [{id: paper, bundled: paper.json, license: AGPL-3.0-only}]\n", nil)
		if err := build(t.Context(), buildOptions{Catalog: alt, Out: c.opts.Reference, IssuedAt: testIssued}); err != nil {
			t.Fatal(err)
		}
		if len(treeBytes(t, c.opts.Reference)) == len(ref) {
			t.Fatal("the reference did not change")
		}
		wantSignErr(t, c, "differs from the reference")
	})
	t.Run("release key as catalog key", func(t *testing.T) {
		c := newSignCase(t)
		k := release.BuiltinKeys[0]
		if k.IsZero() {
			t.Fatal("no release key in slot 1")
		}
		p := filepath.Join(t.TempDir(), "release.pub")
		writeFile(t, p, k.String()+"\n")
		c.opts.PubKey = p
		wantSignErr(t, c, "is the release key")
	})
	t.Run("signature file from an earlier run", func(t *testing.T) {
		c := newSignCase(t)
		c.opts.Sigs = filepath.Join(t.TempDir(), "index.json.sigs")
		writeFile(t, c.opts.Sigs, "stale")
		wantSignErr(t, c, "already exists")
		if got, err := os.ReadFile(c.opts.Sigs); err != nil || string(got) != "stale" {
			t.Fatalf("the earlier file changed: %q %v", got, err)
		}
		c = newSignCase(t)
		inTree := filepath.Join(c.opts.Dir, sigsName)
		writeFile(t, inTree, "stale")
		if err := sign(t.Context(), c.opts); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("err = %v, want already exists", err)
		}
		if got, err := os.ReadFile(filepath.Clean(inTree)); err != nil || string(got) != "stale" {
			t.Fatalf("the earlier %s changed: %q %v", sigsName, got, err)
		}
	})
	t.Run("loader variable", func(t *testing.T) {
		c := newSignCase(t)
		t.Setenv("DYLD_INSERT_LIBRARIES", "/tmp/x.dylib")
		wantSignErr(t, c, "DYLD_INSERT_LIBRARIES")
	})
	t.Run("not confirmed", func(t *testing.T) {
		c := newSignCase(t)
		c.opts.Yes, c.opts.Stdin = false, strings.NewReader("yes\n")
		wantSignErr(t, c, "not confirmed")
	})
	t.Run("legacy signature", func(t *testing.T) {
		c := newSignCase(t)
		c.opts.Minisign = fakeMinisignTool(t, "FAKE_LEGACY=1")
		wantSignErr(t, c, "legacy")
	})
	t.Run("other secret key", func(t *testing.T) {
		c := newSignCase(t)
		c.opts.SecKey = newFakeKey(t).SecretFile
		wantSignErr(t, c, "is not the catalog key")
	})
	t.Run("expired index", func(t *testing.T) {
		c := newSignCase(t)
		c.opts.Now = func() time.Time { return testNow.Add(31 * 24 * time.Hour) }
		wantSignErr(t, c, "expired")
	})
	t.Run("missing flags", func(t *testing.T) {
		c := newSignCase(t)
		c.opts.Reference = ""
		wantSignErr(t, c, "required")
	})
}

func wantSignErr(t *testing.T, c *signCase, want string) {
	t.Helper()
	err := sign(t.Context(), c.opts)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q\n%s", err, want, c.out)
	}
	if _, err := os.Stat(filepath.Join(c.opts.Dir, sigsName)); err == nil {
		t.Fatalf("a refused sign left %s", sigsName)
	}
}

// TestSigningContext: the signing context refuses root, a relative or
// user-writable PATH entry ahead of the system directories and an
// untrusted minisign, as `release sign` does.
func TestSigningContext(t *testing.T) {
	if err := checkSearchPath("relative/bin:/usr/bin"); err == nil || !strings.Contains(err.Error(), "relative") {
		t.Fatalf("relative PATH entry: %v", err)
	}
	if err := checkSearchPath(t.TempDir() + ":/usr/bin"); err == nil || !strings.Contains(err.Error(), "comes before") {
		t.Fatalf("user-owned PATH entry: %v", err)
	}
	if err := checkSearchPath("/usr/bin:" + t.TempDir()); err != nil {
		t.Fatalf("user-owned entry after the system directories: %v", err)
	}
	if err := checkSearchPath(t.TempDir()); err == nil {
		t.Fatal("PATH without system directories accepted")
	}
	if _, err := pinTool(fakeMinisignTool(t), false); err == nil || !strings.Contains(err.Error(), "root-owned") {
		t.Fatalf("user-owned minisign: %v", err)
	}
	if env := childEnvFrom([]string{"PATH=/evil", "HOME=/h", "GH_TOKEN=x", "LD_PRELOAD=y", "LC_ALL=C"}); strings.Join(env, " ") != "PATH="+childPATH+" HOME=/h LC_ALL=C" {
		t.Fatalf("child environment %v", env)
	}
	// A pinned program that changes before it runs is refused.
	p := fakeMinisignTool(t)
	pt, err := pinTool(p, true)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, "#!/bin/sh\nexit 0\n")
	if err := pt.run(t.Context(), []string{"-S"}, nil, nil); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("changed program: %v", err)
	}
}

// TestSigningSafeguardsInStep: the shared safeguards are byte-identical
// copies of tools/release's, so a fix there reaches the catalog signing.
func TestSigningSafeguardsInStep(t *testing.T) {
	for _, f := range []string{"dylib.go", "toolpin_unix.go", "toolpin_other.go"} {
		ours, err := os.ReadFile(f) //nolint:gosec // repository file
		if err != nil {
			t.Fatal(err)
		}
		theirs, err := os.ReadFile(filepath.Join("..", "release", f)) //nolint:gosec // repository file
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(ours, theirs) {
			t.Errorf("%s differs from tools/release/%s: copy it again", f, f)
		}
	}
}
