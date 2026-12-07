// Command lanlisten is the LAN side of the SPEC-0013 macvlan smoke test
// (TASK-0126, D29): TCP listeners on fixed addresses that answer every
// connection with one line, so a probe can tell "reachable" from "dropped".
//
// The harness runs it as root inside the gateway netns halvo-lan (the
// internet-like and the metadata address live there) and as the runner in
// the root netns (stand-ins on the host's addresses at the daemon's, SFTP's
// and the panel's ports). It never runs a shell and binds only the
// addresses it is given.
//
//	lanlisten [-max 30m] <ip:port>...
//
// Every connection gets "lanlisten <ip:port>\n" and is closed. "ready" goes
// to stdout once every address is bound. It exits 0 when stdin reaches EOF
// (the harness closes it, or the harness process died), on SIGTERM or
// SIGINT, or after -max; 1 on a usage error, 2 when an address cannot be
// bound.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

const (
	exitOK = iota
	exitUsage
	exitBind
)

// maxListeners bounds the addresses of one run.
const maxListeners = 32

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// Banner is the line a listener on addr answers with.
func Banner(addr netip.AddrPort) string { return "lanlisten " + addr.String() + "\n" }

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("lanlisten", flag.ContinueOnError)
	flags.SetOutput(stderr)
	maxLife := flags.Duration("max", 30*time.Minute, "exit after this time at the latest")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if flags.NArg() == 0 || flags.NArg() > maxListeners || *maxLife <= 0 || *maxLife > 2*time.Hour {
		_, _ = fmt.Fprintln(stderr, "usage: lanlisten [-max 30m] <ip:port>...")
		return exitUsage
	}
	addrs := make([]netip.AddrPort, 0, flags.NArg())
	for _, a := range flags.Args() {
		ap, err := netip.ParseAddrPort(a)
		if err != nil || ap.Port() == 0 {
			_, _ = fmt.Fprintf(stderr, "lanlisten: invalid address %q\n", a)
			return exitUsage
		}
		addrs = append(addrs, ap)
	}
	ctx, cancel := context.WithTimeout(ctx, *maxLife)
	defer cancel()

	var listeners []net.Listener
	defer func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}()
	for _, ap := range addrs {
		l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", ap.String())
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "lanlisten: listen %s: %v\n", ap, err)
			return exitBind
		}
		listeners = append(listeners, l)
	}
	var wg sync.WaitGroup
	for i, l := range listeners {
		wg.Go(func() { serve(l, Banner(addrs[i])) })
	}
	_, _ = fmt.Fprintln(stdout, "ready")

	// stdin EOF (or any read error) ends the run like a signal.
	go func() {
		_, _ = io.Copy(io.Discard, stdin)
		cancel()
	}()
	<-ctx.Done()
	for _, l := range listeners {
		_ = l.Close()
	}
	wg.Wait()
	return exitOK
}

func serve(l net.Listener, banner string) {
	for {
		conn, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// A transient error (e.g. EMFILE): back off instead of spinning.
			time.Sleep(10 * time.Millisecond) //nolint:forbidigo // accept backoff of a helper binary, not a test wait
			continue
		}
		go func() {
			defer func() { _ = conn.Close() }()
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			_, _ = io.WriteString(conn, banner)
		}()
	}
}
