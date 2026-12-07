package mail

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
)

// The SMTP client of the mail delivery (D11, D63). It replaces net/smtp's
// reply reading, which buffers a reply line and a multi-line reply without
// a bound: every reply is read through a bounded reader, before and after
// STARTTLS, so a hostile relay or an on-path attacker before TLS cannot
// make the panel buffer more than one bounded reply. Commands are written
// with net/textproto; every command argument is validated (no CR, LF or
// NUL).

// Reply bounds (D63; RFC 5321 4.5.3.1.5: a reply line is at most 512
// octets including CRLF).
const (
	MaxReplyLineBytes = 512
	MaxReplyLines     = 100
)

var (
	errReplyTooLarge = errors.New("mail: SMTP reply exceeds the size limit")
	errProtocol      = errors.New("mail: malformed SMTP reply")
	errAuthNeedsTLS  = errors.New("mail: authentication requires TLS")
)

// ReplyError is an SMTP reply other than the expected one.
type ReplyError struct {
	Code int
	Msg  string
}

func (e *ReplyError) Error() string { return fmt.Sprintf("mail: SMTP reply %d", e.Code) }

// replyReader reads SMTP replies with the D63 bounds.
type replyReader struct{ r *bufio.Reader }

// line reads one line of at most MaxReplyLineBytes including CRLF.
func (rr replyReader) line() (string, error) {
	buf := make([]byte, 0, 128)
	for {
		b, err := rr.r.ReadByte()
		if err != nil {
			return "", err
		}
		buf = append(buf, b)
		if b == '\n' {
			break
		}
		if len(buf) >= MaxReplyLineBytes {
			return "", errReplyTooLarge
		}
	}
	return strings.TrimRight(string(buf), "\r\n"), nil
}

// reply reads one (possibly multi-line) reply of at most MaxReplyLines.
func (rr replyReader) reply() (int, []string, error) {
	code := 0
	var lines []string
	for n := 0; ; n++ {
		if n >= MaxReplyLines {
			return 0, nil, errReplyTooLarge
		}
		l, err := rr.line()
		if err != nil {
			return 0, nil, err
		}
		if len(l) < 3 {
			return 0, nil, errProtocol
		}
		c, err := strconv.Atoi(l[:3])
		if err != nil || c < 200 || c > 599 || (code != 0 && c != code) {
			return 0, nil, errProtocol
		}
		code = c
		sep := byte(' ')
		if len(l) > 3 {
			sep = l[3]
		}
		text := ""
		if len(l) > 4 {
			text = l[4:]
		}
		lines = append(lines, text)
		switch sep {
		case ' ':
			return code, lines, nil
		case '-':
		default:
			return 0, nil, errProtocol
		}
	}
}

// session is one SMTP session of Transport.Send.
type session struct {
	t    *Transport
	cfg  Config
	helo string
	conn net.Conn
	rr   replyReader
	w    *textproto.Writer
	tls  bool
	ext  map[string]string
}

func (s *session) attach(conn net.Conn, isTLS bool) {
	s.conn, s.tls = conn, isTLS
	s.rr = replyReader{r: bufio.NewReaderSize(conn, MaxReplyLineBytes)}
	s.w = textproto.NewWriter(bufio.NewWriter(conn))
}

// validArg refuses what could end or split a command line.
func validArg(s string) bool { return !strings.ContainsAny(s, "\r\n\x00") }

// validHelo accepts a host name or address literal without spaces.
func validHelo(s string) bool {
	return s != "" && len(s) <= 253 && validArg(s) && !strings.ContainsAny(s, " \t")
}

// expect reads one reply and checks its class (2 for 2xx, 3 for 3xx).
func (s *session) expect(class int) (int, []string, error) {
	code, lines, err := s.rr.reply()
	if err != nil {
		return 0, nil, err
	}
	if code/100 != class {
		return code, lines, &ReplyError{Code: code, Msg: strings.Join(lines, " ")}
	}
	return code, lines, nil
}

// cmd writes one command line and reads the reply.
func (s *session) cmd(class int, line string) (int, []string, error) {
	if !validArg(line) {
		return 0, nil, errProtocol
	}
	if err := s.w.PrintfLine("%s", line); err != nil {
		return 0, nil, err
	}
	return s.expect(class)
}

func (s *session) hello() error {
	_, lines, err := s.cmd(2, "EHLO "+s.helo)
	if err != nil {
		return err
	}
	s.ext = map[string]string{}
	for _, l := range lines[1:] {
		k, v, _ := strings.Cut(l, " ")
		s.ext[strings.ToUpper(k)] = v
	}
	return nil
}

func (s *session) run(ctx context.Context, conn net.Conn, to string, msg []byte) error {
	c := s.cfg
	if c.Encryption == EncryptionTLS {
		tc := tls.Client(conn, s.t.tlsConfig(c))
		if err := tc.HandshakeContext(ctx); err != nil {
			return classify(err, c, StageTLS)
		}
		s.attach(tc, true)
	} else {
		s.attach(conn, false)
	}
	if _, _, err := s.expect(2); err != nil {
		return classify(err, c, StageGreeting)
	}
	if err := s.hello(); err != nil {
		return classify(err, c, StageEHLO)
	}
	if c.Encryption == EncryptionStartTLS {
		if _, ok := s.ext["STARTTLS"]; !ok {
			return failure(StageSTARTTLS, "The SMTP server does not offer STARTTLS.")
		}
		if _, _, err := s.cmd(2, "STARTTLS"); err != nil {
			return classify(err, c, StageSTARTTLS)
		}
		// Plaintext sent after the 220 would be read as if it came over
		// TLS by a careless client (CVE-2011-0411 class): refuse it.
		if s.rr.r.Buffered() > 0 {
			return classify(errProtocol, c, StageSTARTTLS)
		}
		tc := tls.Client(s.conn, s.t.tlsConfig(c))
		if err := tc.HandshakeContext(ctx); err != nil {
			return classify(err, c, StageTLS)
		}
		s.attach(tc, true)
		if err := s.hello(); err != nil {
			return classify(err, c, StageEHLO)
		}
	}
	if c.Username != "" {
		if err := s.auth(); err != nil {
			return classify(err, c, StageAuth)
		}
	}
	if !validArg(c.FromAddress) || !validArg(to) {
		return &SendError{Stage: StageRcpt, Detail: "The sender or recipient address is invalid."}
	}
	if _, _, err := s.cmd(2, "MAIL FROM:<"+c.FromAddress+">"); err != nil {
		return classify(err, c, StageMailFrom)
	}
	if _, _, err := s.cmd(2, "RCPT TO:<"+to+">"); err != nil {
		return classify(err, c, StageRcpt)
	}
	if _, _, err := s.cmd(3, "DATA"); err != nil {
		return classify(err, c, StageData)
	}
	dw := s.w.DotWriter()
	if _, err := dw.Write(msg); err != nil {
		return classify(err, c, StageData)
	}
	if err := dw.Close(); err != nil {
		return classify(err, c, StageData)
	}
	if _, _, err := s.expect(2); err != nil {
		return classify(err, c, StageData)
	}
	// The message is accepted once DATA ends with 250; QUIT is courtesy.
	_, _, _ = s.cmd(2, "QUIT")
	return nil
}

// auth runs AUTH PLAIN, else an explicit AUTH LOGIN (D46 (2)); CRAM-MD5
// is never offered. Credentials only travel over TLS.
func (s *session) auth() error {
	if !s.tls {
		return errAuthNeedsTLS
	}
	params, ok := s.ext["AUTH"]
	if !ok {
		return failure(StageAuth, "The SMTP server does not offer authentication.")
	}
	mechs := strings.Fields(strings.ToUpper(params))
	b64 := base64.StdEncoding.EncodeToString
	user, pass := s.cfg.Username, s.cfg.Password
	if !validArg(user) {
		return failure(StageAuth, "The SMTP username is invalid.")
	}
	switch {
	case slices.Contains(mechs, "PLAIN"):
		_, _, err := s.cmd(2, "AUTH PLAIN "+b64([]byte("\x00"+user+"\x00"+pass.Reveal())))
		return err
	case slices.Contains(mechs, "LOGIN"):
		if _, _, err := s.cmd(3, "AUTH LOGIN"); err != nil {
			return err
		}
		if _, _, err := s.cmd(3, b64([]byte(user))); err != nil {
			return err
		}
		_, _, err := s.cmd(2, b64([]byte(pass.Reveal())))
		return err
	}
	return failure(StageAuth, "The SMTP server offers no supported authentication mechanism (PLAIN, LOGIN).")
}
