package harness

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/egg"
)

func gapCommand(t *testing.T, dir, program string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	var cmd *exec.Cmd
	switch program {
	case "jvm-linux/arm64":
		cmd = exec.CommandContext(ctx, "go", "run", "./tools/gen/checkjvm", "-platform", "linux/arm64")
	case "jvm-linux/amd64":
		cmd = exec.CommandContext(ctx, "go", "run", "./tools/gen/checkjvm", "-platform", "linux/amd64")
	case "bot-policy":
		cmd = exec.CommandContext(ctx, "node", "--test", "tools/gen/bot-license-policy.test.mjs")
	case "bot-audit":
		cmd = exec.CommandContext(ctx, "node", "tools/gen/check-bots.mjs")
	case "bot-install":
		cmd = exec.CommandContext(ctx, "pnpm", "install", "--frozen-lockfile", "--ignore-workspace")
	case "ignore":
		cmd = exec.CommandContext(ctx, "git", "check-ignore", "--stdin")
		cmd.Stdin = strings.NewReader(strings.Join(args, "\n") + "\n")
	case "fixture-check":
		cmd = exec.CommandContext(ctx, "python3", "check-fixtures.py", "--root", ".")
	default:
		t.Fatalf("unexpected test executable %q", program)
		return nil
	}
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", program, args, err, out)
	}
	return out
}

func gapWrite(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	root := gapRoot(t, filepath.Dir(path))
	if err := root.WriteFile(filepath.Base(path), data, mode); err != nil {
		t.Fatal(err)
	}
}

func gapRoot(t *testing.T, path string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	return root
}

func gapJVM(t *testing.T, root string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "run", "./tools/gen/checkjvm", "-platform", "linux/amd64")
	cmd.Dir = root
	return cmd.CombinedOutput()
}

// The C part tests the compatibility checker's complete matrix and failure
// handling without pretending that a fake Docker executed a JVM. Actual JVM
// compatibility on both architectures is the M part in ac-manual.yaml.
// AC: SPEC-0004 AC-03
func TestJVMCompatibilityCheckerMatrix(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gapWrite(t, filepath.Join(dir, "docker"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\nif [ -n \"$HALVO_TEST_JVM_OUTPUT\" ]; then printf '%s\\n' \"$HALVO_TEST_JVM_OUTPUT\"; fi\nexit \"${HALVO_TEST_JVM_EXIT:-0}\"\n"), 0o700)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HALVO_TEST_JVM_OUTPUT", "")
	t.Setenv("HALVO_TEST_JVM_EXIT", "0")
	count := 0
	for _, p := range egg.JVMProfiles().Profiles {
		for _, v := range p.Variants {
			for _, major := range []int{8, 11, 17, 21, 25} {
				if major >= v.JavaMajor.Min && major <= v.JavaMajor.Max {
					count++
				}
			}
		}
	}
	for _, platform := range []string{"linux/arm64", "linux/amd64"} {
		out := string(gapCommand(t, root, "jvm-"+platform))
		if strings.Count(out, "\nPASS\n") != count || strings.Count(out, "--platform="+platform+"\n") != count || strings.Count(out, "-version\n") != count {
			t.Fatalf("incomplete %s matrix: expected %d cases\n%s", platform, count, out)
		}
		for _, p := range egg.JVMProfiles().Profiles {
			for i, v := range p.Variants {
				for _, major := range []int{8, 11, 17, 21, 25} {
					if major >= v.JavaMajor.Min && major <= v.JavaMajor.Max {
						want := platform + " Java " + strconv.Itoa(major) + " " + p.ID + " variant " + strconv.Itoa(i) + ","
						if !strings.Contains(out, want) {
							t.Fatal("missing matrix cell", want)
						}
						cell := out[strings.Index(out, want):]
						cell, _, _ = strings.Cut(cell, "\nPASS\n")
						for _, flag := range v.Flags {
							if !strings.Contains(cell, "\n"+flag+"\n") {
								t.Fatalf("%s omitted profile flag %s", want, flag)
							}
						}
					}
				}
			}
		}
	}
	for _, diagnostic := range []string{"Unrecognized VM option", "obsolete", "Ignoring option", "deprecated"} {
		t.Setenv("HALVO_TEST_JVM_OUTPUT", diagnostic)
		if out, err := gapJVM(t, root); err == nil || !bytes.Contains(out, []byte("compatibility failed")) {
			t.Fatalf("accepted JVM warning %q: %v\n%s", diagnostic, err, out)
		}
	}
	t.Setenv("HALVO_TEST_JVM_OUTPUT", "")
	t.Setenv("HALVO_TEST_JVM_EXIT", "42")
	if _, err := gapJVM(t, root); err == nil {
		t.Fatal("accepted nonzero JVM exit")
	}
}

// AC: SPEC-0004 AC-04
func TestBotManifestsFrozenInstallAndClosureAudit(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	repo := gapRoot(t, root)
	before := map[string][]byte{}
	for _, name := range []string{"pnpm-lock.yaml", "pnpm-workspace.yaml", "test/perf/bots/pnpm-lock.yaml"} {
		before[name], err = repo.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	for _, name := range []string{"package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml"} {
		data, err := repo.ReadFile("test/perf/bots/" + name)
		if err != nil {
			t.Fatal(err)
		}
		gapWrite(t, filepath.Join(dir, name), data, 0o600)
	}
	gapCommand(t, dir, "bot-install")
	gapCommand(t, root, "bot-policy")
	out := gapCommand(t, root, "bot-audit")
	if !bytes.Contains(out, []byte("Checked 107 lockfile packages (91 benchmark dependencies, 16 inherited pnpm toolchain)")) {
		t.Fatalf("audit did not check the complete pinned closure: %s", out)
	}
	for name, want := range before {
		got, err := repo.ReadFile(name)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("audit/install changed %s: %v", name, err)
		}
	}
}

// AC: SPEC-0004 AC-40
func TestUpstreamFixtureCopyGuardAndInventory(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	repo := gapRoot(t, root)
	lock, err := LoadLock(filepath.Join(root, "test/perf/artifacts.lock"))
	if err != nil {
		t.Fatal(err)
	}
	policy, err := repo.ReadFile("docs/licenses.md")
	if err != nil {
		t.Fatal(err)
	}
	readme, err := repo.ReadFile("test/perf/README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range lock.Artifacts {
		for _, value := range []string{a.ID, a.Version, a.SHA256, a.License} {
			if !bytes.Contains(policy, []byte(value)) || !bytes.Contains(readme, []byte(value)) {
				t.Errorf("missing license/hash/README inventory for %s: %s", a.ID, value)
			}
		}
	}
	for _, required := range []string{"black-box", "copied, adapted, vendored, linked or", "jdk-packages.tsv"} {
		if !bytes.Contains(policy, []byte(required)) || !bytes.Contains(readme, []byte(required)) {
			t.Errorf("missing fixture boundary or OS package inventory: %s", required)
		}
	}
	for _, path := range []string{"downloads/wings", "work/run.json", "results/report.json", "bots/node_modules/example/index.js"} {
		gapCommand(t, root, "ignore", "test/perf/"+path)
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "downloads"), 0o700); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	source := []byte("upstream fixture content for copy detection\n")
	if err := tw.WriteHeader(&tar.Header{Name: "upstream/original.go", Size: int64(len(source)), Mode: 0o600}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(source); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(archive.Bytes())
	data, err := json.Marshal(Lock{Artifacts: []Artifact{{ID: "fixture", SHA256: hex.EncodeToString(digest[:])}}})
	if err != nil {
		t.Fatal(err)
	}
	gapWrite(t, filepath.Join(dir, "artifacts.lock"), data, 0o600)
	gapWrite(t, filepath.Join(dir, "downloads/fixture"), archive.Bytes(), 0o600)
	script, err := repo.ReadFile("test/perf/check-fixtures.py")
	if err != nil {
		t.Fatal(err)
	}
	gapWrite(t, filepath.Join(dir, "check-fixtures.py"), script, 0o600)
	// check-fixtures.py imports profile_artifacts from fixture.py (TASK-0156).
	helper, err := repo.ReadFile("test/perf/fixture.py")
	if err != nil {
		t.Fatal(err)
	}
	gapWrite(t, filepath.Join(dir, "fixture.py"), helper, 0o600)
	gapCommand(t, dir, "fixture-check")
	gapWrite(t, filepath.Join(dir, "renamed.go"), source, 0o600)
	cmd := exec.CommandContext(t.Context(), "python3", "check-fixtures.py", "--root", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil || !bytes.Contains(out, []byte("matches upstream/original.go")) {
		t.Fatalf("copied archive member accepted: %v\n%s", err, out)
	}
}
