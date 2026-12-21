package mail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/mail/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SMTP deadlines and pool size (D46 (2)): connect 10 s, the whole message
// 60 s, 4 connections.
const (
	ConnectTimeout = 10 * time.Second
	MessageTimeout = 60 * time.Second
	Connections    = 4
)

// Encryption modes of mail.encryption (D11).
const (
	EncryptionNone     = "none"
	EncryptionStartTLS = "starttls"
	EncryptionTLS      = "tls"
)

// Problem types of failed sends (D12, D19: the SPEC-0007 D62 URN shape).
const (
	ErrorTypeSendFailed    = "urn:halvo:problem:mail_send_failed"
	ErrorTypeNotConfigured = "urn:halvo:problem:mail_not_configured"
)

// MaxDetailBytes bounds a send failure's detail (D19).
const MaxDetailBytes = 1024

// Settings is the part of the settings store the mail module reads
// (*settings.Service implements it).
type Settings interface {
	String(ctx context.Context, dbtx db.DBTX, k gensettings.Key) (string, error)
	Int(ctx context.Context, dbtx db.DBTX, k gensettings.Key) (int64, error)
	Bool(ctx context.Context, dbtx db.DBTX, k gensettings.Key) (bool, error)
	Secret(ctx context.Context, dbtx db.DBTX, k gensettings.Key) (secret.Secret, error)
}

// Config is the effective mail configuration. Credentials are write-only
// in the API and revealed only to the selected transport (S-13).
type Config struct {
	Host         string
	Port         uint16
	Encryption   string
	Username     string
	Password     secret.Secret
	FromAddress  string
	FromName     string
	AllowPrivate bool

	transport     string
	mailgunDomain string
	mailgunRegion string
	providerKey   secret.Secret
}

// Configured reports whether the selected transport has its required settings.
func (c Config) Configured() bool {
	if c.FromAddress == "" {
		return false
	}
	switch c.transport {
	case "", transportSMTP:
		return c.Host != ""
	case transportMailgun:
		return c.mailgunDomain != "" && !c.providerKey.IsZero()
	case transportPostmark, transportMandrill:
		return !c.providerKey.IsZero()
	case transportSendmail, transportLog:
		return true
	default:
		return false
	}
}

// LoadConfig reads the mail.* keys (environment, database or default).
func LoadConfig(ctx context.Context, s Settings, dbtx db.DBTX) (Config, error) {
	var c Config
	var err error
	str := func(k gensettings.Key, dst *string) {
		if err == nil {
			*dst, err = s.String(ctx, dbtx, k)
		}
	}
	readSecret := func(k gensettings.Key, dst *secret.Secret) {
		if err == nil {
			*dst, err = s.Secret(ctx, dbtx, k)
		}
	}
	str(gensettings.MailTransport, &c.transport)
	str(gensettings.MailFromAddress, &c.FromAddress)
	str(gensettings.MailFromName, &c.FromName)
	switch c.transport {
	case "", transportSMTP:
		c.transport = transportSMTP
		str(gensettings.MailHost, &c.Host)
		str(gensettings.MailEncryption, &c.Encryption)
		str(gensettings.MailUsername, &c.Username)
		readSecret(gensettings.MailPassword, &c.Password)
	case transportMailgun:
		str(gensettings.MailMailgunDomain, &c.mailgunDomain)
		str(gensettings.MailMailgunRegion, &c.mailgunRegion)
		readSecret(gensettings.MailMailgunApiKey, &c.providerKey)
	case transportPostmark:
		readSecret(gensettings.MailPostmarkToken, &c.providerKey)
	case transportMandrill:
		readSecret(gensettings.MailMandrillApiKey, &c.providerKey)
	}
	if err != nil {
		return Config{}, fmt.Errorf("mail: settings: %w", err)
	}
	if c.transport != transportSMTP {
		return c, nil
	}
	port, err := s.Int(ctx, dbtx, gensettings.MailPort)
	if err != nil {
		return Config{}, fmt.Errorf("mail: settings: %w", err)
	}
	if port < 1 || port > 65535 {
		return Config{}, errors.New("mail: settings: port out of range")
	}
	c.Port = uint16(port)
	if c.AllowPrivate, err = s.Bool(ctx, dbtx, gensettings.MailAllowPrivateNetwork); err != nil {
		return Config{}, fmt.Errorf("mail: settings: %w", err)
	}
	return c, nil
}

// Session stages of an SMTP exchange. A failure in any stage before
// RCPT is a session-level (configuration or transport) failure; only RCPT
// and DATA concern the message (D63).
const (
	StageConnect  = "connect"
	StageTLS      = "tls"
	StageGreeting = "greeting"
	StageEHLO     = "ehlo"
	StageSTARTTLS = "starttls"
	StageAuth     = "auth"
	StageMailFrom = "mail_from"
	StageRcpt     = "rcpt"
	StageData     = "data"
)

// SendError is a classified send failure. Session marks a session-level
// failure (D63): it never fails a message, it pauses delivery. A
// message-level failure retries unless the server answered RCPT or DATA
// with 5xx (Retry false, D12). Detail holds the SMTP reply code and text or
// a fixed failure class, never credentials (D19, S-13).
type SendError struct {
	Session bool
	Retry   bool
	Stage   string
	Code    int
	Detail  string
}

func (e *SendError) Error() string { return "mail: send failed (" + e.Stage + "): " + e.Detail }

// failure is a session-level failure of stage.
func failure(stage, detail string) *SendError {
	return &SendError{Session: true, Retry: true, Stage: stage, Detail: detail}
}

// Resolver resolves the SMTP host for the private-network exceptions.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Transport sends messages over SMTP. Every connection goes through
// safehttp's PolicyDialer (D11, D33): the public baseline, the stored
// protection view as Deny and, with mail.allow_private_network, the host's
// private or loopback answers as exact exceptions on mail.port only.
type Transport struct {
	// RootCAs verifies the server certificate (nil: the system pool).
	// TLS verification is always on.
	RootCAs *x509.CertPool
	// Resolver resolves exceptions (nil: the system resolver).
	Resolver Resolver
	// Protection returns the stored SPEC-0007 D71 protection view as deny
	// tuples; an empty view fails closed.
	Protection func(ctx context.Context) ([]netip.AddrPort, error)
	// HeloName is the EHLO name (the public URL's host; "localhost" if empty).
	HeloName string
	// HeloNameSource resolves the current panel host before delivery.
	HeloNameSource func(context.Context) (string, error)
	// ConnectTimeout and MessageTimeout default to D46 (2) and are only
	// shortened by tests.
	ConnectTimeout time.Duration
	MessageTimeout time.Duration
}

// StoredProtection reads infra.panel_protection (SPEC-0007 D71) as deny
// tuples: an empty address is the wildcard of its port.
func StoredProtection(ctx context.Context, dbtx db.DBTX) ([]netip.AddrPort, error) {
	raw, err := store.New(dbtx).ProtectedTuples(ctx)
	if err != nil {
		return nil, fmt.Errorf("mail: protection view: %w", err)
	}
	var tuples []struct {
		Address string `json:"address"`
		Port    uint32 `json:"port"`
	}
	if err := json.Unmarshal(raw, &tuples); err != nil {
		return nil, errors.New("mail: protection view: malformed")
	}
	out := make([]netip.AddrPort, 0, len(tuples))
	for _, t := range tuples {
		if t.Port == 0 || t.Port > 65535 {
			return nil, errors.New("mail: protection view: invalid port")
		}
		addr := netip.IPv4Unspecified()
		if t.Address != "" {
			if addr, err = netip.ParseAddr(t.Address); err != nil {
				return nil, errors.New("mail: protection view: invalid address")
			}
		}
		out = append(out, netip.AddrPortFrom(addr.Unmap(), uint16(t.Port)))
	}
	return out, nil
}

// StoredProtectionFrom returns a Protection source reading dbtx.
func StoredProtectionFrom(dbtx db.DBTX) func(context.Context) ([]netip.AddrPort, error) {
	return func(ctx context.Context) ([]netip.AddrPort, error) { return StoredProtection(ctx, dbtx) }
}

func (t *Transport) dialer(ctx context.Context, c Config) (*safehttp.PolicyDialer, error) {
	if t.Protection == nil {
		return nil, failure(StageConnect, "The panel's protection view is unavailable.")
	}
	deny, err := t.Protection(ctx)
	if err != nil || len(deny) == 0 {
		return nil, failure(StageConnect, "The panel's protection view is unavailable.")
	}
	policy := safehttp.DialPolicy{Deny: deny, Ports: []uint16{c.Port}}
	if c.AllowPrivate {
		addrs, err := t.resolve(ctx, c.Host)
		if err != nil {
			return nil, failure(StageConnect, "The SMTP host could not be resolved.")
		}
		for _, a := range addrs {
			a = a.Unmap()
			switch {
			case a.IsLoopback():
				policy.AllowLoopback = append(policy.AllowLoopback, a)
			case a.IsPrivate():
				policy.AllowPrivate = append(policy.AllowPrivate, a)
			}
		}
	}
	d, err := safehttp.NewDialer(policy)
	if err != nil {
		return nil, failure(StageConnect, "The SMTP host is not allowed.")
	}
	return d, nil
}

func (t *Transport) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	var r Resolver = net.DefaultResolver
	if t.Resolver != nil {
		r = t.Resolver
	}
	addrs, err := r.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addrs) == 0 || len(addrs) > 64 {
		return nil, errors.New("mail: resolve failed")
	}
	return addrs, nil
}

func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

// Send delivers one rendered message to one recipient. It makes the network
// call itself and must never run inside a database transaction (D12,
// parity D2). The whole attempt (protection view, resolution, dial and
// session) runs within ConnectTimeout + MessageTimeout, so it always ends
// inside its delivery lease.
func (t *Transport) Send(ctx context.Context, c Config, to string, msg []byte) error {
	if c.Host == "" || c.FromAddress == "" {
		return failure(StageConnect, "Mail is not configured.")
	}
	if !ValidAddress(c.FromAddress) || !ValidAddress(to) || !validHeader(c.FromName) {
		return invalidMessage()
	}
	switch c.Encryption {
	case EncryptionNone, EncryptionStartTLS, EncryptionTLS:
	default:
		return failure(StageConnect, "Unsupported encryption mode.")
	}
	if c.Username != "" && c.Encryption == EncryptionNone {
		return failure(StageConnect, "SMTP authentication requires TLS or STARTTLS.")
	}
	ctx, cancel := context.WithTimeout(ctx, orDefault(t.ConnectTimeout, ConnectTimeout)+orDefault(t.MessageTimeout, MessageTimeout))
	defer cancel()
	d, err := t.dialer(ctx, c)
	if err != nil {
		return err
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, orDefault(t.ConnectTimeout, ConnectTimeout))
	conn, err := d.DialContext(dialCtx, "tcp", net.JoinHostPort(c.Host, strconv.Itoa(int(c.Port))))
	cancelDial()
	if err != nil {
		if errors.Is(err, safehttp.ErrBlockedAddress) {
			return failure(StageConnect, "The SMTP host is not allowed.")
		}
		if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
			return failure(StageConnect, "Connecting to the SMTP server timed out.")
		}
		return failure(StageConnect, "The SMTP server could not be reached.")
	}
	// The whole session, from the greeting to QUIT, shares one deadline
	// that never passes the attempt's; a canceled context closes the
	// connection.
	deadline := time.Now().Add(orDefault(t.MessageTimeout, MessageTimeout))
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	defer func() { _ = conn.Close() }()
	helo := t.HeloName
	if t.HeloNameSource != nil {
		var err error
		if helo, err = t.HeloNameSource(ctx); err != nil {
			return err
		}
	}
	if helo == "" || !validHelo(helo) {
		helo = "localhost"
	}
	s := &session{t: t, cfg: c, helo: helo}
	return s.run(ctx, conn, to, msg)
}

func (t *Transport) tlsConfig(c Config) *tls.Config {
	return &tls.Config{ServerName: c.Host, RootCAs: t.RootCAs, MinVersion: tls.VersionTLS12}
}

func isTimeout(err error) bool {
	ne, ok := errors.AsType[net.Error](err)
	return ok && ne.Timeout()
}

// classify turns a stage error into a SendError (D12, D63): before RCPT
// every failure is session-level, and so is a 421 (the server closes the
// channel) at any stage; at RCPT and DATA a 5xx reply is final for the
// message and everything else retries it.
func classify(err error, c Config, stage string) error {
	session := stage != StageRcpt && stage != StageData
	if se, ok := errors.AsType[*SendError](err); ok {
		return se
	}
	if reply, ok := errors.AsType[*ReplyError](err); ok {
		if reply.Code == 421 {
			session = true
		}
		detail := scrub(strconv.Itoa(reply.Code)+" "+reply.Msg, c)
		return &SendError{Session: session, Retry: session || reply.Code < 500 || reply.Code > 599, Stage: stage, Code: reply.Code, Detail: detail}
	}
	out := &SendError{Session: session, Retry: true, Stage: stage}
	switch {
	case errors.Is(err, errReplyTooLarge):
		out.Detail = "The SMTP server's reply exceeded the size limit (" + stage + ")."
	case errors.Is(err, errAuthNeedsTLS):
		out.Detail = "SMTP authentication requires TLS or STARTTLS."
	case isCertError(err):
		out.Detail = "The SMTP server's TLS certificate could not be verified."
	case isTimeout(err):
		out.Detail = "The SMTP server did not answer in time (" + stage + ")."
	default:
		out.Detail = "The SMTP connection failed (" + stage + ")."
	}
	return out
}

func isCertError(err error) bool {
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return true
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return true
	}
	_, ok := errors.AsType[x509.UnknownAuthorityError](err)
	return ok
}

// scrub bounds a server reply and removes anything that could be a
// credential echoed by the server (S-13): the username and password, raw
// and base64-encoded, and control characters.
func scrub(s string, c Config) string {
	var secrets []string
	for _, v := range []string{c.Username, c.Password.Reveal()} {
		if v == "" {
			continue
		}
		secrets = append(secrets, v, base64.StdEncoding.EncodeToString([]byte(v)))
	}
	if c.Username != "" && !c.Password.IsZero() {
		secrets = append(secrets, base64.StdEncoding.EncodeToString([]byte("\x00"+c.Username+"\x00"+c.Password.Reveal())))
	}
	for _, v := range secrets {
		s = strings.ReplaceAll(s, v, secret.Redacted)
	}
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
	return truncate(s, MaxDetailBytes)
}

// truncate cuts s to at most n bytes at a UTF-8 boundary.
func truncate(s string, n int) string {
	for len(s) > n {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}
