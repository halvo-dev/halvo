package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/eggs/defaults"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// The fake minisign of the sign tests is this test binary, started through
// a small shell script (as in tools/release).
func TestMain(m *testing.M) {
	if os.Getenv("HALVO_EGGCATALOG_FAKE") == "minisign" {
		os.Exit(fakeMinisign(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func fakeMinisign(args []string) int {
	flag := func(name string) string {
		for i, a := range args {
			if a == name && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	if len(args) == 0 || args[0] != "-S" {
		fmt.Fprintf(os.Stderr, "fake minisign: unexpected %q\n", args)
		return 1
	}
	k, err := readFakeSecretKey(flag("-s"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake minisign:", err)
		return 1
	}
	msg, err := os.ReadFile(flag("-m"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake minisign:", err)
		return 1
	}
	e := k.Entry(msg, flag("-t"))
	if os.Getenv("FAKE_LEGACY") == "1" {
		e = k.LegacyEntry(msg, flag("-t"))
	}
	if err := os.WriteFile(flag("-x"), releasetest.Minisig(e), 0o600); err != nil { //nolint:gosec // test helper path
		fmt.Fprintln(os.Stderr, "fake minisign:", err)
		return 1
	}
	return 0
}

// fakeKey is a throwaway key whose "secret key file" only the fake
// minisign reads (seed and ID in hex; never a real minisign format).
type fakeKey struct {
	*releasetest.Key
	SecretFile, PublicFile string
}

func newFakeKey(t *testing.T) fakeKey {
	t.Helper()
	var seed [32]byte
	var id [8]byte
	if _, err := rand.Read(seed[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	k := fakeKey{Key: releasetest.NewKeyFromSeed(seed, id), SecretFile: filepath.Join(dir, "key.sec"), PublicFile: filepath.Join(dir, "key.pub")}
	writeFile(t, k.SecretFile, hex.EncodeToString(seed[:])+" "+hex.EncodeToString(id[:]))
	writeFile(t, k.PublicFile, k.PublicKeyFile())
	return k
}

func readFakeSecretKey(p string) (*releasetest.Key, error) {
	data, err := os.ReadFile(p) //nolint:gosec // test file
	if err != nil {
		return nil, err
	}
	f := strings.Fields(string(data))
	if len(f) != 2 {
		return nil, fmt.Errorf("bad fake key")
	}
	s, err1 := hex.DecodeString(f[0])
	i, err2 := hex.DecodeString(f[1])
	if err1 != nil || err2 != nil || len(s) != 32 || len(i) != 8 {
		return nil, fmt.Errorf("bad fake key")
	}
	return releasetest.NewKeyFromSeed([32]byte(s), [8]byte(i)), nil
}

// fakeMinisignTool writes a script that starts this test binary as minisign.
func fakeMinisignTool(t *testing.T, env ...string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\nexec env GORACE=\"${GORACE:-} atexit_sleep_ms=0\" HALVO_EGGCATALOG_FAKE=minisign")
	for _, e := range env {
		b.WriteString(" '" + e + "'")
	}
	b.WriteString(" '" + exe + "' \"$@\"\n")
	p := filepath.Join(t.TempDir(), "minisign")
	if err := os.WriteFile(p, []byte(b.String()), 0o700); err != nil { //nolint:gosec // test script
		t.Fatal(err)
	}
	return p
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // test files
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil { //nolint:gosec // test files
		t.Fatal(err)
	}
}

// Fixed build dates of the tests.
var (
	testIssued = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	testNow    = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
)

// repoCatalog is the checked-in catalog definition.
const repoCatalog = "catalog.yaml"

// buildTree builds the checked-in catalog into a new directory.
func buildTree(t *testing.T, issued time.Time) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "catalog")
	if err := build(t.Context(), buildOptions{Catalog: repoCatalog, Out: out, IssuedAt: issued}); err != nil {
		t.Fatalf("build: %v", err)
	}
	return out
}

// curatedEgg returns the bundled vanilla egg with mod applied to its JSON
// object, as a curated egg source.
func curatedEgg(t *testing.T, mod func(map[string]any)) string {
	t.Helper()
	src, err := defaults.Source("vanilla.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(src, &m); err != nil {
		t.Fatal(err)
	}
	if mod != nil {
		mod(m)
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// catalogWith writes a catalog.yaml with the given body below a new
// directory and the files (relative path → content) next to it.
func catalogWith(t *testing.T, body string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, c := range files {
		writeFile(t, filepath.Join(dir, p), c)
	}
	p := filepath.Join(dir, "catalog.yaml")
	writeFile(t, p, body)
	return p
}

// signTree writes index.json.sigs of dir with key k.
func signTree(t *testing.T, dir string, k *releasetest.Key) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, indexName)) //nolint:gosec // test tree
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, sigsName), string(k.Sign(data)))
}
