package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// runner runs a built binary with arguments and returns its combined
// output (stdout and stderr in write order); tests replace it.
type runner func(ctx context.Context, binary string, args ...string) (string, error)

// buildBinaries builds halvo and halvod (release build, no tags) into dir.
func buildBinaries(ctx context.Context, root, dir string) (map[string]string, error) {
	out := map[string]string{}
	for _, name := range []string{"halvo", "halvod"} {
		bin := filepath.Join(dir, name)
		cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-o", bin, "./cmd/"+name) //nolint:gosec // fixed arguments
		cmd.Dir = root
		// No network: a missing module fails the build instead of a download.
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("go build ./cmd/%s: %w: %s", name, err, stderr.String())
		}
		out[name] = bin
	}
	return out, nil
}

// execRunner runs the binary with an empty environment, so neither the
// host's /etc/halvo files nor HALVO_* variables change the output.
func execRunner(ctx context.Context, binary string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...) //nolint:gosec // the binaries this tool built
	cmd.Env = []string{}
	cmd.Dir = os.TempDir()
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	if _, ok := errors.AsType[*exec.ExitError](err); ok {
		err = nil // help output ends with a usage exit code
	}
	if ctx.Err() != nil {
		return "", fmt.Errorf("%s %s: %w", filepath.Base(binary), strings.Join(args, " "), ctx.Err())
	}
	if err == nil && !helpLike(buf.String()) {
		return "", fmt.Errorf("%s %s: the output is not help text, so the command may have run: %q", filepath.Base(binary), strings.Join(args, " "), clip(buf.String()))
	}
	return buf.String(), err
}

// helpLike reports output a command prints when it only shows its usage:
// the flag package's "Usage of", a "usage:" line, or halvod's refusal of
// unknown flags.
func helpLike(out string) bool {
	for _, prefix := range []string{"Usage of ", "usage:", "invalid halvod"} {
		if strings.HasPrefix(out, prefix) {
			return true
		}
	}
	return false
}

var commandWord = regexp.MustCompile(`^[a-z][a-z0-9-]*(\|[a-z][a-z0-9-]*)*$`)

// usageCommands extracts the command paths of a usage text: each line
// "  <binary> word word|word … [flags]" gives the words before the first
// flag, placeholder or bracket; a|b expands to two commands.
func usageCommands(binary, usage string) [][]string {
	var out [][]string
	seen := map[string]bool{}
	for line := range strings.SplitSeq(usage, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] == "usage:" {
			fields = fields[1:]
		}
		if len(fields) < 2 || fields[0] != binary {
			continue
		}
		paths := words([][]string{{}}, fields[1:])
		// "a sub1 [flags] | sub2 [flags]": every later alternative replaces
		// the last word of the first.
		if alts := strings.Split(line, " | "); len(alts) > 1 && len(paths) == 1 && len(paths[0]) > 1 {
			base := paths[0][:len(paths[0])-1]
			for _, alt := range alts[1:] {
				for _, p := range words([][]string{slices.Clone(base)}, strings.Fields(alt)) {
					if len(p) > len(base) {
						paths = append(paths, p)
					}
				}
			}
		}
		for _, p := range paths {
			key := strings.Join(p, " ")
			if len(p) > 0 && !seen[key] {
				seen[key] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// words appends the leading command words of fields to every path; a|b
// expands to one path per alternative.
func words(paths [][]string, fields []string) [][]string {
	for _, w := range fields {
		if !commandWord.MatchString(w) {
			break
		}
		var next [][]string
		for _, p := range paths {
			for alt := range strings.SplitSeq(w, "|") {
				next = append(next, append(slices.Clone(p), alt))
			}
		}
		paths = next
	}
	return paths
}

// cliReference renders docs/operator/reference/cli.md from the binaries'
// help output; halvod's flag tables come from its flag definitions, since
// halvod prints no flag list (finding recorded in TASK-0157).
func cliReference(ctx context.Context, s *source, bins map[string]string, run runner) (string, error) {
	var b strings.Builder
	b.WriteString(generatedHeader("CLI reference",
		"The commands of `halvo` (panel and administration) and `halvod` (node daemon) with their help output, exactly as the binaries of this source tree print it. Configuration variables are in the [configuration key reference](config.md)."))

	// halvo: `halvo help` prints the usage of every command.
	usage, err := run(ctx, bins["halvo"], "help", "--env-file=")
	if err != nil {
		return "", err
	}
	commands := usageCommands("halvo", usage)
	if len(commands) == 0 {
		return "", errors.New("halvo help lists no command")
	}
	b.WriteString("## halvo\n\n`halvo help`:\n\n")
	b.WriteString(fence(usage))
	b.WriteString("Commands:\n\n")
	for _, c := range commands {
		name := "halvo " + strings.Join(c, " ")
		fmt.Fprintf(&b, "- [`%s`](#%s)\n", name, slug(name))
	}
	b.WriteString("\n")
	for _, c := range commands {
		name := "halvo " + strings.Join(c, " ")
		// -h before --env-file=: commands without an env file stop at -h;
		// the others drop --env-file= first, so no host file is read.
		out, err := run(ctx, bins["halvo"], append(slices.Clone(c), "-h", "--env-file=")...)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "### %s\n\n`%s -h`:\n\n", name, name)
		b.WriteString(fence(out))
	}

	// halvod: the usage of `halvod` without a command lists the commands;
	// `halvod <command> -h` prints a usage line for commands with
	// subcommands.
	usage, err = run(ctx, bins["halvod"])
	if err != nil {
		return "", err
	}
	top := usageCommands("halvod", usage)
	if len(top) == 0 {
		return "", errors.New("halvod lists no command")
	}
	df, err := loadDaemonFlags(s)
	if err != nil {
		return "", err
	}
	b.WriteString("## halvod\n\n`halvod` (no command):\n\n")
	b.WriteString(fence(usage))
	b.WriteString("The flag tables below are generated from the flag definitions in `" + daemonConfigDir + "`; every flag of `enroll`, `run`, `doctor` and `uninstall` also has a `HALVOD_*` environment form ([daemon keys](config.md#daemon-etchalvohalvodenv)).\n\n")
	type cmdHelp struct {
		path []string
		help string
	}
	var all []cmdHelp
	for _, c := range top {
		out, err := run(ctx, bins["halvod"], append(slices.Clone(c), "-h")...)
		if err != nil {
			return "", err
		}
		subs := usageCommands("halvod", out)
		var deeper [][]string
		for _, sc := range subs {
			if len(sc) > len(c) && slices.Equal(sc[:len(c)], c) {
				deeper = append(deeper, sc)
			}
		}
		if len(deeper) == 0 {
			all = append(all, cmdHelp{c, out})
			continue
		}
		for _, sc := range deeper {
			sub, err := run(ctx, bins["halvod"], append(slices.Clone(sc), "-h")...)
			if err != nil {
				return "", err
			}
			all = append(all, cmdHelp{sc, out + sub})
		}
	}
	b.WriteString("Commands:\n\n")
	for _, c := range all {
		name := "halvod " + strings.Join(c.path, " ")
		fmt.Fprintf(&b, "- [`%s`](#%s)\n", name, slug(name))
	}
	b.WriteString("\n")
	for _, c := range all {
		name := "halvod " + strings.Join(c.path, " ")
		sub := ""
		if len(c.path) > 1 {
			sub = strings.Join(c.path[1:], " ")
		}
		flags, err := df.flags(c.path[0], sub)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "### %s\n\n`%s -h`:\n\n", name, name)
		b.WriteString(fence(c.help))
		if len(flags) == 0 {
			b.WriteString("No flags.\n\n")
			continue
		}
		b.WriteString("| Flag | Type | Default | Description |\n|---|---|---|---|\n")
		for _, f := range flags {
			fmt.Fprintf(&b, "| `--%s` | %s | %s | %s |\n", f.Name, strings.ToLower(f.Kind), code(f.Default), cell(f.Usage))
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}

// fence wraps output in a text code block. Tabs are expanded (tab stops of
// 8): the flag package indents usage lines with spaces and a tab, which
// git diff --check reports as "space before tab".
func fence(s string) string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		s = "(no output)"
	}
	return "```text\n" + expandTabs(s) + "\n```\n\n"
}

func expandTabs(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if !strings.Contains(line, "\t") {
			continue
		}
		var b strings.Builder
		col := 0
		for _, r := range line {
			if r == '\t' {
				n := 8 - col%8
				b.WriteString(strings.Repeat(" ", n))
				col += n
				continue
			}
			b.WriteRune(r)
			col++
		}
		lines[i] = b.String()
	}
	return strings.Join(lines, "\n")
}
