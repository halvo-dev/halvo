package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const (
	testUser     = "e2e-user.srv_00000000000000000000000000"
	testPassword = "correct horse battery staple"
)

// clientKey is the Ed25519 key the test server authorizes for testUser
// (-auth publickey, SPEC-0009 D22).
var clientKey = func() ed25519.PrivateKey {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return priv
}()

// pkcs8PEM is the PEM form node:crypto writes for an Ed25519 key
// (generateKeyPairSync("ed25519"), pkcs8/pem), the harness's form.
func pkcs8PEM(t *testing.T, key any) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// testServer is an in-process SSH server with an in-memory SFTP request
// server: the helper's protocol side is exercised without the daemon.
type testServer struct {
	addr        string
	fingerprint string
	mu          sync.Mutex
	conns       []net.Conn
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if c.User() == testUser && string(pw) == testPassword {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("denied")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			want, err := ssh.NewPublicKey(clientKey.Public())
			if err != nil {
				return nil, err
			}
			if c.User() == testUser && bytes.Equal(key.Marshal(), want.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("denied")
		},
	}
	cfg.AddHostKey(signer)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &testServer{addr: ln.Addr().String(), fingerprint: ssh.FingerprintSHA256(signer.PublicKey())}
	handlers := sftp.InMemHandler()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns = append(s.conns, c)
			s.mu.Unlock()
			go serve(c, cfg, handlers)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		s.closeAll()
	})
	return s
}

// closeAll ends every session from the server side (a revocation).
func (s *testServer) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.conns = nil
}

func serve(c net.Conn, cfg *ssh.ServerConfig, handlers sftp.Handlers) {
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		_ = c.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		ch, requests, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			for req := range requests {
				_ = req.Reply(req.Type == "subsystem" && string(req.Payload[4:]) == "sftp", nil)
			}
		}()
		go func() {
			rs := sftp.NewRequestServer(ch, handlers)
			_ = rs.Serve()
			_ = rs.Close()
		}()
	}
}

type result struct {
	code           int
	stdout, stderr string
}

func (s *testServer) run(t *testing.T, ctx context.Context, stdin string, args ...string) result {
	t.Helper()
	var out, errOut bytes.Buffer
	full := append([]string{"-addr", s.addr, "-user", testUser, "-fingerprint", s.fingerprint, "-timeout", "5s"}, args...)
	code := run(ctx, full, strings.NewReader(stdin), &out, &errOut)
	return result{code, out.String(), errOut.String()}
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestPutLsGetRoundTrip(t *testing.T) {
	s := newTestServer(t)
	ctx := t.Context()
	dir := t.TempDir()
	content := []byte("hello from sftp\n")
	local := filepath.Join(dir, "in.txt")
	if err := os.WriteFile(local, content, 0o600); err != nil {
		t.Fatal(err)
	}
	r := s.run(t, ctx, testPassword+"\n", "put", "/hello.txt", local)
	if r.code != exitOK || r.stdout != "sha256 "+sum(content)+" 16\n" {
		t.Fatalf("put = %+v", r)
	}
	r = s.run(t, ctx, testPassword+"\n", "ls", "/")
	if r.code != exitOK || !strings.Contains(r.stdout, "entry file 16 ") || !strings.HasSuffix(r.stdout, "hello.txt\nok\n") {
		t.Fatalf("ls = %+v", r)
	}
	r = s.run(t, ctx, testPassword+"\n", "stat", "/hello.txt")
	if r.code != exitOK || !strings.HasPrefix(r.stdout, "stat file 16 ") {
		t.Fatalf("stat = %+v", r)
	}
	out := filepath.Join(dir, "out.txt")
	r = s.run(t, ctx, testPassword, "get", "/hello.txt", out) // no trailing newline is accepted too
	if r.code != exitOK || r.stdout != "sha256 "+sum(content)+" 16\n" {
		t.Fatalf("get = %+v", r)
	}
	got, err := os.ReadFile(out) //nolint:gosec // test temp file
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("downloaded %q, %v", got, err)
	}
}

// SPEC-0014 AC-11 (TASK-0138): rename moves an entry and prints "ok"; a
// missing source is an operation failure.
func TestRename(t *testing.T) {
	s := newTestServer(t)
	ctx := t.Context()
	if r := s.run(t, ctx, testPassword+"\n", "fill", "/a.txt", "10"); r.code != exitOK {
		t.Fatalf("fill = %+v", r)
	}
	if r := s.run(t, ctx, testPassword+"\n", "rename", "/a.txt", "/b.txt"); r.code != exitOK || r.stdout != "ok\n" {
		t.Fatalf("rename = %+v", r)
	}
	if r := s.run(t, ctx, testPassword+"\n", "stat", "/b.txt"); r.code != exitOK || !strings.HasPrefix(r.stdout, "stat file 10 ") {
		t.Fatalf("stat after rename = %+v", r)
	}
	if r := s.run(t, ctx, testPassword+"\n", "rename", "/a.txt", "/c.txt"); r.code != exitOperation {
		t.Fatalf("rename of a missing file = %+v", r)
	}
}

func TestFillIsDeterministic(t *testing.T) {
	s := newTestServer(t)
	ctx := t.Context()
	want := make([]byte, 100_000)
	if _, err := io.ReadFull(&pattern{}, want); err != nil {
		t.Fatal(err)
	}
	r := s.run(t, ctx, testPassword+"\n", "fill", "/big.bin", "100000")
	if r.code != exitOK || r.stdout != "sha256 "+sum(want)+" 100000\n" {
		t.Fatalf("fill = %+v", r)
	}
	out := filepath.Join(t.TempDir(), "big.bin")
	r = s.run(t, ctx, testPassword+"\n", "get", "/big.bin", out)
	if r.code != exitOK || r.stdout != "sha256 "+sum(want)+" 100000\n" {
		t.Fatalf("get = %+v", r)
	}
}

// SPEC-0008 AC-15 (TASK-0075): fill-many uploads <count> files of <bytes>
// each into an existing directory over one session, one result line per
// file, then "ok".
func TestFillManyUploadsEveryFileInOneSession(t *testing.T) {
	s := newTestServer(t)
	ctx := t.Context()
	want := make([]byte, 64)
	if _, err := io.ReadFull(&pattern{}, want); err != nil {
		t.Fatal(err)
	}
	r := s.run(t, ctx, testPassword+"\n", "fill-many", "/", "3", "64")
	line := "sha256 " + sum(want) + " 64\n"
	if r.code != exitOK || r.stdout != strings.Repeat(line, 3)+"ok\n" {
		t.Fatalf("fill-many = %+v", r)
	}
	r = s.run(t, ctx, testPassword+"\n", "ls", "/")
	for _, name := range []string{"file-001.bin", "file-002.bin", "file-003.bin"} {
		if !strings.Contains(r.stdout, " "+name+"\n") {
			t.Fatalf("ls after fill-many lacks %s: %+v", name, r)
		}
	}
	for _, bad := range [][]string{{"/", "0", "1"}, {"/", "1001", "1"}, {"/", "x", "1"}, {"/", "2", "-1"}} {
		if r := s.run(t, ctx, testPassword+"\n", append([]string{"fill-many"}, bad...)...); r.code != exitOperation {
			t.Fatalf("fill-many %v = %+v, want exit %d", bad, r, exitOperation)
		}
	}
}

func TestWrongPasswordIsAuthFailure(t *testing.T) {
	s := newTestServer(t)
	r := s.run(t, t.Context(), "wrong password\n", "ls", "/")
	if r.code != exitAuth || r.stdout != "" {
		t.Fatalf("wrong password = %+v", r)
	}
}

func TestPinnedFingerprintMismatch(t *testing.T) {
	s := newTestServer(t)
	s.fingerprint = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	r := s.run(t, t.Context(), testPassword+"\n", "ls", "/")
	if r.code != exitHostKey || r.stdout != "" {
		t.Fatalf("mismatched fingerprint = %+v", r)
	}
}

func TestMissingRemoteFileIsOperationFailure(t *testing.T) {
	s := newTestServer(t)
	r := s.run(t, t.Context(), testPassword+"\n", "stat", "/missing")
	if r.code != exitOperation {
		t.Fatalf("stat missing = %+v", r)
	}
}

// lineWriter delivers every complete output line on a channel.
type lineWriter struct {
	mu    sync.Mutex
	acc   string
	lines chan string
}

func newLineWriter() *lineWriter { return &lineWriter{lines: make(chan string, 16)} }

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.acc += string(p)
	for strings.Contains(w.acc, "\n") {
		line, rest, _ := strings.Cut(w.acc, "\n")
		w.acc = rest
		w.lines <- line
	}
	return len(p), nil
}

func (w *lineWriter) next(t *testing.T) string {
	t.Helper()
	select {
	case l := <-w.lines:
		return l
	case <-time.After(10 * time.Second):
		t.Fatal("no output line within 10 s")
		return ""
	}
}

func (s *testServer) hold(ctx context.Context, out io.Writer) <-chan int {
	done := make(chan int, 1)
	go func() {
		args := []string{"-addr", s.addr, "-user", testUser, "-fingerprint", s.fingerprint, "hold"}
		done <- run(ctx, args, strings.NewReader(testPassword+"\n"), out, io.Discard)
	}()
	return done
}

func TestHoldReportsServerClose(t *testing.T) {
	s := newTestServer(t)
	out := newLineWriter()
	done := s.hold(t.Context(), out)
	if l := out.next(t); l != "ready" {
		t.Fatalf("first line %q, want ready", l)
	}
	s.closeAll()
	if l := out.next(t); l != "closed" {
		t.Fatalf("second line %q, want closed", l)
	}
	if code := <-done; code != exitOK {
		t.Fatalf("hold exit %d", code)
	}
}

func TestHoldStopsOnSignal(t *testing.T) {
	s := newTestServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	out := newLineWriter()
	done := s.hold(ctx, out)
	if l := out.next(t); l != "ready" {
		t.Fatalf("first line %q, want ready", l)
	}
	cancel()
	if code := <-done; code != exitOperation {
		t.Fatalf("hold after cancel: exit %d", code)
	}
	select {
	case l := <-out.lines:
		t.Fatalf("unexpected line %q after cancel", l)
	default:
	}
}

func TestUsageErrors(t *testing.T) {
	cases := [][]string{
		{},
		{"-addr", "127.0.0.1:1", "-user", "u", "-fingerprint", "MD5:x", "ls", "/"},
		{"-addr", "127.0.0.1:1", "-user", "u", "-fingerprint", "SHA256:x", "ls"},
		{"-addr", "127.0.0.1:1", "-user", "u", "-fingerprint", "SHA256:x", "rm", "/a"},
	}
	for _, args := range cases {
		if code := run(t.Context(), args, strings.NewReader(testPassword+"\n"), io.Discard, io.Discard); code != exitUsage {
			t.Errorf("%v: exit %d, want usage", args, code)
		}
	}
	args := []string{"-addr", "127.0.0.1:1", "-user", "u", "-fingerprint", "SHA256:x", "ls", "/"}
	for _, stdin := range []string{"", "\n", strings.Repeat("x", maxPassword+1) + "\n"} {
		if code := run(t.Context(), args, strings.NewReader(stdin), io.Discard, io.Discard); code != exitUsage {
			t.Errorf("stdin of %d bytes: exit %d, want usage", len(stdin), code)
		}
	}
}

func TestPasswordNeverPrinted(t *testing.T) {
	s := newTestServer(t)
	for _, pw := range []string{testPassword, "wrong-but-secret-password"} {
		r := s.run(t, t.Context(), pw+"\n", "ls", "/")
		if strings.Contains(r.stdout+r.stderr, pw) {
			t.Fatalf("password printed: %+v", r)
		}
	}
}

// SPEC-0009 D22 (TASK-0089): -auth publickey logs in with the Ed25519 key on
// stdin (PKCS #8 as the harness writes it, or OpenSSH), offers no password.
func TestPublicKeyLogin(t *testing.T) {
	s := newTestServer(t)
	ctx := t.Context()
	openssh, err := ssh.MarshalPrivateKey(clientKey, "")
	if err != nil {
		t.Fatal(err)
	}
	for name, key := range map[string]string{"pkcs8": pkcs8PEM(t, clientKey), "openssh": string(pem.EncodeToMemory(openssh))} {
		r := s.run(t, ctx, key, "-auth", "publickey", "fill", "/key.bin", "10")
		if r.code != exitOK || !strings.HasSuffix(r.stdout, " 10\n") {
			t.Fatalf("%s key: %+v", name, r)
		}
		if strings.Contains(r.stdout+r.stderr, "PRIVATE KEY") {
			t.Fatalf("%s key printed: %+v", name, r)
		}
	}
}

func TestPublicKeyLoginRefusals(t *testing.T) {
	s := newTestServer(t)
	ctx := t.Context()
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if r := s.run(t, ctx, pkcs8PEM(t, other), "-auth", "publickey", "ls", "/"); r.code != exitAuth || r.stdout != "" {
		t.Fatalf("an unauthorized key = %+v, want auth failure", r)
	}
	// The password is not tried with -auth publickey: stdin is no key.
	if r := s.run(t, ctx, testPassword+"\n", "-auth", "publickey", "ls", "/"); r.code != exitUsage {
		t.Fatalf("a password under -auth publickey = %+v, want usage", r)
	}
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if r := s.run(t, ctx, pkcs8PEM(t, ec), "-auth", "publickey", "ls", "/"); r.code != exitUsage || !strings.Contains(r.stderr, "not ssh-ed25519") {
		t.Fatalf("an ECDSA key = %+v, want usage", r)
	}
	if r := s.run(t, ctx, strings.Repeat("x", maxPrivateKey+1), "-auth", "publickey", "ls", "/"); r.code != exitUsage {
		t.Fatalf("an oversized stdin = %+v, want usage", r)
	}
	if r := s.run(t, ctx, pkcs8PEM(t, clientKey), "-auth", "keyboard-interactive", "ls", "/"); r.code != exitUsage {
		t.Fatalf("an unknown method = %+v, want usage", r)
	}
}

// A key the server does not authorize is not printed either.
func TestPrivateKeyNeverPrinted(t *testing.T) {
	s := newTestServer(t)
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{pkcs8PEM(t, other), "-----BEGIN PRIVATE KEY-----\nnot-a-key\n-----END PRIVATE KEY-----\n"} {
		r := s.run(t, t.Context(), key, "-auth", "publickey", "ls", "/")
		body := strings.Split(strings.TrimSpace(key), "\n")[1]
		if strings.Contains(r.stdout+r.stderr, body) {
			t.Fatalf("private key material printed: %+v", r)
		}
	}
}
