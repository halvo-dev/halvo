// Command portprobe is the game-port client of the E2E network flow
// (SPEC-0005 AC-36, TASK-0046).
//
// It connects to a published allocation the way a player's client would and
// prints the first line the server answers. The test server's `listen`
// command answers a TCP connection with "halvo-test-server tcp <port>" and a
// UDP datagram with "halvo-test-server udp <port>". The harness runs it where
// the allocation's address is reachable: on the host in the sudo node mode,
// inside the node container (the Docker VM's network) in the container mode
// (test/e2e/harness/network.ts).
//
//	portprobe [-timeout 2s] [-source <ip>] tcp|udp <ip:port>
//
// -source binds the connection to a local address (SPEC-0013 TASK-0126: the
// macvlan flow's positive controls connect from a pool address of the LAN
// gateway netns).
//
// Output: "answer <first line>" on success; nothing else on stdout.
// Exit codes: 0 answered, 1 usage error, 2 refused or no answer within the
// timeout (the port is not published or nothing listens behind it).
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"
)

const (
	exitOK = iota
	exitUsage
	exitNoAnswer
)

// maxLine bounds the answer that is read; the test server's is ~30 bytes.
const maxLine = 512

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("portprobe", flag.ContinueOnError)
	flags.SetOutput(stderr)
	timeout := flags.Duration("timeout", 2*time.Second, "time for the connection and the answer")
	source := flags.String("source", "", "local address to connect from (a literal IP)")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	var local netip.Addr
	if *source != "" {
		a, err := netip.ParseAddr(*source)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "portprobe: -source must be a literal IP address")
			return exitUsage
		}
		local = a
	}
	if flags.NArg() != 2 || *timeout <= 0 || *timeout > time.Minute {
		_, _ = fmt.Fprintln(stderr, "usage: portprobe [-timeout 2s] [-source <ip>] tcp|udp <ip:port>")
		return exitUsage
	}
	network := flags.Arg(0)
	addr, err := netip.ParseAddrPort(flags.Arg(1))
	if err != nil || (network != "tcp" && network != "udp") {
		_, _ = fmt.Fprintln(stderr, "usage: portprobe [-timeout 2s] [-source <ip>] tcp|udp <ip:port>")
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	line, err := probe(ctx, network, addr, local)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "no answer from %s %s: %v\n", network, addr, err)
		return exitNoAnswer
	}
	_, _ = fmt.Fprintf(stdout, "answer %s\n", line)
	return exitOK
}

// probe connects, sends one line on UDP (TCP servers speak first) and reads
// the first answer line before ctx ends.
func probe(ctx context.Context, network string, addr netip.AddrPort, local netip.Addr) (string, error) {
	d := &net.Dialer{}
	if local.IsValid() {
		if network == "udp" {
			d.LocalAddr = net.UDPAddrFromAddrPort(netip.AddrPortFrom(local, 0))
		} else {
			d.LocalAddr = net.TCPAddrFromAddrPort(netip.AddrPortFrom(local, 0))
		}
	}
	conn, err := d.DialContext(ctx, network, addr.String())
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return "", err
		}
	}
	if network == "udp" {
		if _, err := io.WriteString(conn, "halvo-e2e portprobe\n"); err != nil {
			return "", err
		}
	}
	line, err := bufio.NewReaderSize(io.LimitReader(conn, maxLine), maxLine).ReadString('\n')
	// EOF after a partial line still counts as an answer.
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", err
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return "", errors.New("empty answer")
	}
	return line, nil
}
