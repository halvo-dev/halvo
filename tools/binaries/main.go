// Command binaries installs verified backup executables for development and CI.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/halvo/halvo/internal/shared/binaries"
)

func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
func run() error {
	if len(os.Args) < 2 || os.Args[1] != "fetch" {
		return fmt.Errorf("usage: binaries fetch [-platform linux/amd64|linux/arm64] [-dir .cache/binaries]")
	}
	flags := flag.NewFlagSet("fetch", flag.ContinueOnError)
	platform := flags.String("platform", binaries.Platform(), "target platform")
	dir := flags.String("dir", ".cache/binaries", "verified output directory")
	if e := flags.Parse(os.Args[2:]); e != nil {
		return e
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected fetch arguments")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	for _, name := range []string{"restic", "rest-server", "rclone"} {
		if e := binaries.Fetch(ctx, name, *platform, *dir); e != nil {
			return fmt.Errorf("fetch %s: %w", name, e)
		}
		fmt.Printf("verified %s (%s)\n", name, *platform)
	}
	return nil
}
