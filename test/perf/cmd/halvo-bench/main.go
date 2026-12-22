// Command halvo-bench runs the opt-in SPEC-0004 benchmark. Ordinary go test
// never starts a fixture, downloads an artifact or mutates the host.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/halvo/halvo/test/perf/harness"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "halvo-bench:", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) < 2 {
		return errors.New("usage: halvo-bench prepare|run|report")
	}
	f := flag.NewFlagSet(os.Args[1], flag.ContinueOnError)
	root := f.String("root", "test/perf", "benchmark directory")
	own := f.Bool("i-own-this-host", false, "allow benchmark host changes; never use a production host")
	profile := f.String("profile", "validation", "smoke, absolute, validation or gate")
	variant := f.String("variant", "all", "all or a single variant")
	config := f.String("config", "", "fixture configuration (benchmark-owned servers only)")
	input := f.String("input", "test/perf/results", "raw result directory")
	output := f.String("output", "report", "basename under <root>/results (.json and .md)")
	if err := f.Parse(os.Args[2:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	abs, err := filepath.Abs(*root)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	switch os.Args[1] {
	case "prepare":
		if err = harness.CheckSafety(*own, os.Stat); err != nil {
			return err
		}
		if err = harness.CheckDockerTarget(os.Getenv); err != nil {
			return err
		}
		p, err := harness.GetProfile(*profile)
		if err != nil {
			return err
		}
		return harness.PrepareProfile(ctx, abs, p, harness.OSExecutor{})
	case "run":
		if err = harness.CheckSafety(*own, os.Stat); err != nil {
			return err
		}
		if err = harness.CheckDockerTarget(os.Getenv); err != nil {
			return err
		}
		if *config == "" {
			return errors.New("--config is required")
		}
		p, err := harness.GetProfile(*profile)
		if err != nil {
			return err
		}
		return harness.Run(ctx, abs, *config, *variant, p, harness.OSExecutor{})
	case "report":
		paths, err := filepath.Glob(filepath.Join(*input, "*", "measurement.json"))
		if err != nil {
			return err
		}
		if len(paths) == 0 {
			paths, err = filepath.Glob(filepath.Join(*input, "*", "*", "measurement.json"))
			if err != nil {
				return err
			}
		}
		var runs []harness.Result
		for _, path := range paths {
			result, collectErr := harness.Collect(filepath.Dir(path))
			if collectErr != nil {
				return collectErr
			}
			runs = append(runs, result)
		}
		data, md, err := harness.MakeReport(runs)
		if err != nil {
			return err
		}
		return harness.WriteReport(abs, *output, data, md)
	default:
		return errors.New("unknown command")
	}
}
