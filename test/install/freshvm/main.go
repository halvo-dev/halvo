// Command freshvm is the Go side of test/install/fresh-vm.sh, the fresh-VM
// acceptance run of SPEC-0012 (D25, D38(13), D38(14), D47(4); TASK-0119).
//
// The shell script owns the VM (cloud image, KVM, cloud-init, ssh); this
// command owns everything that needs Go:
//
//	freshvm keygen   -dir DIR                       throwaway minisign key of one run
//	freshvm sign     -key DIR FILE...               FILE.sigs (D1 format) for every FILE
//	freshvm channel  -key DIR -out FILE ...         a signed channel index (D2)
//	freshvm eggindex -key DIR -out FILE ...         a signed egg index (D24, D38(13))
//	freshvm tlscert  -dir DIR -ip ADDR              a throwaway CA and a server certificate
//	freshvm serve    -root DIR -addr ADDR ...       the local release and egg index host
//	freshvm flow     -ssh CMD -panel URL ...        the scenario against the VM
//
// The private key exists only in the run's work directory; the binaries of
// the run carry its public key through internal/shared/release/zz_testkeys.go
// (-tags halvo_testkeys, D32), never a production key (S-16, ADR-0024).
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
	args := os.Args[2:]
	var err error
	switch os.Args[1] {
	case "keygen":
		err = runKeygen(args)
	case "sign":
		err = runSign(args)
	case "channel":
		err = runChannel(args)
	case "eggindex":
		err = runEggIndex(args)
	case "tlscert":
		err = runTLSCert(args)
	case "serve":
		err = runServe(ctx, args)
	case "flow":
		err = runFlow(ctx, args)
	case "update":
		err = runUpdate(ctx, args)
	default:
		usage()
	}
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "freshvm:", err)
		}
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: freshvm keygen|sign|channel|eggindex|tlscert|serve|flow|update [flags]")
	os.Exit(2)
}

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("freshvm "+name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}
