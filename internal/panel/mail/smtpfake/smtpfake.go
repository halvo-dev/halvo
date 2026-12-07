// Package smtpfake is an in-repo SMTP test server (SPEC-0008 AC-10,
// AC-21): net/textproto for the protocol and crypto/tls with a CA created
// per test, so tests never need a third-party SMTP server. It records every
// accepted message and every command line, supports implicit TLS, STARTTLS,
// AUTH PLAIN and AUTH LOGIN, scripted replies and a stalled greeting.
package smtpfake

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"math/big"
	"net"
	"net/netip"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"
)

// CA is a throwaway certificate authority with one server certificate for
// 127.0.0.1, ::1 and localhost.
type CA struct {
	Pool *x509.CertPool
	Cert tls.Certificate
}

// NewCA creates a CA and its server certificate.
func NewCA(t testing.TB) *CA {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "smtpfake CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return &CA{Pool: pool, Cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}}
}

// Options configure a Server.
type Options struct {
	// CA signs the server certificate; required for TLS and STARTTLS.
	CA *CA
	// ImplicitTLS starts TLS at connect (mail.encryption = tls).
	ImplicitTLS bool
	// StartTLS offers the STARTTLS extension.
	StartTLS bool
	// AuthMechanisms are offered in EHLO (e.g. "PLAIN", "LOGIN",
	// "CRAM-MD5"); Username and Password are the accepted credentials.
	AuthMechanisms []string
	Username       string
	Password       string
	// Replies override the reply to a command verb ("MAIL", "RCPT", "DATA"
	// for the end of data, "AUTH"), e.g. "451 4.3.0 try later".
	Replies map[string]string
	// AuthReplyText is appended to a failed AUTH reply (to test that the
	// client scrubs echoed credentials).
	AuthReplyText string
	// Stall accepts connections but never sends the greeting.
	Stall bool
	// OnAccept runs for every accepted connection (tests synchronize on it
	// instead of sleeping).
	OnAccept func()
	// OnMessage runs for every accepted message.
	OnMessage func(Message)
	// Gate runs before the greeting of connection n (1-based) and may
	// block it (tests hold some lanes on a slow server).
	Gate func(n int)
	// Flood replaces one reply with an endless one: FloodLine sends one
	// line that never ends, FloodLines endless continuation lines.
	// FloodAfterTLS floods the EHLO reply after STARTTLS instead of the
	// greeting.
	Flood         Flood
	FloodAfterTLS bool
}

// Flood is a mode of an endless reply.
type Flood int

// Flood modes.
const (
	FloodNone Flood = iota
	FloodLine
	FloodLines
)

// floodLimit bounds what a flood writes (the client must give up long
// before).
const floodLimit = 64 << 20

// Message is one accepted message.
type Message struct {
	From string
	To   []string
	Data string
	// Authenticated is the user that authenticated, if any; TLS reports
	// whether the message traveled over TLS.
	Authenticated string
	TLS           bool
}

// Server is a running fake.
type Server struct {
	opts     Options
	listener net.Listener
	mu       sync.Mutex
	messages []Message
	lines    []string
	conns    int
	flooded  int64
	wg       sync.WaitGroup
}

// Flooded is the number of bytes a flood wrote before the client gave up.
func (s *Server) Flooded() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flooded
}

// Start listens on 127.0.0.1 and serves until the test ends.
func Start(t testing.TB, o Options) *Server {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{opts: o, listener: l}
	s.wg.Go(s.serve)
	t.Cleanup(func() {
		_ = l.Close()
		s.wg.Wait()
	})
	return s
}

// Host is the listening IP; Port its port.
func (s *Server) Host() string { return "127.0.0.1" }

// Port is the listening port.
func (s *Server) Port() uint16 {
	return netip.MustParseAddrPort(s.listener.Addr().String()).Port()
}

// Messages returns the accepted messages.
func (s *Server) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Message(nil), s.messages...)
}

// Lines returns every command line received (AUTH payloads included, so a
// test can prove credentials only travel inside TLS).
func (s *Server) Lines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.lines...)
}

// Connections counts accepted connections.
func (s *Server) Connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns
}

func (s *Server) serve() {
	for {
		c, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns++
		n := s.conns
		s.mu.Unlock()
		if s.opts.OnAccept != nil {
			s.opts.OnAccept()
		}
		s.wg.Go(func() {
			if s.opts.Gate != nil {
				s.opts.Gate(n)
			}
			s.handle(c)
		})
	}
}

type session struct {
	s    *Server
	conn net.Conn
	tp   *textproto.Conn
	tls  bool
	user string
	from string
	to   []string
}

func (s *Server) handle(c net.Conn) {
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	if s.opts.Stall {
		// Hold the connection without a greeting until the client gives up.
		_, _ = bufio.NewReader(c).ReadByte()
		return
	}
	ss := &session{s: s, conn: c}
	if s.opts.ImplicitTLS {
		tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{s.opts.CA.Cert}, MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(context.Background()); err != nil {
			return
		}
		ss.conn, ss.tls = tc, true
	}
	ss.tp = textproto.NewConn(ss.conn)
	if s.opts.Flood != FloodNone && !s.opts.FloodAfterTLS {
		ss.flood("220")
		return
	}
	if ss.reply("220 smtpfake ESMTP ready") != nil {
		return
	}
	for {
		line, err := ss.tp.ReadLine()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.lines = append(s.lines, line)
		s.mu.Unlock()
		if !ss.command(line) {
			return
		}
	}
}

func (ss *session) reply(lines ...string) error {
	for _, l := range lines {
		if err := ss.tp.PrintfLine("%s", l); err != nil {
			return err
		}
	}
	return nil
}

func (ss *session) override(verb, def string) string {
	if r, ok := ss.s.opts.Replies[verb]; ok {
		return r
	}
	return def
}

// command handles one line; false ends the session.
func (ss *session) command(line string) bool {
	verb, arg, _ := strings.Cut(line, " ")
	switch strings.ToUpper(verb) {
	case "EHLO", "HELO":
		if ss.s.opts.Flood != FloodNone && ss.s.opts.FloodAfterTLS && ss.tls {
			ss.flood("250")
			return false
		}
		ext := []string{"250-smtpfake", "250-8BITMIME"}
		if ss.s.opts.StartTLS && !ss.tls {
			ext = append(ext, "250-STARTTLS")
		}
		if len(ss.s.opts.AuthMechanisms) > 0 {
			ext = append(ext, "250-AUTH "+strings.Join(ss.s.opts.AuthMechanisms, " "))
		}
		ext = append(ext, "250 HELP")
		return ss.reply(ext...) == nil
	case "STARTTLS":
		if !ss.s.opts.StartTLS || ss.tls {
			return ss.reply("502 5.5.1 not offered") == nil
		}
		if ss.reply("220 2.0.0 go ahead") != nil {
			return false
		}
		tc := tls.Server(ss.conn, &tls.Config{Certificates: []tls.Certificate{ss.s.opts.CA.Cert}, MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(context.Background()); err != nil {
			return false
		}
		ss.conn, ss.tls = tc, true
		ss.tp = textproto.NewConn(tc)
		return true
	case "AUTH":
		return ss.auth(arg)
	case "MAIL":
		ss.from = strings.TrimSuffix(strings.TrimPrefix(strings.Fields(arg + " ")[0], "FROM:<"), ">")
		return ss.reply(ss.override("MAIL", "250 2.1.0 ok")) == nil
	case "RCPT":
		r := ss.override("RCPT", "250 2.1.5 ok")
		if strings.HasPrefix(r, "2") {
			ss.to = append(ss.to, strings.TrimSuffix(strings.TrimPrefix(arg, "TO:<"), ">"))
		}
		return ss.reply(r) == nil
	case "DATA":
		if ss.reply("354 end data with <CR><LF>.<CR><LF>") != nil {
			return false
		}
		data, err := ss.tp.ReadDotBytes()
		if err != nil {
			return false
		}
		r := ss.override("DATA", "250 2.0.0 queued")
		if strings.HasPrefix(r, "2") {
			m := Message{From: ss.from, To: ss.to, Data: string(data), Authenticated: ss.user, TLS: ss.tls}
			ss.s.mu.Lock()
			ss.s.messages = append(ss.s.messages, m)
			ss.s.mu.Unlock()
			if ss.s.opts.OnMessage != nil {
				ss.s.opts.OnMessage(m)
			}
		}
		ss.from, ss.to = "", nil
		return ss.reply(r) == nil
	case "RSET":
		ss.from, ss.to = "", nil
		return ss.reply("250 2.0.0 ok") == nil
	case "NOOP":
		return ss.reply("250 2.0.0 ok") == nil
	case "QUIT":
		_ = ss.reply("221 2.0.0 bye")
		return false
	}
	return ss.reply("500 5.5.2 unknown command") == nil
}

// flood writes an endless reply until the client stops reading.
func (ss *session) flood(code string) {
	var chunk []byte
	if ss.s.opts.Flood == FloodLine {
		chunk = []byte(strings.Repeat("a", 4096))
		if _, err := ss.conn.Write([]byte(code + " ")); err != nil {
			return
		}
	} else {
		chunk = []byte(strings.Repeat(code+"-flood\r\n", 400))
	}
	var written int64
	defer func() {
		ss.s.mu.Lock()
		ss.s.flooded = written
		ss.s.mu.Unlock()
	}()
	for written < floodLimit {
		n, err := ss.conn.Write(chunk)
		written += int64(n)
		if err != nil {
			return
		}
	}
}

func (ss *session) offered(mech string) bool {
	for _, m := range ss.s.opts.AuthMechanisms {
		if strings.EqualFold(m, mech) {
			return true
		}
	}
	return false
}

func (ss *session) authResult(user, pass string) bool {
	if r, ok := ss.s.opts.Replies["AUTH"]; ok {
		return ss.reply(r+ss.s.opts.AuthReplyText) == nil
	}
	if user != ss.s.opts.Username || pass != ss.s.opts.Password {
		return ss.reply("535 5.7.8 authentication failed"+ss.s.opts.AuthReplyText) == nil
	}
	ss.user = user
	return ss.reply("235 2.7.0 authenticated") == nil
}

func (ss *session) readBase64() (string, bool) {
	line, err := ss.tp.ReadLine()
	if err != nil {
		return "", false
	}
	ss.s.mu.Lock()
	ss.s.lines = append(ss.s.lines, line)
	ss.s.mu.Unlock()
	b, err := base64.StdEncoding.DecodeString(line)
	return string(b), err == nil
}

func (ss *session) auth(arg string) bool {
	mech, initial, _ := strings.Cut(arg, " ")
	if !ss.offered(mech) {
		return ss.reply("504 5.5.4 mechanism not supported") == nil
	}
	switch strings.ToUpper(mech) {
	case "PLAIN":
		resp := initial
		if resp == "" {
			if ss.reply("334 ") != nil {
				return false
			}
			var ok bool
			if resp, ok = ss.readBase64(); !ok {
				return false
			}
		} else {
			b, err := base64.StdEncoding.DecodeString(resp)
			if err != nil {
				return ss.reply("501 5.5.2 bad base64") == nil
			}
			resp = string(b)
		}
		parts := strings.Split(resp, "\x00")
		if len(parts) != 3 {
			return ss.reply("501 5.5.2 bad PLAIN") == nil
		}
		return ss.authResult(parts[1], parts[2])
	case "LOGIN":
		if ss.reply("334 "+base64.StdEncoding.EncodeToString([]byte("Username:"))) != nil {
			return false
		}
		user, ok := ss.readBase64()
		if !ok {
			return false
		}
		if ss.reply("334 "+base64.StdEncoding.EncodeToString([]byte("Password:"))) != nil {
			return false
		}
		pass, ok := ss.readBase64()
		if !ok {
			return false
		}
		return ss.authResult(user, pass)
	}
	return ss.reply("504 5.5.4 mechanism not supported") == nil
}
