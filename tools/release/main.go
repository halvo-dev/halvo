// Command release builds, checks, signs and verifies Halvo releases
// (SPEC-0012 D5–D7, D31, D32, D37, D46; TASK-0113).
//
// Usage (run from tools/release; the Taskfile tasks release:* wrap it):
//
//	release build    -src ../.. -out ../../dist -version 1.2.0 [flags]
//	release image    -src ../.. -dir ../../dist -version 1.2.0 -arch arm64
//	release assemble -src ../.. -dir ../../dist -version 1.2.0 [-previous FILE]
//	release index    -dir ../../dist -version 1.2.0 [-previous FILE]
//	release rebuild  -version 1.2.0 -repo OWNER/NAME -pubkeys a.pub[,b.pub] [flags]
//	release sign     -version 1.2.0 -repo OWNER/NAME -pubkeys a.pub[,b.pub] -seckey FILE -report FILE [flags]
//	release verify   -dir ../../dist -version 1.2.0
//	release digest   -file halvo-panel_1.2.0_linux_amd64.tar
//	release testkeys -out FILE PUBKEY...
//	release check    -root ../..
//	release protection [-repo OWNER/NAME] [-branch main]   (reads GitHub, Jonas only)
//
// The tool never signs with a key it holds and has no OpenPGP code of its
// own (D31, D46(1)). publish-channel writes only in the protected publish
// job, under its global concurrency group (D46(4)). Signing is two commands
// Jonas runs locally in two contexts (TASK-0337): `release rebuild` rebuilds
// the whole release from the tag, compares every copy in the draft and writes
// a rebuild report; `release sign`, as the dedicated signing user, runs no
// build code, checks the draft and the report again and only then calls the
// pinned minisign with his offline key (D6, D32).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var err error
	args := os.Args[2:]
	switch os.Args[1] {
	case "build":
		err = runBuild(ctx, args, os.Stdout)
	case "index":
		err = runIndex(args, os.Stdout)
	case "rebuild":
		err = runRebuild(ctx, args, os.Stdout)
	case "sign":
		err = runSign(ctx, args, os.Stdin, os.Stdout)
	case "verify":
		err = runVerify(ctx, args, os.Stdout)
	case "testkeys":
		err = runTestKeys(args)
	case "assemble":
		err = runAssemble(ctx, args, os.Stdout)
	case "image":
		err = runImage(ctx, args, os.Stdout)
	case "digest":
		err = runDigest(args, os.Stdout)
	case "check":
		err = runCheck(args, os.Stdout)
	case "protection":
		err = runProtection(ctx, args, os.Stdout)
	case "latest":
		err = runLatest(args, os.Stdout)
	case "advisories":
		err = runAdvisories(args, os.Stdout)
	case "publish-channel":
		err = runPublishChannel(ctx, args, os.Stdout)
	case "notes":
		err = runNotes(args, os.Stdout)
	default:
		usage()
	}
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "release:", err)
		}
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: release build|assemble|image|index|rebuild|sign|verify|digest|testkeys|check|protection|latest|advisories|publish-channel|notes [flags]")
	os.Exit(2)
}

// newFlags returns a flag set that reports errors instead of exiting.
func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("release "+name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}
