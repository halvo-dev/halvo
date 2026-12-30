// Command halvod is the Halvo Daemon, which runs on every node.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/halvo/halvo/internal/daemon/archive/decoder"
	"github.com/halvo/halvo/internal/daemon/backup"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/platform"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/version"
)

// testCommands are the commands of test builds (e2e.go, halvo_e2e only);
// release builds have none.
var testCommands = map[string]func([]string) int{}

func main() {
	if len(os.Args) > 1 {
		if run, ok := testCommands[os.Args[1]]; ok {
			os.Exit(run(os.Args[2:]))
		}
	}
	// SPEC-0013 D4: the macvlan sandbox's only process; it only waits.
	if len(os.Args) == 2 && os.Args[1] == macvlan.HoldCommand {
		macvlan.Hold()
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "restic-sandbox" {
		if err := backup.RunSandbox(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	// SPEC-0003 D60: the archive helper and the sandbox that starts it. Both
	// say why they ended only by their exit code.
	if len(os.Args) > 1 && os.Args[1] == backup.ArchiveSandboxCommand {
		os.Exit(int(backup.RunArchiveSandbox(os.Args[2:]))) // returns only when it failed
	}
	if len(os.Args) == 2 && os.Args[1] == backup.ArchiveHelperCommand {
		os.Exit(decoder.Main())
	}
	if len(os.Args) == 2 && (os.Args[1] == "-version" || os.Args[1] == "--version") {
		fmt.Println(version.String("halvod"))
		return
	}

	slog.SetDefault(platform.NewLogger(os.Stderr))
	// SPEC-0017 D14: before the first file is read, which is the env file.
	if err := platform.PrepareImageRoot(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	c, err := config.Parse(os.Args[1:])
	if err == nil {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer cancel()
		switch c.Command {
		case "enroll":
			// SPEC-0012 D53: an unsafe state directory is refused, never
			// changed.
			if c.StateDir, err = platform.RequireStateDir(c.StateDir); err != nil {
				break
			}
			err = enroll.Enroll(ctx, enroll.Options{Dir: c.StateDir, Panel: c.Panel, Token: c.Token, Fingerprint: c.Fingerprint, Dev: c.Dev, Force: c.Force})
			if err != nil {
				// TASK-0186: node.sh tells an untrusted certificate (3) and a
				// refused token (4) apart by the exit code.
				fmt.Fprintln(os.Stderr, err)
				os.Exit(enroll.ExitCode(err))
			}
		case "doctor":
			os.Exit(platform.Doctor(ctx, c, os.Stdout))
		case "maintenance":
			// SPEC-0014 D24: image-prune and cleanup.
			code := 0
			if err = platform.WithDirs(c, func(c config.Config) error {
				code = platform.Maintenance(ctx, c, os.Stdout)
				return nil
			}); err == nil {
				os.Exit(code)
			}
		case "setup-docker":
			os.Exit(platform.SetupDocker(c, os.Stdout))
		case "version":
			err = platform.PrintVersion(os.Stdout, c.JSON)
		case "uninstall":
			os.Exit(platform.UninstallDirs(ctx, c, os.Stdin, os.Stdout))
		case "update-apply":
			// SPEC-0012 D16, D34: the transient updater unit; the logger
			// writes to its journal.
			err = platform.WithDirs(c, func(c config.Config) error { return platform.UpdateApply(ctx, c) })
		default:
			// SPEC-0014 D6: standard error (journald) or --log-file, at
			// --log-level.
			logger, closer, e := platform.ConfigureLogger(os.Stderr, c.LogFile, c.LogLevel)
			if e != nil {
				err = e
				break
			}
			slog.SetDefault(logger)
			err = platform.Run(ctx, c)
			if err != nil {
				// Review n3: with --log-file the fatal error reaches the
				// file too, not only standard error.
				logger.Error("halvod stopped", "error", err.Error())
			}
			_ = closer.Close()
		}
	}
	// TASK-0157 F1: -h/--help prints the flags and their defaults, exit 2
	// as for halvo and the flag package.
	var help *config.HelpError
	if errors.As(err, &help) {
		fmt.Fprint(os.Stderr, help.Usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		if len(os.Args) > 1 && (os.Args[1] == "doctor" || os.Args[1] == "setup-docker" || os.Args[1] == "uninstall") {
			os.Exit(2) // usage error (§ 13, § 5)
		}
		os.Exit(1)
	}
}
