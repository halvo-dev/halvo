package problem_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

type wire struct {
	Code   apierrors.Code        `json:"code"`
	Status int                   `json:"status"`
	Errors *[]problem.FieldError `json:"errors"`
}

func write(t *testing.T, err error) (*httptest.ResponseRecorder, wire) {
	t.Helper()
	rec := httptest.NewRecorder()
	problem.Write(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x", nil), nil, err)
	var w wire
	if e := json.Unmarshal(rec.Body.Bytes(), &w); e != nil {
		t.Fatal(e, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "application/problem+json" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("headers", rec.Header())
	}
	return rec, w
}

// GA-07: the one panel writer decides which codes carry errors[]; the
// subuser and startup field pointers of a 403/409 (SPEC-0005 D16, D24,
// D27) need no bespoke writer.
func TestWriteFieldsPerCode(t *testing.T) {
	ptr := problem.Field("/permissions/0", apierrors.Forbidden)
	cases := []struct {
		name   string
		err    *problem.Error
		fields int
	}{
		{"validation", problem.Validation(problem.Field("/a", apierrors.ValidationFailed)), 1},
		{"cron", &problem.Error{Code: apierrors.CronInvalid, Fields: []problem.FieldError{problem.Field("/cron", apierrors.CronInvalid)}}, 1},
		{"forbidden", &problem.Error{Code: apierrors.Forbidden, Fields: []problem.FieldError{ptr}}, 1},
		{"conflict", &problem.Error{Code: apierrors.Conflict, Fields: []problem.FieldError{problem.Field("/external_id", apierrors.Conflict)}}, 1},
		{"setting invalid", &problem.Error{Code: apierrors.SettingInvalid, Fields: []problem.FieldError{problem.Field("/values/app.name", apierrors.SettingInvalid)}}, 1},
		{"integration not configured", &problem.Error{Code: apierrors.IntegrationNotConfigured, Fields: []problem.FieldError{problem.Field("/values/integrations.paste.url", apierrors.IntegrationNotConfigured)}}, 1},
		{"forbidden without fields", problem.New(apierrors.Forbidden, ""), 0},
		// Codes outside the field rule never leak errors[] (contract: Problem.errors).
		{"other code", &problem.Error{Code: apierrors.SettingLocked, Fields: []problem.FieldError{ptr}}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec, w := write(t, c.err)
			def, _ := apierrors.Describe(c.err.Code)
			if rec.Code != def.Status || w.Code != c.err.Code {
				t.Fatal(rec.Code, w.Code)
			}
			got := 0
			if w.Errors != nil {
				got = len(*w.Errors)
			}
			if got != c.fields {
				t.Fatal("fields", got, rec.Body.String())
			}
		})
	}
}

func TestWriteTruncatesFields(t *testing.T) {
	fields := make([]problem.FieldError, 150)
	for i := range fields {
		fields[i] = problem.Field("/f/"+strconv.Itoa(i), apierrors.Forbidden)
	}
	for _, code := range []apierrors.Code{apierrors.ValidationFailed, apierrors.Forbidden} {
		_, w := write(t, &problem.Error{Code: code, Fields: fields})
		if w.Errors == nil || len(*w.Errors) != 100 {
			t.Fatal(code, "not truncated to 100")
		}
	}
}

func TestWriteRetryAfterAndInternal(t *testing.T) {
	rec, _ := write(t, problem.RateLimited(1500*time.Millisecond))
	if rec.Header().Get("Retry-After") != "2" {
		t.Fatal(rec.Header())
	}
	rec, w := write(t, http.ErrHandlerTimeout)
	if rec.Code != http.StatusInternalServerError || w.Code != apierrors.Internal {
		t.Fatal(rec.Code, w.Code)
	}
}

func TestWriteFeatureUnavailableReason(t *testing.T) {
	p := problem.New(apierrors.FeatureUnavailable, "A NodeLink upgrade is required.")
	rec, _ := write(t, p)
	const existing = `{"type":"urn:halvo:problem:feature_unavailable","title":"Feature not available yet","status":503,"detail":"A NodeLink upgrade is required.","code":"feature_unavailable"}`
	if got := rec.Body.String(); got != existing+"\n" {
		t.Fatalf("changed existing problem body: %s", got)
	}
	p.Reason = "node_outdated"
	rec, _ = write(t, p)
	if got, want := rec.Body.String(), existing[:len(existing)-1]+`,"reason":"node_outdated"}`+"\n"; got != want {
		t.Fatalf("problem extension: %s", got)
	}
}
