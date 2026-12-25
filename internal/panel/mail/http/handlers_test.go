package http_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/mail"
	mailhttp "github.com/halvo/halvo/internal/panel/mail/http"
	"github.com/halvo/halvo/internal/panel/mail/smtpfake"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/secret"
)

const relayPassword = "test-mail relay secret"

func update(t *testing.T, p *paneltest.Panel, changes map[string]settings.Change) {
	t.Helper()
	if _, err := p.App.Settings.Update(context.Background(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, changes); err != nil {
		t.Fatal(err)
	}
}

type result struct {
	OK        bool    `json:"ok"`
	ErrorType *string `json:"error_type"`
	Detail    string  `json:"detail"`
}

func TestLogMailWithoutSMTPHost(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("log-mail", true)
	update(t, p, map[string]settings.Change{
		"mail.transport": {Value: "log"}, "mail.from_address": {Value: "panel@example.test"},
	})
	res := p.Do(paneltest.Request{
		Method: http.MethodPost, Path: "/api/application/settings/mail/test", Cookie: p.Login(root),
		Body: map[string]string{"to": root.Email},
	})
	var test result
	res.JSON(t, &test)
	if res.Status != http.StatusOK || !test.OK || test.ErrorType != nil {
		t.Fatalf("test mail: %d %s", res.Status, res.Body)
	}

	res = p.Do(paneltest.Request{
		Method: http.MethodPost, Path: "/api/client/auth/password-reset", Body: map[string]string{"email": root.Email},
	})
	if res.Status != http.StatusAccepted {
		t.Fatalf("password reset: %d %s", res.Status, res.Body)
	}
	sent, err := p.App.MailDelivery.Deliver(t.Context())
	if err != nil || sent != 1 {
		t.Fatalf("expected one password reset mail to reach the log transport, got %d: %v", sent, err)
	}
	logs := p.Logs.String()
	if !strings.Contains(logs, `"template":"test"`) || !strings.Contains(logs, `"template":"password_reset"`) || strings.Contains(logs, root.Email) {
		t.Fatal("expected metadata only for the test mail and password reset")
	}
}

// AC-10, D19, S-13: the test mail endpoint sends synchronously through the
// configured SMTP (TLS, AUTH), reports failures as 200 with
// mail_send_failed and an SMTP detail without credentials, answers
// mail_not_configured without SMTP, validates the recipient and allows five
// tests per admin and hour.
// AC: SPEC-0008 AC-10
func TestTestMail(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	send := func(body any) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/settings/mail/test", Cookie: cookie, Body: body})
	}
	to := map[string]string{"to": "admin@example.test"}

	if res := send(to); res.Status != http.StatusConflict || res.Code() != "mail_not_configured" {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	ca := smtpfake.NewCA(t)
	s := smtpfake.Start(t, smtpfake.Options{CA: ca, StartTLS: true, AuthMechanisms: []string{"LOGIN"}, Username: "relay", Password: relayPassword})
	p.App.MailDelivery.Transport.RootCAs = ca.Pool
	update(t, p, map[string]settings.Change{
		"mail.host": {Value: s.Host()}, "mail.port": {Value: json.Number(strconv.Itoa(int(s.Port())))}, "mail.encryption": {Value: mail.EncryptionStartTLS},
		"mail.username": {Value: "relay"}, "mail.password": {Value: relayPassword}, "mail.from_address": {Value: "panel@example.test"},
		"mail.allow_private_network": {Value: true},
	})
	for name, body := range map[string]any{
		"invalid address": map[string]string{"to": "not an address"},
		"display name":    map[string]string{"to": "Eve <eve@example.test>"},
		"unknown member":  map[string]string{"to": "admin@example.test", "cc": "x@example.test"},
		"missing":         map[string]string{},
	} {
		if res := send(body); res.Status != http.StatusUnprocessableEntity || res.Code() != "validation_failed" {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	res := send(to)
	var ok result
	res.JSON(t, &ok)
	if res.Status != http.StatusOK || !ok.OK || ok.ErrorType != nil || ok.Detail == "" {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	msgs := s.Messages()
	if len(msgs) != 1 || msgs[0].To[0] != "admin@example.test" || !msgs[0].TLS || msgs[0].Authenticated != "relay" || !strings.Contains(msgs[0].Data, "Halvo test mail") {
		t.Fatalf("%+v", msgs)
	}
	// A refusal echoing the password: 200, ok false, detail without it.
	bad := smtpfake.Start(t, smtpfake.Options{CA: ca, StartTLS: true, AuthMechanisms: []string{"PLAIN"}, Username: "relay", Password: "other", AuthReplyText: " for " + relayPassword})
	update(t, p, map[string]settings.Change{"mail.port": {Value: json.Number(strconv.Itoa(int(bad.Port())))}})
	res = send(to)
	var failed result
	res.JSON(t, &failed)
	if res.Status != http.StatusOK || failed.OK || failed.ErrorType == nil || *failed.ErrorType != mail.ErrorTypeSendFailed || !strings.HasPrefix(failed.Detail, "535") {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	if strings.Contains(string(res.Body), relayPassword) || strings.Contains(p.Logs.String(), relayPassword) {
		t.Fatal("password leaked:", string(res.Body))
	}
	// Five tests per admin and hour (two so far).
	for range mailhttp.TestMailLimit - 2 {
		if res := send(to); res.Status != http.StatusOK {
			t.Fatal(res.Status, string(res.Body))
		}
	}
	if res := send(to); res.Status != http.StatusTooManyRequests || res.Code() != "rate_limited" {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
	// Another admin has its own budget (no global key, S-09).
	other := p.CreateUser("root2", true)
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/settings/mail/test", Cookie: p.Login(other), Body: to})
	if res.Status != http.StatusOK {
		t.Fatal(res.Status, string(res.Body))
	}
	// A non-admin is refused before anything is read.
	user := p.CreateUser("user", false)
	res = p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/settings/mail/test", Cookie: p.Login(user), Body: to})
	if res.Status != http.StatusForbidden {
		t.Fatal(res.Status, string(res.Body))
	}
}

// SPEC-0013 D16 (TASK-0124, S-16): the test mail is in the caller's
// stored account language, which beats Accept-Language; without a stored
// choice the caller's Accept-Language decides, then app.default_locale.
func TestTestMailLanguage(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	s := smtpfake.Start(t, smtpfake.Options{})
	update(t, p, map[string]settings.Change{
		"mail.host": {Value: s.Host()}, "mail.port": {Value: json.Number(strconv.Itoa(int(s.Port())))}, "mail.encryption": {Value: mail.EncryptionNone},
		"mail.from_address": {Value: "panel@example.test"}, "mail.allow_private_network": {Value: true},
	})
	send := func(u paneltest.User, acceptLanguage string) string {
		t.Helper()
		before := len(s.Messages())
		req := paneltest.Request{Method: http.MethodPost, Path: "/api/application/settings/mail/test", Cookie: p.Login(u), Body: map[string]string{"to": "admin@example.test"}}
		if acceptLanguage != "" {
			req.Headers = map[string]string{"Accept-Language": acceptLanguage}
		}
		if res := p.Do(req); res.Status != http.StatusOK {
			t.Fatal(res.Status, string(res.Body))
		}
		msgs := s.Messages()
		if len(msgs) != before+1 {
			t.Fatalf("%d messages", len(msgs))
		}
		switch data := msgs[len(msgs)-1].Data; {
		case strings.Contains(data, "Halvo-Test-E-Mail"):
			return "de"
		case strings.Contains(data, "Halvo test mail"):
			return "en"
		default:
			t.Fatalf("unknown subject: %s", data)
		}
		return ""
	}
	a := p.CreateUser("lang-a", true)
	if got := send(a, "de"); got != "de" {
		t.Fatalf("no stored choice: Accept-Language must decide: %s", got)
	}
	if got := send(a, ""); got != "en" {
		t.Fatalf("no stored choice, no Accept-Language: the instance default en: %s", got)
	}
	update(t, p, map[string]settings.Change{"app.default_locale": {Value: "de"}})
	if got := send(a, ""); got != "de" {
		t.Fatalf("no stored choice: app.default_locale=de must decide: %s", got)
	}
	de := "de"
	sess, _, err := p.App.Auth.Authenticate(context.Background(), secret.New(p.Login(a)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.App.Auth.UpdateAccount(context.Background(), sess, auth.AccountUpdate{Language: &de}, auth.Client{IP: netip.MustParseAddr("192.0.2.1")}); err != nil {
		t.Fatal(err)
	}
	if got := send(a, "en-US"); got != "de" {
		t.Fatalf("the account language must win over Accept-Language: %s", got)
	}
}
