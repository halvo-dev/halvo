// Command nodenet is the network fixture of the second E2E node (SPEC-0011
// D40, D43; TASK-0110). The second node runs in a privileged docker:dind
// container with its own network namespace, so the harness needs a few
// pieces of plumbing that no product code provides:
//
//	nodenet cert -dir DIR -name NAME -ip IP [-ip IP]
//	    writes DIR/NAME.crt (0644) and DIR/NAME.key (0600), a self-signed
//	    P-256 data-path certificate, each through a rename, and prints the
//	    SHA-256 of its SubjectPublicKeyInfo in hex (the pin of D40).
//	nodenet relay -listen ADDR -connect ADDR -control SOCK
//	    a TCP relay whose directions can be held, whose connections can be
//	    cut and whose upstream can be switched through its control socket.
//	nodenet decoy -listen ADDR -control SOCK
//	    a TLS endpoint with its own throw-away certificate that counts the
//	    connections and HTTP requests that reach it (D28: a source with the
//	    target's pin must never send a request to it).
//	nodenet tls -listen ADDR -connect ADDR -cert FILE -key FILE
//	    ends TLS with the certificate and passes the plain bytes on, so an
//	    HTTP server behind it is also an https one (SPEC-0014 D78).
//	nodenet ctl -control SOCK COMMAND [ARG]
//	    sends one control command and prints the answer.
//
// Relay commands: "pass" (release both directions and every hold-after,
// accept again), "hold up|down" and "release up|down" (up = client to
// upstream), "hold-after N"
// (new connections hold their up direction once N bytes went up; 0 turns it
// off), "cut" (close every connection and every new one until "pass"),
// "upstream ADDR" (new connections dial ADDR) and "stats". Decoy command:
// "stats". A held direction keeps the chunk it read and reads nothing more,
// so TCP flow control holds the rest in the kernel buffers; "cut" drops it.
//
// The control socket is created 0600 by the process's user; nothing on it
// is authenticated beyond that, so it lives in a private directory.
package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	exitOK = iota
	exitUsage
	exitFailed
)

// maxCommand bounds one control line.
const maxCommand = 512

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: nodenet cert|relay|decoy|tls|ctl …")
		return exitUsage
	}
	var err error
	switch args[0] {
	case "cert":
		err = certCommand(args[1:], stdout, stderr)
	case "relay":
		err = relayCommand(ctx, args[1:], stderr)
	case "decoy":
		err = decoyCommand(ctx, args[1:], stderr)
	case "tls":
		err = tlsCommand(ctx, args[1:], stderr)
	case "ctl":
		err = ctlCommand(ctx, args[1:], stdout, stderr)
	default:
		_, _ = fmt.Fprintln(stderr, "unknown command", strconv.Quote(args[0]))
		return exitUsage
	}
	var usage usageError
	switch {
	case err == nil:
		return exitOK
	case errors.As(err, &usage):
		_, _ = fmt.Fprintln(stderr, "usage:", usage.Error())
		return exitUsage
	default:
		_, _ = fmt.Fprintln(stderr, "nodenet:", err)
		return exitFailed
	}
}

type usageError string

func (e usageError) Error() string { return string(e) }

type addrList []netip.Addr

func (l *addrList) String() string { return fmt.Sprint(*l) }

func (l *addrList) Set(v string) error {
	a, err := netip.ParseAddr(v)
	if err != nil || a.Zone() != "" {
		return errors.New("an IP literal")
	}
	*l = append(*l, a)
	return nil
}

var certName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func certCommand(args []string, stdout, stderr io.Writer) error {
	f := flag.NewFlagSet("cert", flag.ContinueOnError)
	f.SetOutput(stderr)
	dir := f.String("dir", "", "directory of the certificate and key")
	name := f.String("name", "", "file name stem")
	var ips addrList
	f.Var(&ips, "ip", "IP address of the certificate (repeatable)")
	if err := f.Parse(args); err != nil || f.NArg() != 0 || *dir == "" || !certName.MatchString(*name) || len(ips) == 0 {
		return usageError("nodenet cert -dir DIR -name NAME -ip IP [-ip IP]")
	}
	certPEM, keyPEM, spki, err := newCertificate(ips, time.Now())
	if err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(*dir, *name+".crt"), certPEM, 0o644); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(*dir, *name+".key"), keyPEM, 0o600); err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, hex.EncodeToString(spki))
	return err
}

// newCertificate returns a self-signed P-256 certificate for ips, its key
// (PKCS #8) and the SHA-256 of its SubjectPublicKeyInfo.
func newCertificate(ips []netip.Addr, now time.Time) (certPEM, keyPEM, spki []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "halvo-e2e-node"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(7 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, a := range ips {
		tmpl.IPAddresses = append(tmpl.IPAddresses, net.IP(a.AsSlice()))
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, nil, err
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, nil, err
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, nil, err
	}
	sum := sha256.Sum256(parsed.RawSubjectPublicKeyInfo)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}), sum[:], nil
}

// writeAtomic replaces path through a temporary file in the same directory.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func validAddr(s string) bool {
	_, err := netip.ParseAddrPort(s)
	return err == nil
}

func relayCommand(ctx context.Context, args []string, stderr io.Writer) error {
	f := flag.NewFlagSet("relay", flag.ContinueOnError)
	f.SetOutput(stderr)
	listen := f.String("listen", "", "ip:port to accept on")
	connect := f.String("connect", "", "ip:port to dial for each connection")
	control := f.String("control", "", "control socket path")
	if err := f.Parse(args); err != nil || f.NArg() != 0 || !validAddr(*listen) || !validAddr(*connect) || *control == "" {
		return usageError("nodenet relay -listen IP:PORT -connect IP:PORT -control SOCK")
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", *listen)
	if err != nil {
		return err
	}
	r := newRelay(*connect)
	return serve(ctx, l, *control, r.accept, r.command, r.closeAll)
}

// serve accepts on l and runs the control socket until ctx ends.
func serve(ctx context.Context, l net.Listener, control string, accept func(context.Context, net.Conn), command func(string) string, stop func()) error {
	cl, err := listenControl(ctx, control)
	if err != nil {
		_ = l.Close()
		return err
	}
	go func() {
		<-ctx.Done()
		_ = l.Close()
		_ = cl.Close()
	}()
	go controlLoop(cl, command)
	defer stop()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go accept(ctx, c)
	}
}

func listenControl(ctx context.Context, path string) (net.Listener, error) {
	_ = os.Remove(path) // a stale socket of an earlier run of this process
	old := syscall.Umask(0o077)
	l, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	return l, os.Chmod(path, 0o600)
}

func controlLoop(l net.Listener, command func(string) string) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer func() { _ = c.Close() }()
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			line, err := bufio.NewReader(io.LimitReader(c, maxCommand)).ReadString('\n')
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, command(strings.TrimSpace(line))+"\n")
		}()
	}
}

func ctlCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	f := flag.NewFlagSet("ctl", flag.ContinueOnError)
	f.SetOutput(stderr)
	control := f.String("control", "", "control socket path")
	if err := f.Parse(args); err != nil || *control == "" || f.NArg() < 1 || f.NArg() > 2 {
		return usageError("nodenet ctl -control SOCK COMMAND [ARG]")
	}
	line := strings.Join(f.Args(), " ")
	if len(line) >= maxCommand || strings.ContainsAny(line, "\r\n") {
		return usageError("one short control command")
	}
	answer, err := sendControl(ctx, *control, line)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(stdout, answer); err != nil {
		return err
	}
	if !strings.HasPrefix(answer, "ok") {
		return errors.New("control command refused")
	}
	return nil
}

func sendControl(ctx context.Context, path, line string) (string, error) {
	c, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", path)
	if err != nil {
		return "", err
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, line+"\n"); err != nil {
		return "", err
	}
	answer, err := bufio.NewReader(io.LimitReader(c, 4096)).ReadString('\n')
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(answer), nil
}

// relay forwards TCP connections; mu guards every field and the per-pair
// state, cond wakes held pumps.
type relay struct {
	mu        sync.Mutex
	cond      *sync.Cond
	upstream  string
	hold      [2]bool // global hold per direction
	holdAfter int64
	cutting   bool
	pairs     map[*pair]struct{}
	accepted  int
	bytes     [2]int64
}

const (
	up   = 0 // client → upstream
	down = 1 // upstream → client
)

type pair struct {
	conns     [2]net.Conn // [0] client, [1] upstream
	holdAfter int64
	sentUp    int64
	heldUp    bool // the hold-after threshold was reached
	waiting   [2]bool
	closed    bool
}

func newRelay(upstream string) *relay {
	r := &relay{upstream: upstream, pairs: map[*pair]struct{}{}}
	r.cond = sync.NewCond(&r.mu)
	return r
}

func (r *relay) accept(ctx context.Context, client net.Conn) {
	r.mu.Lock()
	r.accepted++
	cutting, target, holdAfter := r.cutting, r.upstream, r.holdAfter
	r.mu.Unlock()
	if cutting {
		_ = client.Close()
		return
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	server, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		_ = client.Close()
		return
	}
	p := &pair{conns: [2]net.Conn{client, server}, holdAfter: holdAfter}
	r.mu.Lock()
	if r.cutting {
		r.mu.Unlock()
		_ = client.Close()
		_ = server.Close()
		return
	}
	r.pairs[p] = struct{}{}
	r.mu.Unlock()
	done := make(chan struct{}, 2)
	go func() { r.pump(p, up); done <- struct{}{} }()
	go func() { r.pump(p, down); done <- struct{}{} }()
	<-done
	r.closePair(p)
	<-done
	r.mu.Lock()
	delete(r.pairs, p)
	r.mu.Unlock()
}

// held reports whether direction dir of p must wait (mu held).
func (r *relay) held(p *pair, dir int) bool {
	if r.hold[dir] {
		return true
	}
	if dir == up && p.holdAfter > 0 && p.sentUp >= p.holdAfter {
		p.heldUp = true
	}
	return dir == up && p.heldUp
}

func (r *relay) pump(p *pair, dir int) {
	src, dst := p.conns[0], p.conns[1]
	if dir == down {
		src, dst = p.conns[1], p.conns[0]
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			r.mu.Lock()
			for !p.closed && r.held(p, dir) {
				p.waiting[dir] = true
				r.cond.Wait()
			}
			p.waiting[dir] = false
			closed := p.closed
			r.mu.Unlock()
			if closed {
				return
			}
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
			r.mu.Lock()
			r.bytes[dir] += int64(n)
			if dir == up {
				p.sentUp += int64(n)
			}
			r.mu.Unlock()
		}
		if err != nil {
			if dir == up {
				// Half-close: the upstream sees the client's end of data.
				if c, ok := dst.(interface{ CloseWrite() error }); ok {
					_ = c.CloseWrite()
				}
			}
			return
		}
	}
}

func (r *relay) closePair(p *pair) {
	r.mu.Lock()
	p.closed = true
	r.cond.Broadcast()
	r.mu.Unlock()
	_ = p.conns[0].Close()
	_ = p.conns[1].Close()
}

func (r *relay) closeAll() {
	r.mu.Lock()
	pairs := make([]*pair, 0, len(r.pairs))
	for p := range r.pairs {
		pairs = append(pairs, p)
	}
	r.mu.Unlock()
	for _, p := range pairs {
		r.closePair(p)
	}
}

func direction(s string) (int, bool) {
	switch s {
	case "up":
		return up, true
	case "down":
		return down, true
	}
	return 0, false
}

func (r *relay) command(line string) string {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return "error empty command"
	}
	switch {
	case fields[0] == "pass" && len(fields) == 1:
		r.mu.Lock()
		r.cutting = false
		r.hold = [2]bool{}
		// pass is the neutral state: no hold of any kind, also for new
		// connections, so no flow inherits the previous one's hold-after.
		r.holdAfter = 0
		for p := range r.pairs {
			p.heldUp, p.holdAfter = false, 0
		}
		r.cond.Broadcast()
		r.mu.Unlock()
	case (fields[0] == "hold" || fields[0] == "release") && len(fields) == 2:
		dir, ok := direction(fields[1])
		if !ok {
			return "error direction must be up or down"
		}
		r.mu.Lock()
		r.hold[dir] = fields[0] == "hold"
		if fields[0] == "release" && dir == up {
			for p := range r.pairs {
				p.heldUp, p.holdAfter = false, 0
			}
		}
		r.cond.Broadcast()
		r.mu.Unlock()
	case fields[0] == "hold-after" && len(fields) == 2:
		n, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || n < 0 {
			return "error hold-after needs a byte count"
		}
		r.mu.Lock()
		r.holdAfter = n
		r.mu.Unlock()
	case fields[0] == "cut" && len(fields) == 1:
		r.mu.Lock()
		r.cutting = true
		r.mu.Unlock()
		r.closeAll()
	case fields[0] == "upstream" && len(fields) == 2:
		if !validAddr(fields[1]) {
			return "error upstream must be ip:port"
		}
		r.mu.Lock()
		r.upstream = fields[1]
		r.mu.Unlock()
	case fields[0] == "stats" && len(fields) == 1:
		r.mu.Lock()
		defer r.mu.Unlock()
		held := 0
		for p := range r.pairs {
			if p.waiting[up] || p.waiting[down] {
				held++
			}
		}
		return fmt.Sprintf("ok conns=%d accepted=%d held=%d up=%d down=%d", len(r.pairs), r.accepted, held, r.bytes[up], r.bytes[down])
	default:
		return "error unknown command"
	}
	return "ok"
}

func tlsCommand(ctx context.Context, args []string, stderr io.Writer) error {
	f := flag.NewFlagSet("tls", flag.ContinueOnError)
	f.SetOutput(stderr)
	listen := f.String("listen", "", "ip:port to accept on")
	connect := f.String("connect", "", "ip:port of the plain server")
	cert := f.String("cert", "", "PEM file of the certificate")
	key := f.String("key", "", "PEM file of the key")
	if err := f.Parse(args); err != nil || f.NArg() != 0 || !validAddr(*listen) || !validAddr(*connect) || *cert == "" || *key == "" {
		return usageError("nodenet tls -listen IP:PORT -connect IP:PORT -cert FILE -key FILE")
	}
	pair, err := tls.LoadX509KeyPair(*cert, *key)
	if err != nil {
		return err
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", *listen)
	if err != nil {
		return err
	}
	l = tls.NewListener(l, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}})
	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go endTLS(ctx, c, *connect)
	}
}

// endTLS joins one TLS connection with a new one to the plain server. It is
// over when the server has answered and closed, or when ctx ends.
func endTLS(ctx context.Context, c net.Conn, connect string) {
	defer func() { _ = c.Close() }()
	up, err := (&net.Dialer{}).DialContext(ctx, "tcp", connect)
	if err != nil {
		return
	}
	defer func() { _ = up.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = up.Close() })
	defer stop()
	go func() { _, _ = io.Copy(up, c) }()
	_, _ = io.Copy(c, up)
}

// decoy is a TLS endpoint with a certificate nobody pins.
type decoy struct {
	mu          sync.Mutex
	connections int
	requests    int
}

func decoyCommand(ctx context.Context, args []string, stderr io.Writer) error {
	f := flag.NewFlagSet("decoy", flag.ContinueOnError)
	f.SetOutput(stderr)
	listen := f.String("listen", "", "ip:port to accept on")
	control := f.String("control", "", "control socket path")
	if err := f.Parse(args); err != nil || f.NArg() != 0 || !validAddr(*listen) || *control == "" {
		return usageError("nodenet decoy -listen IP:PORT -control SOCK")
	}
	ap := netip.MustParseAddrPort(*listen)
	certPEM, keyPEM, _, err := newCertificate([]netip.Addr{ap.Addr()}, time.Now())
	if err != nil {
		return err
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return err
	}
	d := &decoy{}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			d.mu.Lock()
			d.requests++
			d.mu.Unlock()
			http.Error(w, "decoy", http.StatusServiceUnavailable)
		}),
		ReadHeaderTimeout: 5 * time.Second,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}},
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateNew {
				d.mu.Lock()
				d.connections++
				d.mu.Unlock()
			}
		},
		ErrorLog: nil,
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", *listen)
	if err != nil {
		return err
	}
	cl, err := listenControl(ctx, *control)
	if err != nil {
		_ = l.Close()
		return err
	}
	go controlLoop(cl, d.command)
	go func() {
		<-ctx.Done()
		_ = cl.Close()
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(stop)
	}()
	if err := srv.ServeTLS(l, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (d *decoy) command(line string) string {
	if line != "stats" {
		return "error unknown command"
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return fmt.Sprintf("ok connections=%d requests=%d", d.connections, d.requests)
}
