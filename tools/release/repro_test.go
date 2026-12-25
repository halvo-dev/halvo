package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// AC-03 reproducible builds (D6, D32): halvo and halvod of this repository,
// built twice with the release flags (the second time with an empty build
// cache, so nothing is reused), are byte-identical, carry no path of the
// checkout and are release builds. release:sign relies on exactly this.
// AC: SPEC-0012 AC-03
func TestReproducibleBuild(t *testing.T) {
	t.Parallel()
	src, err := filepath.Abs(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	spec := buildSpec{Src: src, Version: "1.0.0", Commit: strings.Repeat("ab", 20), Epoch: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	first, second := t.TempDir(), t.TempDir()
	if err := goBuild(t.Context(), spec, "linux", "amd64", first); err != nil {
		t.Fatal(err)
	}
	spec.Env = []string{"GOCACHE=" + t.TempDir()}
	if err := goBuild(t.Context(), spec, "linux", "amd64", second); err != nil {
		t.Fatal(err)
	}
	toolchain, err := goToolchain(filepath.Join(src, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range commands {
		a, err := os.ReadFile(filepath.Join(first, c)) //nolint:gosec // release tool and test files
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(second, c)) //nolint:gosec // release tool and test files
		if err != nil {
			t.Fatal(err)
		}
		if sha256Hex(a) != sha256Hex(b) {
			t.Errorf("%s: %s and %s differ", c, sha256Hex(a), sha256Hex(b))
		}
		if bytes.Contains(a, []byte(src)) {
			t.Errorf("%s embeds the checkout path %s", c, src)
		}
		facts, err := readBinaryFacts(bytes.NewReader(a))
		if err != nil {
			t.Fatal(err)
		}
		if err := checkReleaseBuild(facts, "linux", "amd64", toolchain); err != nil {
			t.Errorf("%s: %v", c, err)
		}
		if !bytes.Contains(a, []byte("v1.0.0")) {
			t.Errorf("%s lacks the version string", c)
		}
	}
}

// The environment of a release build drops every Go setting of the caller
// that could change the output (GOFLAGS with -tags, GOEXPERIMENT, cgo, a
// go env file, another toolchain).
func TestBuildEnv(t *testing.T) {
	t.Parallel()
	env := buildEnv([]string{"PATH=/bin", "GOFLAGS=-tags=halvo_testkeys", "CGO_ENABLED=1", "GOEXPERIMENT=x", "GOTOOLCHAIN=local", "GOAMD64=v3", "HOME=/h"},
		"go1.27.4", "linux", "arm64", nil)
	got := map[string][]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = append(got[k], v)
	}
	for k, want := range map[string]string{"GOFLAGS": "", "CGO_ENABLED": "0", "GOTOOLCHAIN": "go1.27.4", "GOENV": "off", "GOOS": "linux", "GOARCH": "arm64", "GOAMD64": "v1", "PATH": "/bin"} {
		if len(got[k]) != 1 || got[k][0] != want {
			t.Errorf("%s = %v, want [%s]", k, got[k], want)
		}
	}
	if _, ok := got["GOEXPERIMENT"]; ok {
		t.Error("GOEXPERIMENT kept")
	}
}

// D32 and the TASK-0112 contract: `release testkeys` writes zz_testkeys.go
// with the halvo_testkeys build tag and one or two public key lines, and
// only under that name. TestVerifyCLIUsesSourceKeys compiles it.
func TestTestKeysSource(t *testing.T) {
	t.Parallel()
	k1, k2 := newFakeKey(t), newFakeKey(t)
	src, err := testKeysSource([]string{k1.PublicFile, k2.PublicFile})
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	for _, want := range []string{"//go:build halvo_testkeys\n\npackage release\n", `useTestBuildKeys("` + k1.PublicKey().String() + `", "` + k2.PublicKey().String() + `")`, "DO NOT EDIT"} {
		if !strings.Contains(s, want) {
			t.Errorf("zz_testkeys.go lacks %q:\n%s", want, s)
		}
	}
	if _, err := testKeysSource(nil); err == nil {
		t.Error("no key accepted")
	}
	bad := filepath.Join(t.TempDir(), "bad.pub")
	writeFile(t, bad, "not a key\n")
	if _, err := testKeysSource([]string{bad}); err == nil {
		t.Error("invalid key accepted")
	}
	mustContain(t, runTestKeys([]string{"-out", filepath.Join(t.TempDir(), "keys.go"), k1.PublicFile}), "must be named zz_testkeys.go")
}
