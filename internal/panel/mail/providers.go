package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	netmail "net/mail"
	"regexp"
	"strings"

	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

const (
	mailgunUS       = "https://api.mailgun.net"
	mailgunEU       = "https://api.eu.mailgun.net"
	postmarkAPI     = "https://api.postmarkapp.com"
	mandrillAPI     = "https://mandrillapp.com"
	maxProviderBody = 16 << 10
)

// Mailgun uses the sending domain as a single path segment on its API host.
var domainLabel = regexp.MustCompile(`(?i)^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func mailgunOrigin(cfg Config) (string, error) {
	if len(cfg.mailgunDomain) > 253 {
		return "", failure(StageConnect, "The Mailgun sending domain is invalid.")
	}
	for label := range strings.SplitSeq(cfg.mailgunDomain, ".") {
		if !domainLabel.MatchString(label) {
			return "", failure(StageConnect, "The Mailgun sending domain is invalid.")
		}
	}
	switch cfg.mailgunRegion {
	case "", "us":
		return mailgunUS, nil
	case "eu":
		return mailgunEU, nil
	default:
		return "", failure(StageConnect, "The Mailgun region is invalid.")
	}
}

func mailgunRequest(ctx context.Context, cfg Config, origin string, from netmail.Address, to string, msg Rendered) (*http.Request, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for _, field := range []struct{ name, value string }{
		{"from", from.String()}, {"to", to}, {"subject", msg.Subject}, {"text", msg.Text}, {"html", msg.HTML},
		{"o:tracking", "no"}, {"o:tracking-clicks", "no"}, {"o:tracking-opens", "no"},
	} {
		if err := form.WriteField(field.name, field.value); err != nil {
			return nil, err
		}
	}
	if err := form.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/v3/"+cfg.mailgunDomain+"/messages", &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.SetBasicAuth("api", cfg.providerKey.Reveal())
	return req, nil
}

func postmarkRequest(ctx context.Context, cfg Config, from netmail.Address, to string, msg Rendered) (*http.Request, error) {
	payload := struct {
		From, To, Subject, TextBody, HtmlBody string
		TrackOpens                            bool
		TrackLinks                            string
	}{
		From: from.String(), To: to, Subject: msg.Subject, TextBody: msg.Text, HtmlBody: msg.HTML,
		TrackLinks: "None",
	}
	req, err := jsonRequest(ctx, postmarkAPI+"/email", payload)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Postmark-Server-Token", cfg.providerKey.Reveal())
	return req, nil
}

type mandrillRecipient struct {
	Email string `json:"email"`
	Type  string `json:"type"`
}

type mandrillMessage struct {
	FromEmail       string              `json:"from_email"`
	FromName        string              `json:"from_name"`
	To              []mandrillRecipient `json:"to"`
	Subject         string              `json:"subject"`
	Text            string              `json:"text"`
	HTML            string              `json:"html"`
	TrackOpens      bool                `json:"track_opens"`
	TrackClicks     bool                `json:"track_clicks"`
	Merge           bool                `json:"merge"`
	ViewContentLink bool                `json:"view_content_link"`
}

func mandrillRequest(ctx context.Context, cfg Config, from netmail.Address, to string, msg Rendered) (*http.Request, error) {
	payload := struct {
		Key     string          `json:"key"`
		Message mandrillMessage `json:"message"`
	}{
		Key: cfg.providerKey.Reveal(),
		Message: mandrillMessage{
			FromEmail: from.Address, FromName: from.Name, To: []mandrillRecipient{{Email: to, Type: "to"}},
			Subject: msg.Subject, Text: msg.Text, HTML: msg.HTML,
		},
	}
	return jsonRequest(ctx, mandrillAPI+"/api/1.4/messages/send", payload)
}

func jsonRequest(ctx context.Context, endpoint string, payload any) (*http.Request, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}

func (d *Delivery) sendProvider(ctx context.Context, cfg Config, from netmail.Address, to string, msg Rendered) error {
	var req *http.Request
	var err error
	switch cfg.transport {
	case transportMailgun:
		origin, originErr := mailgunOrigin(cfg)
		if originErr != nil {
			return originErr
		}
		req, err = mailgunRequest(ctx, cfg, origin, from, to, msg)
	case transportPostmark:
		if !validHeader(cfg.providerKey.Reveal()) {
			return failure(StageAuth, "The Postmark token is invalid.")
		}
		req, err = postmarkRequest(ctx, cfg, from, to, msg)
	case transportMandrill:
		req, err = mandrillRequest(ctx, cfg, from, to, msg)
	default:
		return failure(StageConnect, "Unsupported mail provider.")
	}
	if err != nil {
		return failure(StageConnect, "The mail provider request could not be built.")
	}
	req.Header.Set("Accept", "application/json")
	do := d.providerDo
	if do == nil {
		client, err := safehttp.NewPublic(safehttp.PublicConfig{})
		if err != nil {
			return failure(StageConnect, "The mail provider client could not be configured.")
		}
		defer client.CloseIdleConnections()
		do = client.Unary().Do
	}
	res, err := do(req)
	if err != nil {
		// Network errors can include the request URL or upstream text.
		return &SendError{Stage: StageConnect, Retry: true, Detail: "The mail provider could not be reached."}
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		code := res.StatusCode
		auth := code == http.StatusUnauthorized || code == http.StatusForbidden
		return &SendError{Stage: StageData, Session: auth, Code: code,
			Retry:  auth || code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= 500,
			Detail: fmt.Sprintf("The mail provider returned HTTP %d.", code)}
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxProviderBody+1))
	if err != nil || strictjson.Check(body, strictjson.Limits{MaxBytes: maxProviderBody, MaxDepth: 8}) != nil {
		return invalidProviderResponse()
	}
	return providerResult(cfg.transport, body)
}

func invalidProviderResponse() *SendError {
	return &SendError{Stage: StageData, Detail: "The mail provider returned an invalid response."}
}

func providerResult(transport string, body []byte) error {
	// Provider status fields are interpreted locally. No response text
	// or identifier leaves this function (S-13).
	rejected := &SendError{Stage: StageData, Detail: "The mail provider rejected the message."}
	switch transport {
	case transportMailgun:
		var result struct{ ID string }
		if json.Unmarshal(body, &result) == nil && result.ID != "" {
			return nil
		}
	case transportPostmark:
		var result struct {
			ErrorCode *int
			MessageID string
		}
		if json.Unmarshal(body, &result) == nil && result.ErrorCode != nil {
			if *result.ErrorCode != 0 {
				return rejected
			}
			if result.MessageID != "" {
				return nil
			}
		}
	case transportMandrill:
		var result []struct{ Status string }
		if json.Unmarshal(body, &result) == nil && len(result) == 1 {
			switch result[0].Status {
			case "sent", "queued", "scheduled":
				return nil
			case "rejected", "invalid":
				return rejected
			}
		}
	}
	return invalidProviderResponse()
}
