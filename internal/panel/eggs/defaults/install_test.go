package defaults_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/eggs/defaults"
)

// installer is the pinned installer image of the default eggs: it ships
// curl, jq, sha256sum and sha1sum, and its rootfs is read-only at install
// time (SPEC-0002 D12, D32), so nothing may be installed then.
const installer = "ghcr.io/pelican-eggs/installers:alpine@sha256:"

// tools are the commands an install script may run: shell builtins and the
// tools of the pinned installer image.
var tools = []string{"set", "cd", "echo", "printf", "exit", "if", "then", "else", "fi", "[", "]", "get", "curl", "jq",
	"sha256sum", "sha1sum", "mv", "cat", "{", "}", "-c"}

var packageManagers = regexp.MustCompile(`\b(apk|apt|apt-get|dpkg|yum|dnf|pip|pip3|npm|gem)\b`)

// commandWords returns the first word of every simple command of an ash
// script (outside heredoc bodies), split at ;, |, &&, || and $(.
func commandWords(script string) []string {
	var out []string
	heredoc := ""
	for _, line := range strings.Split(script, "\n") {
		trim := strings.TrimSpace(line)
		if heredoc != "" {
			if trim == heredoc {
				heredoc = ""
			}
			continue
		}
		if i := strings.Index(trim, "<<'"); i >= 0 {
			heredoc = strings.TrimSuffix(trim[i+3:], "'")
		}
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		if strings.HasSuffix(trim, "()") || strings.Contains(trim, "() {") {
			trim = trim[strings.Index(trim, "{")+1:]
		}
		// Quoted arguments (jq programs, messages) are no commands.
		trim = regexp.MustCompile(`'[^']*'|"[^"]*"`).ReplaceAllString(trim, "S")
		for _, part := range regexp.MustCompile(`\$\(|;|\|\||&&|\||\bthen\b|\belse\b`).Split(trim, -1) {
			fields := strings.Fields(part)
			for len(fields) > 0 && strings.Contains(fields[0], "=") {
				fields = fields[1:] // an assignment
			}
			if len(fields) > 0 {
				out = append(out, strings.TrimSuffix(fields[0], ")"))
			}
		}
	}
	return out
}

// Install-script dry check (TASK-0036 AC-43 findings): the default eggs
// install with the pinned installer image only (no package installs into
// the read-only rootfs), PaperMC downloads come from the Fill API v3 (the
// v2 API is sunset, SPEC-0002 D58), every download is checksum-verified and
// only moved into place afterwards, and the scripts parse as shell.
func TestInstallScripts(t *testing.T) {
	dir := t.TempDir()
	for _, name := range defaults.Names {
		t.Run(name, func(t *testing.T) {
			def, err := defaults.Definition(name)
			if err != nil {
				t.Fatal(err)
			}
			in := def.Install
			if in == nil || !strings.HasPrefix(in.Image, installer) || in.Shell != "ash" {
				t.Fatalf("install image %+v, want the pinned %s… with ash", in, installer)
			}
			s := in.Script
			if m := packageManagers.FindString(s); m != "" {
				t.Fatalf("the script runs the package manager %q in a read-only rootfs", m)
			}
			for _, w := range commandWords(s) {
				if !slices.Contains(tools, w) {
					t.Errorf("command %q is not a builtin or a tool of the installer image", w)
				}
			}
			if strings.Contains(s, "api.papermc.io") || strings.Contains(s, "/v2/") {
				t.Fatal("the script uses the sunset PaperMC v2 API")
			}
			switch name {
			case "paper.json", "velocity.json":
				if !strings.Contains(s, "https://fill.papermc.io/v3/projects/") || !strings.Contains(s, "sha256sum -c") || !strings.Contains(s, "-A \"$ua\"") {
					t.Fatal("PaperMC download without Fill v3, User-Agent or SHA-256 check")
				}
			case "vanilla.json":
				if !strings.Contains(s, "piston-meta.mojang.com") || !strings.Contains(s, "sha1sum -c") {
					t.Fatal("vanilla download without Mojang's manifest or SHA-1 check")
				}
			}
			if !strings.Contains(s, `mv -f "$SERVER_JARFILE.part" "$SERVER_JARFILE"`) || !strings.Contains(s, "set -eu") {
				t.Fatal("the jar is not verified before it replaces the old one, or errors are ignored")
			}
			if def.Images[0].JavaMajor == nil || *def.Images[0].JavaMajor != 25 {
				t.Fatalf("the default image must run Java 25 (current Minecraft needs it): %+v", def.Images[0])
			}
			p := filepath.Join(dir, name+".sh")
			if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.CommandContext(t.Context(), "/bin/sh", "-n", p).CombinedOutput(); err != nil { //nolint:gosec // test file
				t.Fatalf("sh -n: %v %s", err, out)
			}
		})
	}
}

// The checker itself: package installs and unknown tools are found.
func TestCommandWords(t *testing.T) {
	got := commandWords("#!/bin/ash\nset -eu\nx=$(curl -s 'a | b' | jq -r '.x') && wget y\napk add jq\ncat > f <<'T'\nnot a command\nT\nget() { curl -fsSL \"$1\"; }\n")
	want := []string{"set", "curl", "jq", "wget", "apk", "cat", "curl", "}"}
	if !slices.Equal(got, want) {
		t.Fatalf("commandWords %q, want %q", got, want)
	}
}
