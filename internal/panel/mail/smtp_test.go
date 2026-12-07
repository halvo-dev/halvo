package mail_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/mail/smtpfake"
	"github.com/halvo/halvo/internal/shared/secret"
)

const (
	smtpUser = "relay-user"
	smtpPass = "relay password 0xC0FFEE"
)

// otherPort is a protection-view wildcard that does not cover the fake.
var otherPort = []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:1")}

func transport(ca *smtpfake.CA, deny []netip.AddrPort) *mail.Transport {
	t := &mail.Transport{HeloName: "panel.example.test", Protection: func(context.Context) ([]netip.AddrPort, error) { return deny, nil },
		ConnectTimeout: 2 * time.Second, MessageTimeout: 5 * time.Second}
	if ca != nil {
		t.RootCAs = ca.Pool
	}
	return t
}

func config(s *smtpfake.Server, encryption string) mail.Config {
	return mail.Config{Host: s.Host(), Port: s.Port(), Encryption: encryption, FromAddress: "panel@example.test", FromName: "Halvo", AllowPrivate: true}
}

func withAuth(c mail.Config) mail.Config {
	c.Username, c.Password = smtpUser, secret.New(smtpPass)
	return c
}

var body = []byte("Subject: hi\r\n\r\nhello\r\n")

func sendErr(t *testing.T, err error) *mail.SendError {
	t.Helper()
	se, ok := errors.AsType[*mail.SendError](err)
	if !ok {
		t.Fatalf("want a SendError, got %v", err)
	}
	return se
}

// D46 (2): the deadlines and the pool size are the spec's.
func TestSMTPBounds(t *testing.T) {
	if mail.ConnectTimeout != 10*time.Second || mail.MessageTimeout != 60*time.Second || mail.Connections != 4 {
		t.Fatal(mail.ConnectTimeout, mail.MessageTimeout, mail.Connections)
	}
	if mail.RecipientLimit != 20 || mail.KeyLimit != 200 || mail.MaxAttempts != 6 {
		t.Fatal(mail.RecipientLimit, mail.KeyLimit, mail.MaxAttempts)
	}
	want := []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 6 * time.Hour}
	for i, d := range want {
		if mail.Backoff[i] != d {
			t.Fatal(mail.Backoff)
		}
	}
}

// AC-10: STARTTLS with a verified certificate and AUTH PLAIN; the
// credentials travel only after the TLS upgrade.
// AC: SPEC-0008 AC-10
func TestSMTPStartTLSAuthPlain(t *testing.T) {
	ca := smtpfake.NewCA(t)
	s := smtpfake.Start(t, smtpfake.Options{CA: ca, StartTLS: true, AuthMechanisms: []string{"CRAM-MD5", "LOGIN", "PLAIN"}, Username: smtpUser, Password: smtpPass})
	if err := transport(ca, otherPort).Send(context.Background(), withAuth(config(s, mail.EncryptionStartTLS)), "bob@example.test", body); err != nil {
		t.Fatal(err)
	}
	msgs := s.Messages()
	if len(msgs) != 1 || !msgs[0].TLS || msgs[0].Authenticated != smtpUser || msgs[0].From != "panel@example.test" || msgs[0].To[0] != "bob@example.test" {
		t.Fatalf("%+v", msgs)
	}
	lines := strings.Join(s.Lines(), "\n")
	if !strings.Contains(lines, "AUTH PLAIN") || strings.Contains(lines, "CRAM-MD5") || !strings.Contains(lines, "EHLO panel.example.test") {
		t.Fatal(lines)
	}
}

// AC-21, D46 (2): an explicit AUTH LOGIN when PLAIN is not offered;
// CRAM-MD5 alone is refused, never used.
// AC: SPEC-0008 AC-21
func TestSMTPAuthLogin(t *testing.T) {
	ca := smtpfake.NewCA(t)
	s := smtpfake.Start(t, smtpfake.Options{CA: ca, ImplicitTLS: true, AuthMechanisms: []string{"LOGIN"}, Username: smtpUser, Password: smtpPass})
	if err := transport(ca, otherPort).Send(context.Background(), withAuth(config(s, mail.EncryptionTLS)), "bob@example.test", body); err != nil {
		t.Fatal(err)
	}
	if msgs := s.Messages(); len(msgs) != 1 || msgs[0].Authenticated != smtpUser || !msgs[0].TLS {
		t.Fatalf("%+v", msgs)
	}
	if !strings.Contains(strings.Join(s.Lines(), "\n"), "AUTH LOGIN") {
		t.Fatal(s.Lines())
	}
	cram := smtpfake.Start(t, smtpfake.Options{CA: ca, ImplicitTLS: true, AuthMechanisms: []string{"CRAM-MD5"}, Username: smtpUser, Password: smtpPass})
	err := transport(ca, otherPort).Send(context.Background(), withAuth(config(cram, mail.EncryptionTLS)), "bob@example.test", body)
	if se := sendErr(t, err); !strings.Contains(se.Detail, "no supported authentication") {
		t.Fatal(se.Detail)
	}
	if strings.Contains(strings.Join(cram.Lines(), "\n"), "AUTH") || len(cram.Messages()) != 0 {
		t.Fatal(cram.Lines())
	}
}

// D11: starttls requires the server to offer STARTTLS; TLS verification is
// always on; credentials are never sent without TLS.
func TestSMTPTLSRequired(t *testing.T) {
	ca := smtpfake.NewCA(t)
	ctx := context.Background()
	plain := smtpfake.Start(t, smtpfake.Options{AuthMechanisms: []string{"PLAIN"}, Username: smtpUser, Password: smtpPass})
	err := transport(ca, otherPort).Send(ctx, config(plain, mail.EncryptionStartTLS), "bob@example.test", body)
	if se := sendErr(t, err); !strings.Contains(se.Detail, "STARTTLS") || len(plain.Messages()) != 0 {
		t.Fatal(se.Detail)
	}
	// encryption none with credentials: refused before connecting.
	err = transport(ca, otherPort).Send(ctx, withAuth(config(plain, mail.EncryptionNone)), "bob@example.test", body)
	if se := sendErr(t, err); !strings.Contains(se.Detail, "requires TLS") {
		t.Fatal(se.Detail)
	}
	for _, l := range plain.Lines() {
		if strings.HasPrefix(l, "AUTH") {
			t.Fatal("credentials sent in plain text")
		}
	}
	// An untrusted certificate fails verification (another CA).
	other := smtpfake.NewCA(t)
	s := smtpfake.Start(t, smtpfake.Options{CA: other, StartTLS: true})
	err = transport(ca, otherPort).Send(ctx, config(s, mail.EncryptionStartTLS), "bob@example.test", body)
	if se := sendErr(t, err); !se.Retry || !strings.Contains(se.Detail, "certificate") || len(s.Messages()) != 0 {
		t.Fatal(se.Detail)
	}
	err = transport(nil, otherPort).Send(ctx, config(s, mail.EncryptionStartTLS), "bob@example.test", body)
	if se := sendErr(t, err); !se.Retry || len(s.Messages()) != 0 {
		t.Fatal("system roots accepted the test CA")
	}
	// encryption none without credentials is plain SMTP (a local relay).
	if err := transport(ca, otherPort).Send(ctx, config(plain, mail.EncryptionNone), "bob@example.test", body); err != nil || len(plain.Messages()) != 1 {
		t.Fatal(err)
	}
}

// D12: a 4xx reply retries, a 5xx reply fails at once; network errors
// retry.
func TestSMTPReplyClasses(t *testing.T) {
	ctx := context.Background()
	for verb, want := range map[string]bool{"451 4.3.0 try later": true, "550 5.1.1 no such user": false} {
		s := smtpfake.Start(t, smtpfake.Options{Replies: map[string]string{"RCPT": verb}})
		se := sendErr(t, transport(nil, otherPort).Send(ctx, config(s, mail.EncryptionNone), "bob@example.test", body))
		if se.Retry != want || se.Detail != verb {
			t.Errorf("%s: retry %v detail %q", verb, se.Retry, se.Detail)
		}
	}
	s := smtpfake.Start(t, smtpfake.Options{Replies: map[string]string{"DATA": "554 5.7.1 rejected"}})
	if se := sendErr(t, transport(nil, otherPort).Send(ctx, config(s, mail.EncryptionNone), "bob@example.test", body)); se.Retry || se.Code != 554 {
		t.Fatal(se)
	}
	closed := smtpfake.Start(t, smtpfake.Options{})
	c := config(closed, mail.EncryptionNone)
	c.Port = 1 // nothing listens there
	if se := sendErr(t, transport(nil, nil).Send(ctx, c, "bob@example.test", body)); !se.Retry {
		t.Fatal(se)
	}
}

// AC-21, D46 (2): a server that never greets is cut off by the deadline.
// AC: SPEC-0008 AC-21
func TestSMTPDeadline(t *testing.T) {
	s := smtpfake.Start(t, smtpfake.Options{Stall: true})
	tr := transport(nil, otherPort)
	tr.MessageTimeout = 300 * time.Millisecond
	start := time.Now()
	se := sendErr(t, tr.Send(context.Background(), config(s, mail.EncryptionNone), "bob@example.test", body))
	if !se.Retry || !strings.Contains(se.Detail, "did not answer in time") || time.Since(start) > 5*time.Second {
		t.Fatal(se.Detail, time.Since(start))
	}
}

// AC-10, D33: loopback and private hosts only with
// mail.allow_private_network, as exact exceptions on mail.port; the stored
// protection view always denies, and an empty view fails closed.
// AC: SPEC-0008 AC-10
func TestSMTPDialPolicy(t *testing.T) {
	ctx := context.Background()
	s := smtpfake.Start(t, smtpfake.Options{})
	c := config(s, mail.EncryptionNone)
	c.AllowPrivate = false
	se := sendErr(t, transport(nil, otherPort).Send(ctx, c, "bob@example.test", body))
	if !strings.Contains(se.Detail, "not allowed") || s.Connections() != 0 {
		t.Fatal(se.Detail, s.Connections())
	}
	c.AllowPrivate = true
	wildcard := []netip.AddrPort{netip.AddrPortFrom(netip.IPv4Unspecified(), s.Port())}
	exact := []netip.AddrPort{netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), s.Port())}
	for name, deny := range map[string][]netip.AddrPort{"wildcard": wildcard, "exact": exact} {
		se := sendErr(t, transport(nil, deny).Send(ctx, c, "bob@example.test", body))
		if !strings.Contains(se.Detail, "not allowed") || s.Connections() != 0 {
			t.Fatal(name, se.Detail)
		}
	}
	se = sendErr(t, transport(nil, nil).Send(ctx, c, "bob@example.test", body))
	if !strings.Contains(se.Detail, "protection view") || s.Connections() != 0 {
		t.Fatal(se.Detail)
	}
	// A link-local metadata host stays blocked even with the flag.
	meta := c
	meta.Host = "169.254.169.254"
	if se := sendErr(t, transport(nil, otherPort).Send(ctx, meta, "bob@example.test", body)); !strings.Contains(se.Detail, "not allowed") {
		t.Fatal(se.Detail)
	}
	if err := transport(nil, otherPort).Send(ctx, c, "bob@example.test", body); err != nil || len(s.Messages()) != 1 {
		t.Fatal(err)
	}
}

// S-13: a server that echoes the credentials in its reply never gets them
// into the detail.
func TestSMTPDetailScrubsCredentials(t *testing.T) {
	ca := smtpfake.NewCA(t)
	echo := " " + smtpPass + " " + smtpUser + " " + base64.StdEncoding.EncodeToString([]byte("\x00"+smtpUser+"\x00"+smtpPass))
	s := smtpfake.Start(t, smtpfake.Options{CA: ca, ImplicitTLS: true, AuthMechanisms: []string{"PLAIN"}, Username: smtpUser, Password: "other", AuthReplyText: echo})
	se := sendErr(t, transport(ca, otherPort).Send(context.Background(), withAuth(config(s, mail.EncryptionTLS)), "bob@example.test", body))
	if !se.Session || se.Stage != mail.StageAuth || se.Code != 535 || strings.Contains(se.Detail, smtpPass) || strings.Contains(se.Detail, smtpUser) || strings.Contains(se.Detail, base64.StdEncoding.EncodeToString([]byte(smtpPass))) || !strings.Contains(se.Detail, secret.Redacted) {
		t.Fatal(se.Detail)
	}
	if strings.Contains(se.Error(), smtpPass) {
		t.Fatal(se.Error())
	}
}

// D63 (M1): every reply is read with at most 512 bytes per line and 100
// lines per reply, before and after STARTTLS; an endless reply ends the
// session as a session-level failure long before the flood is read.
func TestSMTPRepliesAreBounded(t *testing.T) {
	ca := smtpfake.NewCA(t)
	ctx := context.Background()
	for name, o := range map[string]smtpfake.Options{
		"endless greeting line":             {Flood: smtpfake.FloodLine},
		"endless greeting lines":            {Flood: smtpfake.FloodLines},
		"endless EHLO lines after STARTTLS": {CA: ca, StartTLS: true, Flood: smtpfake.FloodLines, FloodAfterTLS: true},
		"endless EHLO line after STARTTLS":  {CA: ca, StartTLS: true, Flood: smtpfake.FloodLine, FloodAfterTLS: true},
	} {
		s := smtpfake.Start(t, o)
		enc := mail.EncryptionNone
		if o.StartTLS {
			enc = mail.EncryptionStartTLS
		}
		se := sendErr(t, transport(ca, otherPort).Send(ctx, config(s, enc), "bob@example.test", body))
		if !se.Session || !strings.Contains(se.Detail, "exceeded the size limit") {
			t.Errorf("%s: %+v", name, se)
		}
		if len(s.Messages()) != 0 {
			t.Errorf("%s: message accepted", name)
		}
	}
	// The exact line bound: 512 bytes including CRLF pass, 513 do not.
	ok := smtpfake.Start(t, smtpfake.Options{Replies: map[string]string{"RCPT": "250 " + strings.Repeat("x", 506)}})
	if err := transport(nil, otherPort).Send(ctx, config(ok, mail.EncryptionNone), "bob@example.test", body); err != nil {
		t.Fatal(err)
	}
	long := smtpfake.Start(t, smtpfake.Options{Replies: map[string]string{"RCPT": "250 " + strings.Repeat("x", 507)}})
	if se := sendErr(t, transport(nil, otherPort).Send(ctx, config(long, mail.EncryptionNone), "bob@example.test", body)); se.Session || se.Stage != mail.StageRcpt || !strings.Contains(se.Detail, "size limit") {
		t.Fatal(se)
	}
}

// D63 (M2): a 5xx before RCPT is session-level (never a message failure);
// only RCPT and DATA replies concern the message.
func TestSMTPFailureScope(t *testing.T) {
	ctx := context.Background()
	for verb, want := range map[string]struct {
		session bool
		stage   string
	}{
		"MAIL": {true, mail.StageMailFrom},
		"RCPT": {false, mail.StageRcpt},
		"DATA": {false, mail.StageData},
	} {
		s := smtpfake.Start(t, smtpfake.Options{Replies: map[string]string{verb: "550 5.7.1 refused"}})
		se := sendErr(t, transport(nil, otherPort).Send(ctx, config(s, mail.EncryptionNone), "bob@example.test", body))
		if se.Session != want.session || se.Stage != want.stage || se.Code != 550 || (!se.Session && se.Retry) {
			t.Errorf("%s: %+v", verb, se)
		}
	}
	// R2: a 421 closes the channel: session-level even at RCPT and DATA.
	for _, verb := range []string{"RCPT", "DATA"} {
		s := smtpfake.Start(t, smtpfake.Options{Replies: map[string]string{verb: "421 4.3.2 service shutting down"}})
		if se := sendErr(t, transport(nil, otherPort).Send(ctx, config(s, mail.EncryptionNone), "bob@example.test", body)); !se.Session || se.Code != 421 {
			t.Errorf("%s 421: %+v", verb, se)
		}
	}
	c := config(smtpfake.Start(t, smtpfake.Options{}), "ssl")
	if se := sendErr(t, transport(nil, otherPort).Send(ctx, c, "bob@example.test", body)); !se.Session || !strings.Contains(se.Detail, "Unsupported encryption") {
		t.Fatal(se)
	}
}
