package main

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// fakeMachO writes a minimal 64-bit Mach-O executable that loads libs.
func fakeMachO(t *testing.T, libs ...string) string {
	t.Helper()
	le := binary.LittleEndian
	var cmds []byte
	for _, lib := range libs {
		size := (24 + len(lib) + 1 + 7) &^ 7
		c := make([]byte, size)
		le.PutUint32(c[0:], uint32(lcLoadDylib))
		le.PutUint32(c[4:], u32(t, size))
		le.PutUint32(c[8:], 24) // name offset
		copy(c[24:], lib)
		cmds = append(cmds, c...)
	}
	h := make([]byte, 32)
	le.PutUint32(h[0:], 0xfeedfacf) // MH_MAGIC_64
	le.PutUint32(h[4:], 0x0100000c) // CPU_TYPE_ARM64
	le.PutUint32(h[12:], 2)         // MH_EXECUTE
	le.PutUint32(h[16:], u32(t, len(libs)))
	le.PutUint32(h[20:], u32(t, len(cmds)))
	p := filepath.Join(t.TempDir(), "minisign")
	if err := os.WriteFile(p, append(h, cmds...), 0o755); err != nil { //nolint:gosec // test fixture
		t.Fatal(err)
	}
	return p
}

// u32 converts a fixture size.
func u32(t *testing.T, n int) uint32 {
	t.Helper()
	if n < 0 || n > math.MaxUint32 {
		t.Fatalf("fixture size %d out of range", n)
	}
	return uint32(n) //nolint:gosec // bounds checked above
}

// Task: TASK-0337 AC-01
// A pinned program may load only system libraries or root-owned ones that
// nobody else can write; a Homebrew-style libsodium is refused.
func TestCheckLinkedLibraries(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("ownership checks are meaningless as root")
	}
	if err := checkLinkedLibraries(fakeMachO(t, "/usr/lib/libSystem.B.dylib", "/System/Library/Frameworks/Security.framework/Versions/A/Security")); err != nil {
		t.Fatalf("system libraries refused: %v", err)
	}
	userLib := filepath.Join(t.TempDir(), "libsodium.26.dylib")
	writeFile(t, userLib, "")
	for name, tc := range map[string]struct{ lib, want string }{
		"user-owned library":   {userLib, "root-owned"},
		"homebrew libsodium":   {"/opt/homebrew/opt/libsodium/lib/libsodium.26.dylib", "loads /opt/homebrew"},
		"rpath":                {"@rpath/libsodium.26.dylib", "cannot be resolved safely"},
		"relative":             {"libsodium.dylib", "relative library"},
		"system path escaping": {"/usr/lib/../../tmp/libx.dylib", "loads /usr/lib/../../tmp"},
		// Task: TASK-0341 AC-03
		"data volume": {"/System/Volumes/Data/opt/homebrew/lib/libsodium.26.dylib", "loads /System/Volumes/Data"},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkLinkedLibraries(fakeMachO(t, "/usr/lib/libSystem.B.dylib", tc.lib))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	// Not Mach-O (a script, an ELF program): nothing to inspect here.
	script := filepath.Join(t.TempDir(), "tool")
	writeFile(t, script, "#!/bin/sh\n")
	if err := checkLinkedLibraries(script); err != nil {
		t.Fatalf("a script was refused: %v", err)
	}
	if runtime.GOOS == "darwin" {
		if err := checkLinkedLibraries("/bin/ls"); err != nil {
			t.Fatalf("/bin/ls refused: %v", err)
		}
		libs, err := machoLibraries("/bin/ls")
		if err != nil || !slices.Contains(libs, "/usr/lib/libSystem.B.dylib") {
			t.Fatalf("/bin/ls libraries %v, %v", libs, err)
		}
	}
}

// Task: TASK-0337 AC-01
// Pinned programs get an allowlisted environment; loader variables are
// refused; the macOS git default is the real git, not the xcrun shim.
func TestChildEnvironment(t *testing.T) {
	t.Parallel()
	env := childEnvFrom([]string{
		"PATH=/opt/homebrew/bin:/usr/bin", "HOME=/Users/halvo-sign", "LANG=de_DE.UTF-8", "LC_ALL=C",
		"GH_TOKEN=t", "GIT_EXEC_PATH=/tmp/evil", "DYLD_INSERT_LIBRARIES=/tmp/x.dylib", "LD_PRELOAD=/tmp/x.so",
		"SSH_AUTH_SOCK=/tmp/s", "HTTPS_PROXY=http://evil", "EDITOR=vim", "DEVELOPER_DIR=/tmp/dev",
	})
	slices.Sort(env)
	want := []string{"GH_TOKEN=t", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "HOME=/Users/halvo-sign", "LANG=de_DE.UTF-8", "LC_ALL=C", "PATH=" + childPATH}
	if !slices.Equal(env, want) {
		t.Fatalf("child environment %v, want %v", env, want)
	}
	for _, bad := range []string{"DYLD_INSERT_LIBRARIES=/tmp/x.dylib", "DYLD_LIBRARY_PATH=/tmp", "LD_PRELOAD=/tmp/x.so"} {
		if err := checkLoaderEnv([]string{"HOME=/h", bad}); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if err := checkLoaderEnv([]string{"HOME=/h", "LANG=C"}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" {
		if defaultGit() != "/Library/Developer/CommandLineTools/usr/bin/git" {
			t.Fatalf("default git %s", defaultGit())
		}
		if os.Geteuid() != 0 {
			if _, err := (&toolPins{}).pinTool("/usr/bin/git"); err == nil || !strings.Contains(err.Error(), "xcrun shim") {
				t.Fatalf("/usr/bin/git shim accepted: %v", err)
			}
		}
	}
}

// Task: TASK-0341 AC-03
// /System/Volumes holds the writable data volume: no system library.
func TestSystemLibrary(t *testing.T) {
	t.Parallel()
	for lib, want := range map[string]bool{
		"/usr/lib/libSystem.B.dylib":                                        true,
		"/System/Library/Frameworks/Security.framework/Versions/A/Security": true,
		"/System/Volumes/Data/opt/homebrew/lib/libsodium.26.dylib":          false,
		"/System/Volumes/Preboot/x.dylib":                                   false,
		"/usr/lib/../local/lib/libsodium.dylib":                             false,
		"/usr/local/lib/libsodium.dylib":                                    false,
	} {
		if got := systemLibrary(lib); got != want {
			t.Errorf("systemLibrary(%q) = %v, want %v", lib, got, want)
		}
	}
}

// Task: TASK-0341 AC-03
// Release's git reads neither the global nor the system configuration and
// never checks signatures on the log output it parses.
func TestGitIgnoresUserConfig(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".gitconfig"), "[halvo]\n\tprobe = global\n[log]\n\tshowSignature = true\n")
	writeFile(t, filepath.Join(home, ".config", "git", "config"), "[halvo]\n\tprobe = xdg\n")
	// Serial: git must read this environment.
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	src := t.TempDir()
	run(t, src, "git", "init", "-q")
	if out, err := gitOutput(t.Context(), src, "config", "--get", "halvo.probe"); err == nil {
		t.Fatalf("git read the user's configuration: %q", out)
	}
	if out, err := gitOutput(t.Context(), src, "config", "--get", "log.showSignature"); err != nil || out != "false" {
		t.Fatalf("log.showSignature = %q, %v; want false", out, err)
	}
	env := childEnvFrom([]string{"GIT_CONFIG_GLOBAL=/tmp/evil", "GIT_CONFIG_SYSTEM=/tmp/evil"})
	if !slices.Contains(env, "GIT_CONFIG_GLOBAL=/dev/null") || !slices.Contains(env, "GIT_CONFIG_NOSYSTEM=1") ||
		slices.Contains(env, "GIT_CONFIG_GLOBAL=/tmp/evil") || slices.Contains(env, "GIT_CONFIG_SYSTEM=/tmp/evil") {
		t.Fatalf("child environment %v", env)
	}
}
