package main

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// TASK-0193 AC-01: assembly includes the unchanged scripts as signed-manifest
// artifacts and never includes their detached signatures in the manifest.
func TestAssembleIncludesInstallScripts(t *testing.T) {
	t.Parallel()
	src := newFixture(t, fixtureOptions{Scripts: true})
	out := t.TempDir()
	rel := releaseDir(out, "1.2.0")
	if err := os.MkdirAll(rel, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeScripts(src, rel); err != nil {
		t.Fatal(err)
	}
	for _, n := range installScripts {
		writeFile(t, filepath.Join(rel, n+".sigs"), "existing signature")
		writeFile(t, filepath.Join(rel, n+".minisig"), "existing signature")
	}
	_, err := assemble(assembleOptions{Dir: out, Src: src, Version: "1.2.0", Epoch: time.Now(), Now: time.Now, Validity: release.MaxIndexValidity}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	m := readManifest(t, out, "1.2.0")
	if !slices.Equal(kinds(m)[release.KindScript], installScripts) || len(m.Artifacts) != len(installScripts) {
		t.Fatalf("artifacts = %+v", m.Artifacts)
	}
	for _, a := range m.Artifacts {
		if err := verifyArtifactFile(filepath.Join(src, "deploy/install", a.Name), a); err != nil {
			t.Fatal(err)
		}
	}
	// Only signatures belonging to listed scripts get the exception.
	writeFile(t, filepath.Join(rel, "unlisted.sh.minisig"), "signature")
	extra, err := unlistedFiles(rel, m)
	if err != nil || !slices.Contains(extra, "unlisted.sh.minisig") {
		t.Fatalf("extra = %v, err = %v", extra, err)
	}
}

// TASK-0193 AC-01, AC-03: both formats must verify independently, and an
// unsigned, changed, substituted or legacy script signature cannot publish.
func TestAttackScriptSignatures(t *testing.T) {
	t.Parallel()
	k := releasetest.NewKey(t)
	other := releasetest.NewKey(t)
	for _, name := range installScripts {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, name)
			data := []byte("#!/bin/bash\n# " + name + "\n")
			entry := k.Entry(data, "halvo test "+name)
			sigs := releasetest.Sigs(entry)
			mini := releasetest.Minisig(entry)
			m := &release.Manifest{Artifacts: []release.Artifact{{Name: name, URL: name, Kind: release.KindScript}}}
			reset := func() {
				writeFile(t, p, string(data))
				writeFile(t, p+".sigs", string(sigs))
				writeFile(t, p+".minisig", string(mini))
			}
			verify := func() error { return verifyScriptSignatures([]release.PublicKey{k.PublicKey()}, dir, m) }
			reset()
			if err := verify(); err != nil {
				t.Fatal(err)
			}
			for label, mutate := range map[string]func(){
				"changed script": func() { writeFile(t, p, string(data)+"id\n") },
				"missing minisig": func() {
					if err := os.Remove(p + ".minisig"); err != nil {
						t.Fatal(err)
					}
				},
				"missing sigs": func() {
					if err := os.Remove(p + ".sigs"); err != nil {
						t.Fatal(err)
					}
				},
				"foreign minisig": func() { writeFile(t, p+".minisig", string(releasetest.Minisig(other.Entry(data, "test")))) },
				"legacy minisig":  func() { writeFile(t, p+".minisig", string(releasetest.Minisig(k.LegacyEntry(data, "test")))) },
				"substituted minisig": func() {
					writeFile(t, p+".minisig", string(releasetest.Minisig(k.Entry([]byte("another script"), "test"))))
				},
				"changed trusted comment": func() { writeFile(t, p+".minisig", strings.Replace(string(mini), "halvo test", "halvo evil", 1)) },
				"invalid sigs":            func() { writeFile(t, p+".sigs", string(releasetest.Sigs(other.Entry(data, "test")))) },
				"malformed minisig":       func() { writeFile(t, p+".minisig", "bad signature") },
				"oversized minisig":       func() { writeFile(t, p+".minisig", strings.Repeat("x", release.MaxMinisigBytes+1)) },
			} {
				t.Run(label, func(t *testing.T) {
					reset()
					mutate()
					if err := verify(); err == nil {
						t.Fatal("invalid script accepted")
					}
				})
			}
		})
	}
}

// TASK-0193 AC-01: release:verify requires the standard per-script signature
// before running binaries or repackaging; a valid manifest alone is insufficient.
func TestVerifyRequiresScriptMinisig(t *testing.T) {
	parallelFixtureTest(t)
	c := newVerifyCase(t, "2.0.0")
	for _, n := range installScripts {
		p := filepath.Join(releaseDir(c.out, "2.0.0"), n+".minisig")
		data, err := readLimitedFile(p, release.MaxMinisigBytes)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		mustContain(t, verifyRelease(t.Context(), c.opts), n+".minisig")
		writeFile(t, p, string(data))
	}
}
