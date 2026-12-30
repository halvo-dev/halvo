// Package logupload sends a panel log or a diagnostics bundle to the paste
// target of the operator, and holds the HTTP client of the integrations that
// post to an address an operator entered (SPEC-0010 D56 to D60).
//
// An admin first reads a preview: the redacted text, byte for byte what would
// leave. The upload names the SHA-256 of that preview, reads the text again and
// is refused when it differs. While integrations.paste.enabled is off nothing
// connects anywhere. The share URL goes to the admin once; it is never stored,
// logged or recorded.
package logupload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/admin/logs"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/logredact"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Limits of an upload (D57, D58).
const (
	MaxLines = logs.MaxPageLines
	MaxBytes = 1 << 20
	// UploadsPerHour is the limit per admin, log and diagnostics together.
	UploadsPerHour = 10
	limitClass     = "integrations.paste"
	maxShareURL    = 2048
	recordTimeout  = 5 * time.Second
)

// Bundles are the diagnostics bundles the panel holds (infra.Service).
type Bundles interface {
	// DiagnosticsText returns the latest bundle of the node; a problem with
	// not_found while the panel holds none.
	DiagnosticsText(ctx context.Context, nodeID string) (string, error)
}

// Deps are the dependencies of the Service.
type Deps struct {
	Pool     *pgxpool.Pool
	Clock    clock.Clock
	Logger   *slog.Logger
	Settings *settings.Service
	Recorder genactivity.Recorder
	// Logs is the log directory; nil answers logs_not_found for every day.
	Logs    *logs.Files
	Bundles Bundles
	// Redactor is the one of the panel's log, which knows the values of the
	// secret settings; nil uses the patterns alone.
	Redactor *logredact.Redactor
	Client   *Client
}

// Service previews and uploads.
type Service struct {
	Deps
	limit *ratelimit.Limiter
}

// New returns the service.
func New(d Deps) (*Service, error) {
	if d.Settings == nil || d.Recorder == nil || d.Bundles == nil || d.Client == nil {
		return nil, errors.New("logupload: missing dependency")
	}
	if d.Redactor == nil {
		d.Redactor = logredact.New()
	}
	limit, err := ratelimit.New(d.Pool, d.Clock, limitClass, UploadsPerHour, time.Hour)
	if err != nil {
		return nil, err
	}
	return &Service{Deps: d, limit: limit}, nil
}

// Text is what an upload sends.
type Text struct {
	Content string
	Lines   int
	SHA256  string
}

// Log returns the last lines of a day's panel log as an upload sends them.
func (s *Service) Log(ctx context.Context, day logs.Date, level logs.Level) (Text, error) {
	if s.Logs == nil {
		return Text{}, logs.ErrNotFound
	}
	lines, err := s.Logs.Tail(day, level, MaxLines)
	if err != nil {
		return Text{}, err
	}
	return s.redacted(ctx, lines)
}

// Diagnostics returns the latest bundle of a node as an upload sends it.
func (s *Service) Diagnostics(ctx context.Context, nodeID string) (Text, error) {
	content, err := s.Bundles.DiagnosticsText(ctx, nodeID)
	if err != nil {
		return Text{}, err
	}
	// A key goes over several lines, and the rest looks at one at a time.
	content = logredact.PrivateKeys(content)
	return s.redacted(ctx, strings.Split(strings.TrimSuffix(content, "\n"), "\n"))
}

// redacted redacts every line once more (S-13) and joins them. The files and
// the bundle are redacted already, but maybe before the panel knew a secret.
// Longer lines after that can exceed the bound; then the oldest ones go.
func (s *Service) redacted(ctx context.Context, lines []string) (Text, error) {
	// Reading a secret setting makes it known to the redactor.
	for _, k := range gensettings.All() {
		if d, _ := gensettings.Describe(k); d.Secret {
			if _, err := s.Settings.Secret(ctx, nil, k); err != nil {
				return Text{}, err
			}
		}
	}
	first, size := len(lines), 0
	for i := len(lines) - 1; i >= 0; i-- {
		// JSON, in which the preview travels, has no invalid UTF-8.
		lines[i] = s.Redactor.String(strings.ToValidUTF8(lines[i], string(utf8.RuneError)))
		if size += len(lines[i]) + 1; size > MaxBytes {
			break
		}
		first = i
	}
	t := Text{Lines: len(lines) - first}
	if t.Lines > 0 {
		t.Content = strings.Join(lines[first:], "\n") + "\n"
	}
	sum := sha256.Sum256([]byte(t.Content))
	t.SHA256 = hex.EncodeToString(sum[:])
	return t, nil
}

// Upload is a request to send a text.
type Upload struct {
	// SHA256 is the preview the admin saw.
	SHA256 string
	// Expires is how long the target keeps the text: 1h, 1d or 14d.
	Expires string
}

// UploadLog sends what Log returns and gives back the share URL.
func (s *Service) UploadLog(ctx context.Context, sub authz.Subject, day logs.Date, level logs.Level, u Upload) (string, error) {
	return s.upload(ctx, sub, u, func() (Text, error) { return s.Log(ctx, day, level) }, func(t Text, host string) (genactivity.Name, any, []genactivity.Subject) {
		return genactivity.AdminLogsUpload, genactivity.AdminLogsUploadProperties{Date: day.String(), Lines: int64(t.Lines), Bytes: int64(len(t.Content)),
			TargetHost: host, Expires: u.Expires}, nil
	})
}

// UploadDiagnostics sends what Diagnostics returns and gives back the share
// URL.
func (s *Service) UploadDiagnostics(ctx context.Context, sub authz.Subject, nodeID string, u Upload) (string, error) {
	return s.upload(ctx, sub, u, func() (Text, error) { return s.Diagnostics(ctx, nodeID) }, func(t Text, host string) (genactivity.Name, any, []genactivity.Subject) {
		return genactivity.AdminNodeDiagnosticsUpload, genactivity.AdminNodeDiagnosticsUploadProperties{NodeId: nodeID, Bytes: int64(len(t.Content)),
			TargetHost: host, Expires: u.Expires}, []genactivity.Subject{{Type: "node", ID: nodeID}}
	})
}

func (s *Service) upload(ctx context.Context, sub authz.Subject, u Upload, read func() (Text, error), event func(Text, string) (genactivity.Name, any, []genactivity.Subject)) (string, error) {
	target, err := s.target(ctx)
	if err != nil {
		return "", err
	}
	text, err := read()
	if err != nil {
		return "", err
	}
	if text.SHA256 != u.SHA256 {
		return "", problem.New(apierrors.PreviewStale, "The text has changed since the preview.")
	}
	ok, retry, err := s.limit.Allow(ctx, sub.UserID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", problem.RateLimited(retry)
	}
	if target.ContentType, target.Body, err = form(text.Content, u.Expires); err != nil {
		return "", err
	}
	// No transaction is open here (AGENTS.md §6).
	answer, sendErr := s.Client.Post(ctx, target.Request)
	if p, ok := errors.AsType[*problem.Error](sendErr); ok {
		return "", p // turned off since target read the settings
	}
	if answer.Sent {
		// Recorded whatever the target answered: the text may have left.
		name, props, subjects := event(text, target.host)
		if err := s.record(ctx, sub, name, props, subjects); err != nil {
			return "", err
		}
	}
	if sendErr == nil && answer.Status == http.StatusOK {
		if share, ok := shareURL(answer.Body); ok {
			return share, nil
		}
		sendErr = errors.New("logupload: the answer has no https url")
	}
	s.Logger.WarnContext(ctx, "Upload to the paste target failed", "status", answer.Status, "reason", Reason(sendErr))
	return "", Failed(answer.Status)
}

// Failed is the integration_failed problem of a target that answered with
// status, 0 for none.
func Failed(status int) error {
	if status == 0 {
		return problem.New(apierrors.IntegrationFailed, "The target did not answer.")
	}
	return problem.New(apierrors.IntegrationFailed, fmt.Sprintf("The target answered with status %d.", status))
}

// Reason is err without the address of the target, which url.Error names.
func Reason(err error) string {
	if err == nil {
		return "status"
	}
	if u, ok := errors.AsType[*url.Error](err); ok {
		err = u.Err
	}
	return err.Error()
}

type target struct {
	Request
	host string
}

// enabled returns integration_disabled while uploads are off.
func (s *Service) enabled(ctx context.Context) error {
	on, err := s.Settings.Bool(ctx, nil, gensettings.IntegrationsPasteEnabled)
	if err == nil && !on {
		err = problem.New(apierrors.IntegrationDisabled, "Uploads to a paste target are turned off.")
	}
	return err
}

// target reads the settings of the paste target.
func (s *Service) target(ctx context.Context) (target, error) {
	if err := s.enabled(ctx); err != nil {
		return target{}, err
	}
	t := target{Request: Request{Still: s.enabled}}
	var err error
	if t.URL, err = s.Settings.String(ctx, nil, gensettings.IntegrationsPasteUrl); err != nil {
		return target{}, err
	}
	u, err := url.Parse(t.URL)
	if err != nil || u.Hostname() == "" {
		return target{}, problem.New(apierrors.IntegrationNotConfigured, "The paste target has no address.")
	}
	t.host = u.Hostname()
	if t.AllowPrivate, err = s.Settings.Bool(ctx, nil, gensettings.IntegrationsPasteAllowPrivateNetwork); err != nil {
		return target{}, err
	}
	var token secret.Secret
	if token, err = s.Settings.Secret(ctx, nil, gensettings.IntegrationsPasteToken); err != nil {
		return target{}, err
	}
	t.Bearer = token
	return t, nil
}

// form is the paste protocol of D60: the fields c and e.
func form(content, expires string) (contentType string, body []byte, err error) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	if err := errors.Join(w.WriteField("c", content), w.WriteField("e", expires), w.Close()); err != nil {
		return "", nil, fmt.Errorf("logupload: form: %w", err)
	}
	return w.FormDataContentType(), b.Bytes(), nil
}

// shareURL reads the url of the target's answer, an https URL that is safe to
// show as text and as a link.
func shareURL(body []byte) (string, bool) {
	var answer struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(body, &answer) != nil || len(answer.URL) > maxShareURL || !strings.HasPrefix(answer.URL, "https://") ||
		strings.ContainsFunc(answer.URL, func(r rune) bool { return r == utf8.RuneError || !unicode.IsGraphic(r) || unicode.IsSpace(r) }) {
		return "", false
	}
	u, err := url.Parse(answer.URL)
	return answer.URL, err == nil && u.Hostname() != "" && u.User == nil
}

// record records an upload also when the admin has gone away meanwhile.
func (s *Service) record(ctx context.Context, sub authz.Subject, name genactivity.Name, properties any, subjects []genactivity.Subject) error {
	props, err := activity.Properties(properties)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return s.Recorder.Record(ctx, tx, activity.With(activity.Origin(ctx, sub), name, props, subjects...))
	})
}
