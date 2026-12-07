// Command halvo is the Halvo Panel and command-line tool (SPEC-0001 § CLI).
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/platform/config"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Main(ctx, os.Args[1:], cli.IO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Env: os.Getenv,
		DefaultEnvFile: config.DefaultEnvFile, DefaultCredentialsDir: config.DefaultCredentialsDir})
	stop()
	os.Exit(code)
}
