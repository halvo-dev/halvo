// Command sftpclient is the SFTP client of the E2E suite (SPEC-0003 AC-44 to
// AC-46, TASK-0026).
//
// It connects to the daemon's SFTP listener with the panel password and
// pins the host key to the fingerprint the web UI shows, so a run proves
// that what the user is told to trust is what the daemon presents. The
// password is read from the first line of stdin, never from argv or the
// environment, and never printed (S-13). Output is one machine-readable line
// per result on stdout; the harness (test/e2e/harness/sftp.ts) parses it.
//
// With -auth publickey (SPEC-0009 D22, TASK-0089) the client offers only the
// publickey method with an Ed25519 key whose PEM private key (PKCS #8 or
// OpenSSH) is all of stdin, at most 16 KiB; it is never printed either.
//
//	sftpclient -addr 127.0.0.1:2022 -user <username>.<server_id> -fingerprint SHA256:… [-auth password|publickey] <command> [args]
//
// Commands:
//
//	ls <dir>                 "entry <type> <size> <mode> <name>" per entry, then "ok"
//	stat <path>              "stat <type> <size> <mode>"
//	get <remote> <local>     downloads, prints "sha256 <hex> <bytes>"
//	put <remote> <local>     uploads (create or truncate), prints "sha256 <hex> <bytes>"
//	fill <remote> <bytes>    uploads <bytes> of a deterministic pattern, prints "sha256 <hex> <bytes>"
//	fill-many <dir> <count> <bytes>
//	                         uploads <count> (1–1000) files <dir>/file-NNN.bin of <bytes> each over
//	                         one session, one "sha256 <hex> <bytes>" line per file, then "ok"
//	                         (SPEC-0008 AC-15: one SFTP session, so the daemon aggregates per minute)
//	hold                     prints "ready", then waits until the server ends the session, prints "closed"
//	rename <from> <to>       renames (never over an existing entry), prints "ok"
//	                         (SPEC-0014 AC-11: the egg denylist on SFTP renames, TASK-0138)
//
// Exit codes: 0 success, 1 usage or local error, 2 authentication failed,
// 3 host key mismatch, 4 the SFTP operation failed, 5 the connection failed.
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Exit codes; the harness maps them to outcomes.
const (
	exitOK = iota
	exitUsage
	exitAuth
	exitHostKey
	exitOperation
	exitConnect
)

// maxPassword matches the panel's password limit (SPEC-0003 § Contract delta).
const maxPassword = 1024

// maxPrivateKey bounds the PEM private key on stdin (-auth publickey).
const maxPrivateKey = 16 << 10

// Authentication methods (-auth).
const (
	authPassword  = "password"
	authPublicKey = "publickey"
)

var errHostKey = errors.New("host key does not match the pinned fingerprint")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

type options struct {
	addr, user, fingerprint, auth string
	timeout                       time.Duration
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sftpclient", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o options
	fs.StringVar(&o.addr, "addr", "", "host:port of the SFTP listener")
	fs.StringVar(&o.user, "user", "", "SFTP username <username>.<server_id>")
	fs.StringVar(&o.fingerprint, "fingerprint", "", "pinned host key fingerprint SHA256:<base64>")
	fs.StringVar(&o.auth, "auth", authPassword, "authentication method: password or publickey (Ed25519 PEM key on stdin)")
	fs.DurationVar(&o.timeout, "timeout", 15*time.Second, "TCP connect and SSH handshake timeout")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if o.addr == "" || o.user == "" || !strings.HasPrefix(o.fingerprint, "SHA256:") || fs.NArg() == 0 ||
		(o.auth != authPassword && o.auth != authPublicKey) {
		_, _ = fmt.Fprintln(stderr, "usage: sftpclient -addr HOST:PORT -user NAME -fingerprint SHA256:… [-auth password|publickey] <command> [args]")
		return exitUsage
	}
	cmd, cmdArgs := fs.Arg(0), fs.Args()[1:]
	if !validArity(cmd, len(cmdArgs)) {
		_, _ = fmt.Fprintf(stderr, "unknown command or wrong number of arguments: %s\n", cmd)
		return exitUsage
	}
	method, err := readAuth(o.auth, stdin)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitUsage
	}

	conn, code := dial(ctx, o, method)
	if code != exitOK {
		_, _ = fmt.Fprintln(stderr, outcomeText(code))
		return code
	}
	defer func() { _ = conn.Close() }()
	client, err := sftp.NewClient(conn)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "sftp subsystem: %v\n", err)
		return exitOperation
	}
	defer func() { _ = client.Close() }()

	if err := execute(ctx, conn, client, cmd, cmdArgs, stdout); err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", cmd, err)
		return exitOperation
	}
	return exitOK
}

func validArity(cmd string, n int) bool {
	switch cmd {
	case "ls", "stat":
		return n == 1
	case "get", "put", "fill", "rename":
		return n == 2
	case "fill-many":
		return n == 3
	case "hold":
		return n == 0
	}
	return false
}

// readPassword reads the first line of stdin; the newline is not part of it.
func readPassword(stdin io.Reader) (string, error) {
	line, err := bufio.NewReaderSize(stdin, maxPassword+2).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the password from stdin: %w", err)
	}
	password := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if password == "" || len(password) > maxPassword {
		return "", errors.New("stdin must start with the password (1 to 1024 bytes) on one line")
	}
	return password, nil
}

// readAuth reads the credential of the chosen method from stdin.
func readAuth(auth string, stdin io.Reader) (ssh.AuthMethod, error) {
	if auth == authPublicKey {
		signer, err := readEd25519Key(stdin)
		if err != nil {
			return nil, err
		}
		return ssh.PublicKeys(signer), nil
	}
	password, err := readPassword(stdin)
	if err != nil {
		return nil, err
	}
	return ssh.Password(password), nil
}

// readEd25519Key reads an unencrypted Ed25519 private key (PEM, PKCS #8 or
// OpenSSH) from all of stdin. Parse errors never quote the input.
func readEd25519Key(stdin io.Reader) (ssh.Signer, error) {
	pem, err := io.ReadAll(io.LimitReader(stdin, maxPrivateKey+1))
	if err != nil {
		return nil, fmt.Errorf("read the private key from stdin: %w", err)
	}
	if len(pem) == 0 || len(pem) > maxPrivateKey {
		return nil, errors.New("stdin must hold one PEM private key (at most 16 KiB)")
	}
	signer, err := ssh.ParsePrivateKey(pem)
	if err != nil {
		return nil, errors.New("stdin does not hold an unencrypted PEM private key")
	}
	if signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
		return nil, fmt.Errorf("the private key is %s, not ssh-ed25519", signer.PublicKey().Type())
	}
	return signer, nil
}

func outcomeText(code int) string {
	switch code {
	case exitAuth:
		return "authentication failed"
	case exitHostKey:
		return errHostKey.Error()
	default:
		return "connection failed"
	}
}

// dial opens the SSH connection with only the one chosen method and only an
// Ed25519 host key whose fingerprint equals the pinned one.
func dial(ctx context.Context, o options, method ssh.AuthMethod) (*ssh.Client, int) {
	mismatch := false
	cfg := &ssh.ClientConfig{
		User: o.user,
		Auth: []ssh.AuthMethod{method},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if ssh.FingerprintSHA256(key) != o.fingerprint {
				mismatch = true
				return errHostKey
			}
			return nil
		},
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
		Timeout:           o.timeout,
	}
	d := net.Dialer{Timeout: o.timeout}
	raw, err := d.DialContext(ctx, "tcp", o.addr)
	if err != nil {
		return nil, exitConnect
	}
	// The deadline bounds the handshake and authentication only.
	_ = raw.SetDeadline(time.Now().Add(o.timeout))
	c, chans, reqs, err := ssh.NewClientConn(raw, o.addr, cfg)
	if err != nil {
		_ = raw.Close()
		switch {
		case mismatch || errors.Is(err, errHostKey):
			return nil, exitHostKey
		case strings.Contains(err.Error(), "unable to authenticate"):
			return nil, exitAuth
		default:
			return nil, exitConnect
		}
	}
	_ = raw.SetDeadline(time.Time{})
	return ssh.NewClient(c, chans, reqs), exitOK
}

func execute(ctx context.Context, conn *ssh.Client, client *sftp.Client, cmd string, args []string, out io.Writer) error {
	switch cmd {
	case "ls":
		entries, err := client.ReadDir(args[0])
		if err != nil {
			return err
		}
		for _, e := range entries {
			_, _ = fmt.Fprintf(out, "entry %s %d %04o %s\n", kind(e), e.Size(), e.Mode().Perm(), e.Name())
		}
		_, _ = fmt.Fprintln(out, "ok")
		return nil
	case "stat":
		e, err := client.Lstat(args[0])
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "stat %s %d %04o\n", kind(e), e.Size(), e.Mode().Perm())
		return nil
	case "get":
		return get(client, args[0], args[1], out)
	case "put":
		f, err := os.Open(args[1])
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		return put(client, args[0], f, out)
	case "fill":
		n, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil || n < 0 {
			return fmt.Errorf("bad size %q", args[1])
		}
		return put(client, args[0], io.LimitReader(&pattern{}, n), out)
	case "fill-many":
		return fillMany(client, args[0], args[1], args[2], out)
	case "hold":
		return hold(ctx, conn, client, out)
	case "rename":
		if err := client.Rename(args[0], args[1]); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(out, "ok")
		return nil
	}
	return fmt.Errorf("unknown command %s", cmd)
}

func kind(e os.FileInfo) string {
	switch {
	case e.Mode().IsDir():
		return "directory"
	case e.Mode().IsRegular():
		return "file"
	case e.Mode()&os.ModeSymlink != 0:
		return "symlink"
	default:
		return "other"
	}
}

func get(client *sftp.Client, remote, local string, out io.Writer) (err error) {
	src, err := client.Open(remote)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // a local file the harness names
	if err != nil {
		return err
	}
	defer func() {
		if cerr := dst.Close(); err == nil {
			err = cerr
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), src)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "sha256 %s %d\n", hex.EncodeToString(h.Sum(nil)), n)
	return nil
}

// put writes in offset order, so the daemon's stream semantics (D14) apply;
// errors of the publication come back from Close.
func put(client *sftp.Client, remote string, src io.Reader, out io.Writer) error {
	dst, err := client.OpenFile(remote, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(dst, io.TeeReader(src, h))
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "sha256 %s %d\n", hex.EncodeToString(h.Sum(nil)), n)
	return nil
}

// maxFillMany bounds fill-many to what one E2E step needs.
const maxFillMany = 1000

// fillMany uploads count files of size bytes each into dir over the one
// session, in name order.
func fillMany(client *sftp.Client, dir, count, size string, out io.Writer) error {
	n, err := strconv.Atoi(count)
	if err != nil || n < 1 || n > maxFillMany {
		return fmt.Errorf("bad count %q (1 to %d)", count, maxFillMany)
	}
	b, err := strconv.ParseInt(size, 10, 64)
	if err != nil || b < 0 {
		return fmt.Errorf("bad size %q", size)
	}
	for i := 1; i <= n; i++ {
		if err := put(client, path.Join(dir, fmt.Sprintf("file-%03d.bin", i)), io.LimitReader(&pattern{}, b), out); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintln(out, "ok")
	return nil
}

// hold proves an active session (one round trip), reports it, and returns
// once the server ends the connection (the revocation flow, AC-46). A
// signal ends it from the harness side instead.
func hold(ctx context.Context, conn *ssh.Client, client *sftp.Client, out io.Writer) error {
	if _, err := client.Lstat("."); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(out, "ready")
	done := make(chan struct{})
	go func() {
		_ = conn.Wait()
		close(done)
	}()
	select {
	case <-done:
		_, _ = fmt.Fprintln(out, "closed")
		return nil
	case <-ctx.Done():
		return errors.New("stopped before the server closed the session")
	}
}

// pattern is an endless deterministic byte stream (the bytes of a counter),
// so a large upload needs no local file.
type pattern struct{ i uint64 }

func (p *pattern) Read(b []byte) (int, error) {
	for k := range b {
		b[k] = byte((p.i ^ (p.i >> 8) ^ (p.i >> 16)) & 0xff)
		p.i++
	}
	return len(b), nil
}
