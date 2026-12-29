package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/binaries"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// repoRoot is the Halvo checkout this module lives in.
const repoRoot = "../.."

// The fake gh, cosign and minisign of the sign tests are this test binary,
// started through a wrapper script with HALVO_RELEASE_FAKE set.
func TestMain(m *testing.M) {
	if mode := os.Getenv("HALVO_RELEASE_FAKE"); mode != "" {
		os.Exit(fakeMain(mode, os.Args[1:]))
	}
	code := m.Run()
	if fixtureCache.root != "" {
		if err := os.RemoveAll(fixtureCache.root); err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
	}
	os.Exit(code)
}

func fakeMain(mode string, args []string) int {
	fail := func(f string, a ...any) int {
		fmt.Fprintf(os.Stderr, "fake %s: "+f+"\n", append([]any{mode}, a...)...)
		return 1
	}
	flagValue := func(name string) string {
		for i, a := range args {
			if a == name && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	switch mode {
	case "race-probe":
		// The race-only helper test expects this child to report a race
		// and fail. Join its goroutine before exiting, like every fake CLI.
		var value int
		done := make(chan struct{})
		go func() {
			value = 1
			close(done)
		}()
		value = 2
		<-done
		_, _ = fmt.Fprintln(os.Stdout, value)
	case "gh":
		if len(args) < 3 || args[0] != "release" {
			return fail("unexpected %q", args)
		}
		switch args[1] {
		case "view":
			fmt.Printf(`{"isDraft":%t,"tagName":%q}`, os.Getenv("FAKE_DRAFT") != "false", args[2])
		case "download":
			src, dst := os.Getenv("FAKE_DRAFT_DIR"), flagValue("--dir")
			ents, err := os.ReadDir(src)
			if err != nil {
				return fail("%v", err)
			}
			for _, e := range ents {
				data, err := os.ReadFile(filepath.Join(src, e.Name())) //nolint:gosec // release tool and test files
				if err != nil {
					return fail("%v", err)
				}
				if err := os.WriteFile(filepath.Join(dst, e.Name()), data, 0o644); err != nil { //nolint:gosec // test or public release file
					return fail("%v", err)
				}
			}
		case "upload":
			f, err := os.OpenFile(os.Getenv("FAKE_UPLOAD_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // test helper path
			if err != nil {
				return fail("%v", err)
			}
			defer func() { _ = f.Close() }()
			_, _ = fmt.Fprintln(f, strings.Join(args, " "))
		default:
			return fail("unexpected %q", args)
		}
	case "cosign":
		if len(args) == 0 || args[0] != "verify-blob" || args[len(args)-2] != "--" {
			return fail("unexpected %q", args)
		}
		file := args[len(args)-1]
		var b fakeBundle
		data, err := os.ReadFile(flagValue("--bundle"))
		if err != nil {
			return fail("%v", err)
		}
		if err := json.Unmarshal(data, &b); err != nil {
			return fail("%v", err)
		}
		content, err := os.ReadFile(file) //nolint:gosec // release tool and test files
		if err != nil {
			return fail("%v", err)
		}
		sum := sha256.Sum256(content)
		if b.Identity != flagValue("--certificate-identity") || b.Issuer != flagValue("--certificate-oidc-issuer") || b.SHA256 != hex.EncodeToString(sum[:]) {
			return fail("bundle of %s does not match", file)
		}
	case "minisign":
		if len(args) == 0 || args[0] != "-S" {
			return fail("unexpected %q", args)
		}
		k, err := readFakeSecretKey(flagValue("-s"))
		if err != nil {
			return fail("%v", err)
		}
		msg, err := os.ReadFile(flagValue("-m"))
		if err != nil {
			return fail("%v", err)
		}
		e := k.Entry(msg, flagValue("-t"))
		if os.Getenv("FAKE_LEGACY") == "1" {
			e = k.LegacyEntry(msg, flagValue("-t"))
		}
		if err := os.WriteFile(flagValue("-x"), releasetest.Minisig(e), 0o600); err != nil { //nolint:gosec // test helper path
			return fail("%v", err)
		}
	default:
		return fail("unknown mode")
	}
	return 0
}

// fakeBundle is what the fake cosign accepts as a Sigstore bundle.
type fakeBundle struct {
	Identity string `json:"identity"`
	Issuer   string `json:"issuer"`
	SHA256   string `json:"sha256"`
}

// fakeKey is a throwaway minisign key whose "secret key file" the fake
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
	return fakeKeyFromSeed(t, seed, id)
}

func fakeKeyFromSeed(t *testing.T, seed [32]byte, id [8]byte) fakeKey {
	t.Helper()
	dir := t.TempDir()
	k := fakeKey{Key: releasetest.NewKeyFromSeed(seed, id), SecretFile: filepath.Join(dir, "key.sec"), PublicFile: filepath.Join(dir, "key.pub")}
	writeFile(t, k.SecretFile, hex.EncodeToString(seed[:])+" "+hex.EncodeToString(id[:]))
	writeFile(t, k.PublicFile, k.PublicKeyFile())
	return k
}

func readFakeSecretKey(p string) (*releasetest.Key, error) {
	data, err := os.ReadFile(p) //nolint:gosec // release tool and test files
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

// fakeTool writes a wrapper script that runs this test binary as tool.
func fakeTool(t *testing.T, tool string, env ...string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	// Fake CLIs complete all work synchronously before TestMain exits.
	// Skip only the race runtime's one-second exit grace period in these
	// children; preserve race detection and the parent's race options.
	b.WriteString("#!/bin/sh\nexec env GORACE=\"${GORACE:-} atexit_sleep_ms=0\" HALVO_RELEASE_FAKE=" + tool)
	for _, e := range env {
		b.WriteString(" '" + e + "'")
	}
	b.WriteString(" '" + exe + "' \"$@\"\n")
	p := filepath.Join(t.TempDir(), tool)
	// A process another test starts meanwhile would inherit the open file, and
	// Linux refuses to run a file that is open for writing.
	syscall.ForkLock.RLock()
	err = os.WriteFile(p, []byte(b.String()), 0o700) //nolint:gosec // test or public release file
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // public release layout
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil { //nolint:gosec // test or public release file
		t.Fatal(err)
	}
}

func run(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...) //nolint:gosec // fixed program, generated arguments
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return string(out)
}

// fixtureOptions shape the fixture source tree.
type fixtureOptions struct {
	KeyIDs   []string // what `version --json` reports
	TestKeys bool
	Scripts  bool
}

// newFixture creates a small source tree that has the layout of the Halvo
// module (cmd/halvo, cmd/halvod, the version package, the contract
// constants, LICENSE and the real packaging/ directory), committed to git.
// Its binaries answer `version --json` like halvo and halvod (SPEC-0012
// D32, D45).
func newFixture(t *testing.T, fo fixtureOptions) string {
	t.Helper()
	dir := t.TempDir()
	toolchain, err := goToolchain(filepath.Join(repoRoot, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "go.mod"), "module github.com/halvo/halvo\n\ngo 1.27.0\n\ntoolchain "+toolchain+"\n")
	writeFile(t, filepath.Join(dir, "LICENSE"), "Fixture license.\n")
	writeFile(t, filepath.Join(dir, "internal/shared/version/version.go"),
		"package version\n\nvar (\n\tVersion = \"dev\"\n\tCommit = \"unknown\"\n\tDate = \"unknown\"\n)\n")
	writeFile(t, filepath.Join(dir, "internal/panel/infra/service.go"), "package infra\n\nconst ContractVersion = \"v1.9\"\n")
	writeFile(t, filepath.Join(dir, "internal/daemon/enroll/enroll.go"), "package enroll\n\nconst ContractVersion = \"v1.9\"\n")
	keyIDs, err := json.Marshal(append([]string{}, fo.KeyIDs...))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "internal/fixture/keys.go"), fmt.Sprintf(
		"package fixture\n\nconst KeyIDsJSON = %q\n\nconst TestKeysJSON = %q\n", keyIDs, strconv.FormatBool(fo.TestKeys)))
	// This synthetic program only reports fixed fixture metadata. Avoid
	// linking encoding/json into every copy of both binaries: the tests
	// still package real Go executables with the release build flags and
	// production compression, but compress much less unrelated stdlib code.
	for _, c := range commands {
		writeFile(t, filepath.Join(dir, "cmd", c, "main.go"), `package main

import (
	"os"

	"github.com/halvo/halvo/internal/fixture"
	"github.com/halvo/halvo/internal/shared/version"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "version" && os.Args[2] == "--json" {
		// Version and Commit are controlled fixture linker metadata.
		_, _ = os.Stdout.WriteString("{\"product\":\"halvo\",\"version\":\"" + version.Version +
			"\",\"commit\":\"" + version.Commit + "\",\"release_key_ids\":" + fixture.KeyIDsJSON +
			",\"test_keys\":" + fixture.TestKeysJSON + "}\n")
		return
	}
	os.Exit(2)
}
`)
	}
	if err := copyTree(filepath.Join(repoRoot, "packaging"), filepath.Join(dir, "packaging")); err != nil {
		t.Fatal(err)
	}
	// Small source packages instead of the 44 MB of Debian's (TASK-0684).
	_, lock := fakeSourcePackages(t)
	writeFile(t, filepath.Join(dir, "packaging/image-halvod", sourceLockName), lock)
	// SPEC-0012 D54: the shipped runtime advisory list.
	if err := copyTree(filepath.Join(repoRoot, "deploy", "advisories"), filepath.Join(dir, "deploy", "advisories")); err != nil {
		t.Fatal(err)
	}
	if fo.Scripts {
		for _, n := range installScripts {
			writeFile(t, filepath.Join(dir, "deploy/install", n), "#!/bin/bash\n# fixture "+n+"\n")
		}
	}
	gitCommit(t, dir, "fixture")
	return dir
}

func gitCommit(t *testing.T, dir, msg string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		run(t, dir, "git", "init", "-q")
		// No background maintenance: it changes .git while tests copy it.
		run(t, dir, "git", "config", "maintenance.auto", "false")
		run(t, dir, "git", "config", "gc.auto", "0")
	}
	run(t, dir, "git", "add", "-A")
	run(t, dir, "git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", msg)
}

// fakeBackupBinaries writes dummy backup executables for every
// architecture and the matching lock.
func fakeBackupBinaries(t *testing.T, arches []string) (string, map[string]binaries.Pin) {
	t.Helper()
	dir := t.TempDir()
	pins := map[string]binaries.Pin{}
	for _, n := range panelBackupBinaries {
		p := binaries.Pin{Assets: map[string]binaries.Asset{}}
		for _, a := range arches {
			content := "#!/bin/sh\n# fake " + n + " " + a + "\n"
			if n == "restic" {
				content = fixtureRestic(t, a)
			}
			writeFile(t, filepath.Join(dir, "linux_"+a, n), content)
			p.Assets["linux/"+a] = binaries.Asset{SHA256: sha256Hex([]byte(content))}
		}
		pins[n] = p
	}
	for _, a := range arches {
		writeFile(t, filepath.Join(dir, "linux_"+a, "rclone.NOTICE.0"), "rclone notices\n")
		writeFile(t, filepath.Join(dir, "linux_"+a, "rest-server.NOTICE.0"), "rest-server license\n")
	}
	return dir, pins
}

var fixtureRestics struct {
	sync.Mutex
	byArch map[string]string
}

// fixtureRestic returns a Go program with the module path of restic: the
// daemon image's SBOM lists what its build information says.
func fixtureRestic(t *testing.T, arch string) string {
	t.Helper()
	fixtureRestics.Lock()
	defer fixtureRestics.Unlock()
	if s, ok := fixtureRestics.byArch[arch]; ok {
		return s
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module github.com/restic/restic\n\ngo 1.26\n")
	writeFile(t, filepath.Join(dir, "main.go"), "package main\n\nfunc main() {}\n")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w", "-o", "restic", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch, "GOWORK=off", "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(dir, "restic")) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	if fixtureRestics.byArch == nil {
		fixtureRestics.byArch = map[string]string{}
	}
	fixtureRestics.byArch[arch] = string(data)
	return string(data)
}

// buildFixtureRelease builds a release of src into a new output directory,
// in the shape of release.yml's draft: with the images and, added
// after the build as syft does, their SBOMs.
func buildFixtureRelease(t *testing.T, src, version string, arches []string, backup string, pins map[string]binaries.Pin) string {
	t.Helper()
	out := t.TempDir()
	ctx := t.Context()
	commit, err := gitOutput(ctx, src, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := parseEpoch(ctx, src, "")
	if err != nil {
		t.Fatal(err)
	}
	sources, _ := fakeSourcePackages(t)
	o := buildOptions{
		buildSpec:      buildSpec{Src: src, Version: version, Commit: commit, Epoch: epoch},
		SourcePackages: sources,
		Out:            out, Arches: arches, Distros: []string{"noble", "trixie"},
		BackupBinaries: backup, Pins: pins, Validity: 30 * 24 * time.Hour, Now: time.Now,
		Images: true, buildImage: fixtureImage(t, true),
	}
	if _, err := buildRelease(ctx, o, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, arch := range arches {
		writeFixtureImageSBOMs(t, releaseDir(out, version), version, arch)
	}
	reassemble(t, src, out, version)
	return out
}

// signLayout signs manifest, index and advisory list of a layout with k
// (what Jonas's minisign run produces), for the verify tests; the draft copy
// of the advisory list is removed as release.yml's publish job moves it.
func signLayout(t *testing.T, out, version string, keys ...*releasetest.Key) {
	t.Helper()
	_ = os.Remove(filepath.Join(releaseDir(out, version), draftAdvisoriesName))
	paths := []string{filepath.Join(releaseDir(out, version), "manifest.json"), indexPath(out, channelOf(version)), advisoriesPath(out)}
	for _, a := range readManifest(t, out, version).Artifacts {
		if a.Kind == release.KindScript {
			paths = append(paths, filepath.Join(releaseDir(out, version), a.URL))
		}
	}
	for _, p := range paths {
		data, err := os.ReadFile(p) //nolint:gosec // release tool and test files
		if err != nil {
			t.Fatal(err)
		}
		var entries []releasetest.SigEntry
		for _, k := range keys {
			entries = append(entries, k.Entry(data, releasetest.TrustedComment(data)))
			if strings.HasSuffix(p, ".sh") {
				writeFile(t, p+".minisig", string(releasetest.Minisig(entries[len(entries)-1])))
			}
		}
		if err := os.WriteFile(p+".sigs", releasetest.Sigs(entries...), 0o644); err != nil { //nolint:gosec // test or public release file
			t.Fatal(err)
		}
	}
}

// draftFrom turns a built layout into a GitHub draft's flat asset list with
// fake cosign bundles for identity.
func draftFrom(t *testing.T, out, version, identity string) string {
	t.Helper()
	draft := t.TempDir()
	rel := releaseDir(out, version)
	ents, err := os.ReadDir(rel)
	if err != nil {
		t.Fatal(err)
	}
	copyIn := func(src, name string) {
		data, err := os.ReadFile(src) //nolint:gosec // release tool and test files
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(draft, name), string(data))
		sum := sha256.Sum256(data)
		b, _ := json.Marshal(fakeBundle{Identity: identity, Issuer: oidcIssuer, SHA256: hex.EncodeToString(sum[:])})
		writeFile(t, filepath.Join(draft, name+".sigstore.json"), string(b))
	}
	for _, e := range ents {
		copyIn(filepath.Join(rel, e.Name()), e.Name())
	}
	ch := channelOf(version)
	copyIn(indexPath(out, ch), draftIndexName(ch))
	return draft
}

func identityFor(repo, version string) string {
	return "https://github.com/" + repo + "/" + workflowPath + "@refs/tags/v" + version
}

// runVersionHostBuild answers RunVersion of verify with canned output.
func cannedVersion(out string) func(context.Context, string, string) ([]byte, bool, error) {
	return func(context.Context, string, string) ([]byte, bool, error) { return []byte(out), true, nil }
}

func mustContain(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want it to contain %q", err, want)
	}
}

func readManifest(t *testing.T, out, version string) *release.Manifest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(releaseDir(out, version), "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := release.ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func kinds(m *release.Manifest) map[string][]string {
	out := map[string][]string{}
	for _, a := range m.Artifacts {
		out[a.Kind] = append(out[a.Kind], a.Name)
	}
	for k := range out {
		slices.Sort(out[k])
	}
	return out
}
