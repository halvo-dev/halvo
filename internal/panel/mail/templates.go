package mail

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"io/fs"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	netmail "net/mail"
	"net/textproto"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/panel/i18n"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Built-in templates (D13): a subject and a text and HTML body per template
// and locale, fixed in the binary (i18n.Files). No user value is ever parsed
// as a template; values reach the templates only through TemplateData.
type localeTemplates struct {
	text *template.Template
	html *htmltemplate.Template
}

var builtin = mustParse(i18n.Files(), Locales)

type buttonData struct{ Link, Label string }

// mustParse reads the templates of the Locales, those that have some. English
// has to be complete: it stands in for whatever another locale lacks (Render).
func mustParse(files fs.FS, locales []string) map[string]localeTemplates {
	out := map[string]localeTemplates{}
	funcs := map[string]any{"button": func(link, label string) buttonData { return buttonData{link, label} }}
	for _, loc := range locales {
		dir := i18n.Directory(loc)
		out[loc] = localeTemplates{
			text: template.Must(template.New(loc).Option("missingkey=error").ParseFS(files, dir+"/mail.txt.tmpl")),
			html: htmltemplate.Must(htmltemplate.New(loc).Funcs(funcs).Option("missingkey=error").ParseFS(files, dir+"/mail.html.tmpl")),
		}
	}
	for _, name := range Templates {
		if !out[i18n.Default].has(name) {
			panic("mail: missing template " + i18n.Default + "/" + name)
		}
	}
	return out
}

// has reports whether the locale has all parts of a template, so a mail never
// mixes two languages.
func (t localeTemplates) has(name string) bool {
	return t.text != nil && t.html != nil &&
		t.text.Lookup(name+".subject") != nil && t.text.Lookup(name+".text") != nil && t.html.Lookup(name+".html") != nil
}

// TemplateData is the only data the templates see (D13). It is built from
// an outbox row's data by allowlist (templateKeys): unknown keys are
// dropped, so nothing else can reach a mail.
type TemplateData struct {
	Lang            string
	PanelHost       string
	Link            string
	ServerName      string
	BackupName      string
	PermissionCount int64
	Succeeded       bool
	// Code is the emailed code of email_mfa_code (SPEC-0009 D5), taken
	// from the auth payload only (D54, D82); Purpose is mfa or sudo.
	Code    string
	Purpose string
	// FactorKind is totp, email or passkey (factor_added, factor_removed).
	FactorKind string
	// NewAddress is the requested address of email_change_notice.
	NewAddress string
}

// templateKeys lists the data keys each template accepts.
var templateKeys = map[string][]string{
	"account_setup":      {"server_name", "permission_count"},
	"password_reset":     {},
	"password_changed":   {},
	"subuser_added":      {"server_id", "server_name", "permission_count"},
	"subuser_removed":    {"server_id", "server_name"},
	"install_finished":   {"server_id", "server_name", "succeeded"},
	"reinstall_finished": {"server_id", "server_name", "succeeded"},
	"backup_finished":    {"server_id", "server_name", "backup_name", "succeeded"},
	"restore_finished":   {"server_id", "server_name", "backup_name", "succeeded"},
	"test":               {},
	// SPEC-0009 D68, D77.
	"email_mfa_code":       {"purpose"},
	"recovery_code_used":   {},
	"passkey_suspect":      {},
	"factor_added":         {"factor_kind"},
	"factor_removed":       {"factor_kind"},
	"email_change_confirm": {},
	"email_change_notice":  {"new_address"},
	// SPEC-0011 D42: no token, no node or error detail.
	"transfer_finished": {"server_id", "server_name", "succeeded"},
}

// emailCodePattern is an email MFA or sudo code (SPEC-0009 D5: 8 digits).
var emailCodePattern = regexp.MustCompile(`^[0-9]{8}$`)

// Rendered is one rendered mail.
type Rendered struct {
	Subject string
	Text    string
	HTML    string
}

// Renderer renders the built-in templates with links on the configured
// public URL (D13).
type Renderer struct {
	PublicURL *url.URL
	// PublicURLSource resolves the current app.public_url at render time.
	PublicURLSource func() (*url.URL, error)
}

func (r Renderer) link(path, fragment string) string {
	if r.PublicURL == nil {
		return ""
	}
	u := *r.PublicURL
	u.Path = strings.TrimSuffix(u.Path, "/") + path
	u.RawQuery, u.Fragment, u.RawFragment = "", "", ""
	s := u.String()
	if fragment != "" {
		// SPA token pages read the token from the fragment only, so it
		// never reaches a server log or a Referer (TASK-0100 review F1).
		s += "#" + fragment
	}
	return s
}

// plain removes control characters (line breaks included) from a value
// for the subject and the text body: a user-chosen name cannot add a line
// or a header (T-M02).
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "�"))
}

// Data builds the allowlisted template data of one row. token is the link
// token of an auth template (zero otherwise).
func (r Renderer) Data(templateName, locale string, raw []byte, token secret.Secret) (TemplateData, error) {
	if r.PublicURLSource != nil {
		var err error
		if r.PublicURL, err = r.PublicURLSource(); err != nil {
			return TemplateData{}, err
		}
	}
	allowed, ok := templateKeys[templateName]
	if !ok {
		return TemplateData{}, fmt.Errorf("%w: unknown template", ErrInvalidMessage)
	}
	var data map[string]any
	if len(raw) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&data); err != nil {
			return TemplateData{}, fmt.Errorf("%w: data", ErrInvalidMessage)
		}
	}
	d := TemplateData{Lang: locale, Succeeded: true}
	if r.PublicURL != nil {
		d.PanelHost = plain(r.PublicURL.Host)
	}
	serverID := ""
	for _, k := range allowed {
		v, present := data[k]
		if !present {
			continue
		}
		switch k {
		case "server_id":
			if s, ok := v.(string); ok && ids.Valid(ids.Server, s) {
				serverID = s
			}
		case "server_name":
			if s, ok := v.(string); ok {
				d.ServerName = plain(truncate(s, 191))
			}
		case "backup_name":
			if s, ok := v.(string); ok {
				d.BackupName = plain(truncate(s, 191))
			}
		case "permission_count":
			if n, ok := v.(json.Number); ok {
				if i, err := n.Int64(); err == nil && i >= 0 {
					d.PermissionCount = i
				}
			}
		case "succeeded":
			if b, ok := v.(bool); ok {
				d.Succeeded = b
			}
		case "purpose":
			if s, ok := v.(string); ok && (s == "mfa" || s == "sudo") {
				d.Purpose = s
			}
		case "factor_kind":
			if s, ok := v.(string); ok && (s == "totp" || s == "email" || s == "passkey") {
				d.FactorKind = s
			}
		case "new_address":
			if s, ok := v.(string); ok && ValidAddress(s) {
				d.NewAddress = s
			}
		}
	}
	if _, auth := AuthTemplates[templateName]; auth && token.IsZero() {
		// An auth mail without its link token would send a dead link.
		return TemplateData{}, fmt.Errorf("%w: auth mail without a token", ErrInvalidMessage)
	}
	switch templateName {
	case "account_setup":
		d.Link = r.link("/account-setup", "token="+url.QueryEscape(token.Reveal()))
	case "password_reset":
		d.Link = r.link("/password-reset/confirm", "token="+url.QueryEscape(token.Reveal()))
	case "password_changed", "email_change_notice":
		d.Link = r.link("/password-reset", "")
	case "email_mfa_code":
		// SPEC-0009 D5: the code mail never contains a link.
		if !emailCodePattern.MatchString(token.Reveal()) {
			return TemplateData{}, fmt.Errorf("%w: email code", ErrInvalidMessage)
		}
		if d.Purpose == "" {
			d.Purpose = "mfa"
		}
		d.Code, d.Link = token.Reveal(), ""
	case "email_change_confirm":
		d.Link = r.link("/account/email/confirm", "token="+url.QueryEscape(token.Reveal()))
	case "recovery_code_used", "passkey_suspect", "factor_added", "factor_removed":
		d.Link = r.link("/account/security", "")
	default:
		if serverID != "" {
			d.Link = r.link("/servers/"+serverID, "")
		} else {
			d.Link = r.link("/", "")
		}
	}
	return d, nil
}

// Render renders one template in one of i18n.Locales, in English when the
// locale has no translation of it.
func (r Renderer) Render(templateName, locale string, d TemplateData) (Rendered, error) {
	if !slices.Contains(i18n.Locales, locale) {
		return Rendered{}, fmt.Errorf("%w: unknown locale", ErrInvalidMessage)
	}
	if _, ok := templateKeys[templateName]; !ok {
		return Rendered{}, fmt.Errorf("%w: unknown template", ErrInvalidMessage)
	}
	t := builtin[locale]
	if !t.has(templateName) {
		t, d.Lang = builtin[i18n.Default], i18n.Default
	}
	var subject, text, html bytes.Buffer
	if err := t.text.ExecuteTemplate(&subject, templateName+".subject", d); err != nil {
		return Rendered{}, errors.New("mail: render subject")
	}
	if err := t.text.ExecuteTemplate(&text, templateName+".text", d); err != nil {
		return Rendered{}, errors.New("mail: render text")
	}
	if err := t.html.ExecuteTemplate(&html, templateName+".html", d); err != nil {
		return Rendered{}, errors.New("mail: render html")
	}
	return Rendered{Subject: strings.TrimSpace(plain(subject.String())), Text: strings.TrimLeft(text.String(), "\n"), HTML: html.String()}, nil
}

// ValidAddress accepts a bare addr-spec (no display name, no line breaks).
func ValidAddress(s string) bool {
	if s == "" || len(s) > 254 || strings.ContainsAny(s, "\r\n\x00<>") {
		return false
	}
	a, err := netmail.ParseAddress(s)
	return err == nil && a.Name == "" && a.Address == s
}

func validHeader(value string) bool {
	return !strings.ContainsAny(value, "\r\n\x00")
}

func validateMessage(from netmail.Address, to string, m Rendered) error {
	if !ValidAddress(from.Address) || !ValidAddress(to) || !validHeader(from.Name) || !validHeader(m.Subject) {
		return invalidMessage()
	}
	return nil
}

// encodeSubject RFC 2047-encodes the subject. A subject that contains
// "=?" is always encoded, even when it is ASCII, so a user-chosen name that
// is itself an encoded word is shown literally, never decoded by the mail
// client.
func encodeSubject(s string) string {
	if !strings.Contains(s, "=?") {
		return mime.QEncoding.Encode("utf-8", s)
	}
	// Encoded words of at most 45 input bytes (60 base64 characters, under
	// the 75-character limit), cut at UTF-8 boundaries.
	var words []string
	for s != "" {
		n := min(len(s), 45)
		for n < len(s) && !utf8.RuneStart(s[n]) {
			n--
		}
		words = append(words, "=?utf-8?b?"+base64.StdEncoding.EncodeToString([]byte(s[:n]))+"?=")
		s = s[n:]
	}
	return strings.Join(words, "\r\n ")
}

// Compose builds the RFC 5322 message: multipart/alternative with
// quoted-printable text and HTML parts. Header values are RFC 2047
// encoded, so no value can add a header line.
func Compose(from netmail.Address, to string, m Rendered, now time.Time) ([]byte, error) {
	if err := validateMessage(from, to, m); err != nil {
		return nil, err
	}
	from.Name = plain(from.Name)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	var id [16]byte
	_, _ = rand.Read(id[:])
	domain := from.Address[strings.LastIndexByte(from.Address, '@')+1:]
	header := []string{
		"From: " + from.String(),
		"To: " + (&netmail.Address{Address: to}).String(),
		"Subject: " + encodeSubject(m.Subject),
		"Date: " + now.UTC().Format(time.RFC1123Z),
		"Message-ID: <" + hex.EncodeToString(id[:]) + "@" + domain + ">",
		"MIME-Version: 1.0",
		"Auto-Submitted: auto-generated",
		`Content-Type: multipart/alternative; boundary="` + mw.Boundary() + `"`,
	}
	var out bytes.Buffer
	out.WriteString(strings.Join(header, "\r\n"))
	out.WriteString("\r\n\r\n")
	for _, part := range []struct{ typ, body string }{{"text/plain; charset=utf-8", m.Text}, {"text/html; charset=utf-8", m.HTML}} {
		w, err := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {part.typ}, "Content-Transfer-Encoding": {"quoted-printable"}})
		if err != nil {
			return nil, err
		}
		qp := quotedprintable.NewWriter(w)
		if _, err := qp.Write([]byte(strings.ReplaceAll(part.body, "\n", "\r\n"))); err != nil {
			return nil, err
		}
		if err := qp.Close(); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	out.Write(buf.Bytes())
	return out.Bytes(), nil
}
