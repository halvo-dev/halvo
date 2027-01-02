package mail_test

import (
	"errors"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	netmail "net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/i18n"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

func renderer(t *testing.T) mail.Renderer {
	t.Helper()
	u, err := url.Parse("https://panel.example.test/base/")
	if err != nil {
		t.Fatal(err)
	}
	return mail.Renderer{PublicURL: u}
}

func data(t *testing.T, m map[string]any) []byte {
	t.Helper()
	raw, err := genactivity.CanonicalJSON(m)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// D13, D14: every template renders in every translated
// language, with a subject and a text
// and HTML body; German copy uses the formal "Sie" (2026-11-25).
func TestTemplatesRender(t *testing.T) {
	r := renderer(t)
	server := ids.New(ids.Server)
	raw := data(t, map[string]any{"server_id": server, "server_name": "Lobby", "backup_name": "nightly", "permission_count": 4, "succeeded": true})
	informal := regexp.MustCompile(`(?i)\b(du|dich|dir|dein|deine|deinen|euch|euer)\b`)
	for _, name := range mail.Templates {
		tok := secret.New("tok")
		if name == "email_mfa_code" {
			tok = secret.New("12345678")
		}
		for _, loc := range mail.Locales {
			d, err := r.Data(name, loc, raw, tok)
			if err != nil {
				t.Fatal(name, loc, err)
			}
			out, err := r.Render(name, loc, d)
			if err != nil {
				t.Fatal(name, loc, err)
			}
			root := `<html lang="` + loc + `">`
			if loc == "ar" {
				root = `<html lang="ar" dir="rtl">`
			}
			if out.Subject == "" || strings.TrimSpace(out.Text) == "" || !strings.Contains(out.HTML, root) {
				t.Fatalf("%s/%s: %+v", name, loc, out)
			}
			if strings.Contains(out.Text, "<no value>") || strings.Contains(out.HTML, "<no value>") {
				t.Fatalf("%s/%s: missing value", name, loc)
			}
			if loc == "de" && (informal.MatchString(out.Subject) || informal.MatchString(out.Text) || informal.MatchString(out.HTML)) {
				t.Errorf("%s: informal German: %s", name, out.Text)
			}
			if name == "subuser_added" && !strings.Contains(out.Text, "https://panel.example.test/base/servers/"+server) {
				t.Errorf("%s/%s: server link: %s", name, loc, out.Text)
			}
		}
	}
	d, _ := r.Data("backup_finished", "de", data(t, map[string]any{"server_name": "Lobby", "succeeded": false}), secret.Secret{})
	out, _ := r.Render("backup_finished", "de", d)
	if out.Subject != "Backup fehlgeschlagen: Lobby" || !strings.Contains(out.Text, "Guten Tag") {
		t.Fatal(out.Subject, out.Text)
	}
}

// SPEC-0009 AC-19 (D5, D52, D68, D77, D80, D81): the auth mails render in
// EN and DE from allowlisted data. The email code mail carries the code
// from the auth payload only, never a link, and refuses anything but 8
// digits; the email change link carries its token in the fragment of
// /account/email/confirm; the notice shows the requested address only when
// it is a valid address; the factor kind names the factor; the notices
// link to the account security page.
// AC: SPEC-0009 AC-19
func TestAuthTemplates(t *testing.T) {
	r := renderer(t)
	for _, loc := range mail.Locales {
		for _, purpose := range []string{"mfa", "sudo"} {
			d, err := r.Data("email_mfa_code", loc, data(t, map[string]any{"purpose": purpose, "code": "99999999"}), secret.New("01234567"))
			if err != nil {
				t.Fatal(err)
			}
			out, err := r.Render("email_mfa_code", loc, d)
			if err != nil {
				t.Fatal(err)
			}
			if d.Link != "" || d.Purpose != purpose || !strings.Contains(out.Text, "01234567") || !strings.Contains(out.HTML, "01234567") ||
				strings.Contains(out.Text, "99999999") || strings.Contains(out.Text, "http") || strings.Contains(out.HTML, "href=") {
				t.Fatalf("email_mfa_code %s/%s: %+v %s", loc, purpose, d, out.Text)
			}
		}
		if _, err := r.Data("email_mfa_code", loc, nil, secret.New("1234567x")); !errors.Is(err, mail.ErrInvalidMessage) {
			t.Fatalf("a non-digit code rendered: %v", err)
		}
		if _, err := r.Data("email_mfa_code", loc, nil, secret.Secret{}); !errors.Is(err, mail.ErrInvalidMessage) {
			t.Fatalf("a code mail without a code rendered: %v", err)
		}
		d, err := r.Data("email_change_confirm", loc, nil, secret.New("abc-_DEF"))
		if err != nil || d.Link != "https://panel.example.test/base/account/email/confirm#token=abc-_DEF" {
			t.Fatalf("email_change_confirm link %q %v", d.Link, err)
		}
		d, _ = r.Data("email_change_notice", loc, data(t, map[string]any{"new_address": "new@example.test"}), secret.Secret{})
		out, _ := r.Render("email_change_notice", loc, d)
		if !strings.Contains(out.Text, "new@example.test") || d.Link != "https://panel.example.test/base/password-reset" {
			t.Fatalf("email_change_notice %s: %s", loc, out.Text)
		}
		d, _ = r.Data("email_change_notice", loc, data(t, map[string]any{"new_address": "x@example.test\r\nBcc: y@example.test"}), secret.Secret{})
		if d.NewAddress != "" {
			t.Fatalf("an invalid address reached the notice: %q", d.NewAddress)
		}
		kinds := map[string]bool{} // each kind has words of its own, in every language
		for kind, want := range map[string]map[string]string{
			"totp": {"en": "authenticator app", "de": "Authenticator-App"}, "email": {"en": "Email codes", "de": "Code per E-Mail"},
			"passkey": {"en": "passkey", "de": "Passkey"}, "bogus": {"en": "A second factor", "de": "Ein zweiter Faktor"},
		} {
			for _, name := range []string{"factor_added", "factor_removed"} {
				d, _ := r.Data(name, loc, data(t, map[string]any{"factor_kind": kind}), secret.Secret{})
				out, _ := r.Render(name, loc, d)
				kinds[name+out.HTML] = true
				if !strings.Contains(out.HTML, want[loc]) || d.Link != "https://panel.example.test/base/account/security" {
					t.Fatalf("%s %s/%s: %s", name, loc, kind, out.HTML)
				}
			}
		}
		if len(kinds) != 8 {
			t.Errorf("%s: %d different mails about four kinds of factor, want 8", loc, len(kinds))
		}
	}
}

// D13, TASK-0100 F1: link tokens travel only in the URL fragment of the
// SPA token pages, never in a query.
func TestTemplateTokenLinks(t *testing.T) {
	r := renderer(t)
	for _, c := range []struct{ name, path string }{{"account_setup", "/account-setup"}, {"password_reset", "/password-reset/confirm"}} {
		name, want := c.name, "https://panel.example.test/base"+c.path+"#token=abc-_DEF"
		d, err := r.Data(name, "en", nil, secret.New("abc-_DEF"))
		if err != nil {
			t.Fatal(err)
		}
		if d.Link != want {
			t.Fatal(name, d.Link)
		}
		out, _ := r.Render(name, "en", d)
		if !strings.Contains(out.Text, want) || !strings.Contains(out.HTML, `href="`+want+`"`) || strings.Contains(out.Text, "?token") {
			t.Fatal(name, out.Text)
		}
	}
	if _, err := r.Data("password_reset", "en", nil, secret.Secret{}); !errors.Is(err, mail.ErrInvalidMessage) {
		t.Fatal("auth mail without a token rendered:", err)
	}
	d, _ := r.Data("password_changed", "en", nil, secret.Secret{})
	if d.Link != "https://panel.example.test/base/password-reset" {
		t.Fatal(d.Link)
	}
}

// D13, T-M02: data is allowlisted per template; user-chosen names are
// escaped in HTML and cannot add lines or headers.
func TestTemplateEscapingAndAllowlist(t *testing.T) {
	r := renderer(t)
	name := "<script>alert(1)</script>\r\nBcc: victim@example.test"
	raw := data(t, map[string]any{"server_name": name, "server_id": "javascript:alert(1)", "token": "leak-me", "link": "https://evil.example", "permission_count": 2})
	d, err := r.Data("subuser_added", "en", raw, secret.Secret{})
	if err != nil {
		t.Fatal(err)
	}
	if d.Link != "https://panel.example.test/base/" {
		t.Fatal("invalid server ID reached the link:", d.Link)
	}
	out, err := r.Render("subuser_added", "en", d)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.HTML, "<script>") || !strings.Contains(out.HTML, "&lt;script&gt;") {
		t.Fatal(out.HTML)
	}
	for _, s := range []string{out.Subject, out.Text, out.HTML} {
		if strings.Contains(s, "leak-me") || strings.Contains(s, "evil.example") || strings.Contains(s, "\r") {
			t.Fatal(s)
		}
	}
	if strings.Contains(out.Subject, "\n") {
		t.Fatal(out.Subject)
	}
	msg, err := mail.Compose(netmail.Address{Name: "Halvo", Address: "panel@example.test"}, "bob@example.test", out, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := netmail.ReadMessage(strings.NewReader(string(msg)))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Header.Get("Bcc") != "" || len(parsed.Header["To"]) != 1 {
		t.Fatal(parsed.Header)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
	if err != nil || !strings.Contains(subject, "Bcc: victim@example.test") || strings.ContainsAny(subject, "\r\n") {
		t.Fatal(subject, err)
	}
	_, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	mr := multipart.NewReader(parsed.Body, params["boundary"])
	types := []string{}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(part)
		types = append(types, part.Header.Get("Content-Type"))
		if len(b) == 0 {
			t.Fatal("empty part")
		}
	}
	if strings.Join(types, ",") != "text/plain; charset=utf-8,text/html; charset=utf-8" {
		t.Fatal(types)
	}
	if _, err := mail.Compose(netmail.Address{Address: "panel@example.test"}, "bob@example.test\r\nRCPT TO:<x@y>", out, time.Now()); err == nil {
		t.Fatal("recipient with a line break accepted")
	}
}

// N2: a subject holding a literal encoded word is always encoded, so the
// mail client shows the name, never its decoded form.
func TestSubjectEncodedWordStaysLiteral(t *testing.T) {
	name := "=?utf-8?q?Your_account_is_locked?= " + strings.Repeat("long name ", 8)
	msg, err := mail.Compose(netmail.Address{Address: "panel@example.test"}, "bob@example.test", mail.Rendered{Subject: name, Text: "x", HTML: "x"}, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := netmail.ReadMessage(strings.NewReader(string(msg)))
	if err != nil {
		t.Fatal(err)
	}
	raw := parsed.Header.Get("Subject")
	if strings.Contains(raw, "=?utf-8?q?") {
		t.Fatal("literal encoded word in the header:", raw)
	}
	decoded, err := new(mime.WordDecoder).DecodeHeader(raw)
	if err != nil || decoded != name {
		t.Fatalf("%q %v", decoded, err)
	}
}

// SPEC-0011 D42 (TASK-0105): transfer_finished in EN and DE, formal "Sie"
// (TestTemplatesRender), success and failure, the server link without a
// token.
func TestTransferFinishedTemplate(t *testing.T) {
	r := renderer(t)
	server := ids.New(ids.Server)
	for _, c := range []struct {
		loc     string
		ok      bool
		subject string
	}{
		{"en", true, "Transfer finished: Lobby"}, {"en", false, "Transfer failed: Lobby"},
		{"de", true, "Übertragung abgeschlossen: Lobby"}, {"de", false, "Übertragung fehlgeschlagen: Lobby"},
	} {
		d, err := r.Data("transfer_finished", c.loc, data(t, map[string]any{"server_id": server, "server_name": "Lobby", "succeeded": c.ok}), secret.Secret{})
		if err != nil {
			t.Fatal(err)
		}
		out, err := r.Render("transfer_finished", c.loc, d)
		if err != nil {
			t.Fatal(err)
		}
		if out.Subject != c.subject || !strings.Contains(out.Text, "https://panel.example.test/base/servers/"+server) || strings.Contains(out.Text, "token") {
			t.Errorf("%s %v: %s\n%s", c.loc, c.ok, out.Subject, out.Text)
		}
	}
}

// Every locale of the panel renders every mail; one without its own
// templates reads English and says so in its lang attribute.
//
// Task: TASK-0602 AC-03
func TestRenderInEveryLocale(t *testing.T) {
	r := renderer(t)
	raw := data(t, map[string]any{"server_name": "Lobby", "succeeded": true})
	for _, name := range mail.Templates {
		tok := secret.New("12345678")
		render := func(loc string) mail.Rendered {
			t.Helper()
			d, err := r.Data(name, loc, raw, tok)
			if err != nil {
				t.Fatal(name, loc, err)
			}
			out, err := r.Render(name, loc, d)
			if err != nil {
				t.Fatal(name, loc, err)
			}
			return out
		}
		english := render("en")
		for _, loc := range i18n.Locales {
			if out := render(loc); !slices.Contains(i18n.Supported, loc) && out != english {
				t.Errorf("%s/%s is not the English mail: %+v", name, loc, out)
			}
		}
	}
	if _, err := r.Render("test", "xx", mail.TemplateData{}); !errors.Is(err, mail.ErrInvalidMessage) {
		t.Errorf("an unknown locale rendered: %v", err)
	}
}

// A translation carries the same values as the English mail, in the subject,
// the text and the HTML, and escapes them the same way.
//
// Task: TASK-0603 AC-01, TASK-0604 AC-01, TASK-0605 AC-01, TASK-0606 AC-01, TASK-0607 AC-01
func TestTranslationsKeepTheValues(t *testing.T) {
	r := renderer(t)
	server := ids.New(ids.Server)
	values := []string{
		"<b>Lobby</b>", "&lt;b&gt;Lobby&lt;/b&gt;", "nightly-7", "4711", "new@example.test", "01234567", "tok-_9",
		"panel.example.test", `href="https://panel.example.test/base/`, server, "<p", "<a ", "style=",
	}
	for _, name := range mail.Templates {
		tok := secret.New("tok-_9")
		if name == "email_mfa_code" {
			tok = secret.New("01234567")
		}
		for _, more := range []map[string]any{
			{"succeeded": true, "purpose": "mfa", "factor_kind": "totp"},
			{"succeeded": false, "purpose": "sudo", "factor_kind": "email"},
			{"succeeded": false, "purpose": "mfa", "factor_kind": "passkey"},
		} {
			raw := map[string]any{
				"server_id": server, "server_name": "<b>Lobby</b>", "backup_name": "nightly-7",
				"permission_count": 4711, "new_address": "new@example.test",
			}
			maps.Copy(raw, more)
			render := func(loc string) map[string]string {
				t.Helper()
				d, err := r.Data(name, loc, data(t, raw), tok)
				if err != nil {
					t.Fatal(name, loc, err)
				}
				out, err := r.Render(name, loc, d)
				if err != nil {
					t.Fatal(name, loc, err)
				}
				return map[string]string{"subject": out.Subject, "text": out.Text, "html": out.HTML}
			}
			english := render("en")
			for _, loc := range mail.Locales {
				for part, got := range render(loc) {
					for _, v := range values {
						if in, want := strings.Contains(got, v), strings.Contains(english[part], v); in != want {
							t.Errorf("%s/%s %s: %q there is %t, in English %t: %s", name, loc, part, v, in, want, got)
						}
					}
				}
			}
		}
	}
}
