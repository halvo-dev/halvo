package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	netmail "net/mail"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"testing"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/secret"
)

const (
	fixtureSender    = "panel@example.test"
	fixtureRecipient = "recipient@example.test"
	fixtureKey       = "fixture-provider-credential"
)

type transportSettings struct {
	strings map[gensettings.Key]string
	secrets map[gensettings.Key]secret.Secret
}

func (s transportSettings) String(_ context.Context, _ db.DBTX, k gensettings.Key) (string, error) {
	return s.strings[k], nil
}

func (s transportSettings) Secret(_ context.Context, _ db.DBTX, k gensettings.Key) (secret.Secret, error) {
	value, ok := s.secrets[k]
	if !ok {
		return secret.Secret{}, errors.New("unexpected secret setting")
	}
	return value, nil
}

func (transportSettings) Int(context.Context, db.DBTX, gensettings.Key) (int64, error) {
	return 0, errors.New("unexpected SMTP port setting")
}

func (transportSettings) Bool(context.Context, db.DBTX, gensettings.Key) (bool, error) {
	return false, errors.New("unexpected SMTP network setting")
}

func providerSettings(transport string, key gensettings.Key) transportSettings {
	return transportSettings{
		strings: map[gensettings.Key]string{
			gensettings.MailTransport: transport, gensettings.MailFromAddress: fixtureSender,
			gensettings.MailFromName: "Halvo", gensettings.MailMailgunDomain: "mg.example.test",
			gensettings.MailMailgunRegion: "eu",
		},
		secrets: map[gensettings.Key]secret.Secret{key: secret.New(fixtureKey)},
	}
}

func providerFixture(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestProviderTransportsSendRenderedTemplate(t *testing.T) {
	// Success responses follow each provider's documented response format.
	tests := []struct {
		transport     string
		key           gensettings.Key
		url, response string
	}{
		{transportMailgun, gensettings.MailMailgunApiKey, "https://api.eu.mailgun.net/v3/mg.example.test/messages",
			`{"id":"<message@mg.example.test>","message":"Queued. Thank you."}`},
		{transportPostmark, gensettings.MailPostmarkToken, "https://api.postmarkapp.com/email",
			`{"To":"recipient@example.test","MessageID":"0a129aee-e1cd-480d-b08d-4f48548ff48d","ErrorCode":0,"Message":"OK"}`},
		{transportMandrill, gensettings.MailMandrillApiKey, "https://mandrillapp.com/api/1.4/messages/send",
			`[{"email":"recipient@example.test","status":"queued","_id":"message","queued_reason":"attachments"}]`},
	}
	for _, tt := range tests {
		t.Run(tt.transport, func(t *testing.T) {
			d := Delivery{Settings: providerSettings(tt.transport, tt.key)}
			cfg, err := d.Config(t.Context())
			if err != nil || !cfg.Configured() {
				t.Fatalf("load transport configuration: %v", err)
			}
			expected, err := d.Renderer.Render("test", "de", TemplateData{Lang: "de"})
			if err != nil {
				t.Fatal(err)
			}
			called := false
			d.providerDo = func(req *http.Request) (*http.Response, error) {
				called = true
				defer func() { _ = req.Body.Close() }()
				if req.URL.String() != tt.url || req.Method != http.MethodPost || req.Header.Get("Accept") != "application/json" {
					t.Fatalf("unexpected provider endpoint or method: %s %s", req.Method, req.URL)
				}
				var from, to, subject, plain, html string
				switch tt.transport {
				case transportMailgun:
					if user, key, ok := req.BasicAuth(); !ok || user != "api" || key != fixtureKey {
						t.Fatal("invalid Mailgun authorization")
					}
					if err := req.ParseMultipartForm(1 << 20); err != nil {
						t.Fatal(err)
					}
					from, to, subject = req.FormValue("from"), req.FormValue("to"), req.FormValue("subject")
					plain, html = req.FormValue("text"), req.FormValue("html")
				case transportPostmark:
					if req.Header.Get("X-Postmark-Server-Token") != fixtureKey {
						t.Fatal("invalid Postmark authorization")
					}
					var body struct{ From, To, Subject, TextBody, HtmlBody string }
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					from, to, subject, plain, html = body.From, body.To, body.Subject, body.TextBody, body.HtmlBody
				case transportMandrill:
					var body struct {
						Key     string          `json:"key"`
						Message mandrillMessage `json:"message"`
					}
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					if body.Key != fixtureKey || len(body.Message.To) != 1 || body.Message.To[0].Type != "to" {
						t.Fatal("invalid Mandrill authorization or recipient")
					}
					m := body.Message
					from, to, subject, plain, html = (&netmail.Address{Address: m.FromEmail, Name: m.FromName}).String(), m.To[0].Email, m.Subject, m.Text, m.HTML
				}
				if sender, err := netmail.ParseAddress(from); err != nil || sender.Address != fixtureSender || sender.Name != "Halvo" {
					t.Fatalf("invalid sender: %q, %v", from, err)
				}
				if to != fixtureRecipient || subject != expected.Subject || plain != expected.Text || html != expected.HTML {
					t.Fatal("provider did not receive the localized template")
				}
				return providerFixture(http.StatusOK, tt.response), nil
			}
			if err := d.sendClaimed(t.Context(), cfg, &Claimed{Template: "test", Locale: "de", Recipient: fixtureRecipient}); err != nil || !called {
				t.Fatalf("template delivery failed: %v", err)
			}
		})
	}
}

func TestSendTestProviderErrorsAreRedacted(t *testing.T) {
	for _, tt := range []struct {
		transport string
		key       gensettings.Key
		status    int
		body      string
	}{
		{transportMailgun, gensettings.MailMailgunApiKey, http.StatusUnauthorized, `{"message":"` + fixtureKey + `"}`},
		{transportPostmark, gensettings.MailPostmarkToken, http.StatusOK, `{"ErrorCode":300,"Message":"` + fixtureKey + `"}`},
		{transportMandrill, gensettings.MailMandrillApiKey, http.StatusOK, `[{"status":"rejected","reject_reason":"` + fixtureKey + `"}]`},
	} {
		t.Run(tt.transport, func(t *testing.T) {
			var logs bytes.Buffer
			d := Delivery{Settings: providerSettings(tt.transport, tt.key), Logger: slog.New(slog.NewJSONHandler(&logs, nil))}
			d.providerDo = func(req *http.Request) (*http.Response, error) {
				_ = req.Body.Close()
				if _, ok := req.Context().Deadline(); !ok {
					t.Fatal("test mail has no deadline")
				}
				return providerFixture(tt.status, tt.body), nil
			}
			res, err := d.SendTest(t.Context(), fixtureRecipient, "en")
			if err != nil || res.OK || res.ErrorType != ErrorTypeSendFailed || res.Detail == "" {
				t.Fatalf("expected a classified delivery failure: %+v, %v", res, err)
			}
			if strings.Contains(res.Detail, fixtureKey) || strings.Contains(logs.String(), fixtureKey) {
				t.Fatal("provider credential in test mail result or logs")
			}
		})
	}
}

func TestSendmailDeliversRenderedTemplate(t *testing.T) {
	d := Delivery{
		sendmailRun: func(cmd *exec.Cmd) error {
			if cmd.Path != "/usr/sbin/sendmail" || !slices.Equal(cmd.Args, []string{cmd.Path, "-i", "--", fixtureRecipient}) {
				t.Fatalf("unexpected sendmail invocation: %q", cmd.Args)
			}
			m, err := netmail.ReadMessage(cmd.Stdin)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(m.Body)
			if err != nil {
				t.Fatal(err)
			}
			if m.Header.Get("Subject") != "Halvo test mail" || !strings.Contains(m.Header.Get("From"), fixtureSender) ||
				!bytes.Contains(body, []byte("text/plain")) || !bytes.Contains(body, []byte("text/html")) || !bytes.Contains(body, []byte("Hello,")) {
				t.Fatal("sendmail did not receive the rendered template")
			}
			return nil
		},
	}
	cfg := Config{transport: transportSendmail, FromAddress: fixtureSender}
	if err := d.sendClaimed(t.Context(), cfg, &Claimed{Template: "test", Locale: "en", Recipient: fixtureRecipient}); err != nil {
		t.Fatal(err)
	}
}

func TestLogTransportRecordsSetupMetadataOnly(t *testing.T) {
	const token = "fixture-account-setup-token"
	var logs bytes.Buffer
	d := Delivery{
		Renderer: Renderer{PublicURL: &url.URL{Scheme: "https", Host: "private-panel.example.test"}},
		Logger:   slog.New(slog.NewJSONHandler(&logs, nil)),
	}
	cfg := Config{transport: transportLog, FromAddress: fixtureSender}
	c := &Claimed{Template: "account_setup", Locale: "en", Recipient: fixtureRecipient, Token: secret.New(token)}
	if err := d.sendClaimed(t.Context(), cfg, c); err != nil {
		t.Fatal(err)
	}
	var entry map[string]any
	if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"template": "account_setup", "locale": "en", "transport": "log", "result": "logged"} {
		if entry[key] != value {
			t.Errorf("missing metadata field %q", key)
		}
	}
	if size, ok := entry["message_size"].(float64); !ok || size <= 0 || entry["time"] == nil {
		t.Fatal("missing message size or timestamp")
	}
	for _, sensitive := range []string{fixtureRecipient, fixtureSender, token, "private-panel.example.test", "Set up your Halvo account", "Hello,"} {
		if strings.Contains(logs.String(), sensitive) {
			t.Fatal("private mail content in delivery log")
		}
	}
}

func TestAllMailTransportsRejectNewlineHeaders(t *testing.T) {
	for _, transport := range []string{transportSMTP, transportMailgun, transportPostmark, transportMandrill, transportSendmail, transportLog} {
		t.Run(transport, func(t *testing.T) {
			var logs bytes.Buffer
			d := Delivery{
				Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
				providerDo: func(*http.Request) (*http.Response, error) {
					t.Fatal("invalid mail reached a provider")
					return nil, nil
				},
				sendmailRun: func(*exec.Cmd) error {
					t.Fatal("invalid mail reached sendmail")
					return nil
				},
			}
			cfg := Config{transport: transport, FromAddress: fixtureSender}
			for _, tt := range []struct{ from, name, to, subject string }{
				{fixtureSender, "Halvo", fixtureRecipient + "\r\nnew line", "Subject"},
				{fixtureSender + "\nnew line", "Halvo", fixtureRecipient, "Subject"},
				{fixtureSender, "Halvo\r\nnew line", fixtureRecipient, "Subject"},
				{fixtureSender, "Halvo", fixtureRecipient, "Subject\nnew line"},
			} {
				err := d.sendRendered(t.Context(), cfg, &Claimed{Recipient: tt.to}, netmail.Address{Address: tt.from, Name: tt.name}, Rendered{Subject: tt.subject})
				if se, ok := errors.AsType[*SendError](err); !ok || se.Stage != StageData || se.Retry {
					t.Fatalf("expected a terminal validation error, got %v", err)
				}
			}
			if logs.Len() != 0 {
				t.Fatal("invalid mail reached the log transport")
			}
		})
	}
}
