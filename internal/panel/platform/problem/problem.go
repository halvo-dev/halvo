// Package problem writes RFC 9457 problem responses with codes from
// contracts/errors.yaml only (AGENTS.md §6 "Errors to the outside only with
// codes from contracts/errors.yaml").
package problem

import (
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
)

// FieldError is one entry of errors[] (422).
type FieldError struct {
	Pointer string         `json:"pointer"`
	Code    apierrors.Code `json:"code"`
}

// Error is an error with a public problem code. Detail is public text; the
// cause is only logged.
type Error struct {
	Code   apierrors.Code
	Detail string
	// Reason is the optional RFC 9457 extension specified by the operation.
	Reason     string
	Fields     []FieldError
	RetryAfter time.Duration
	// Conflicts is the conflicts extension member (SPEC-0005 § Behavior 1.4:
	// the IDs that made an all-or-nothing request fail), at most 20.
	Conflicts []string
	// DeployRejections is the deploy_rejections extension member of
	// no_deployable_node (SPEC-0014 D21, D65): why each node in the
	// caller's scope that carries every tag is no candidate; always sent
	// with that code, also empty.
	DeployRejections []DeployRejection
	cause            error
}

// DeployRejection is one DeployRejection (SPEC-0014 D21).
type DeployRejection struct {
	NodeID string         `json:"node_id"`
	Reason apierrors.Code `json:"reason"`
}

func (e *Error) Error() string {
	if e.cause != nil {
		return string(e.Code) + ": " + e.cause.Error()
	}
	return string(e.Code)
}

func (e *Error) Unwrap() error { return e.cause }

// New returns a problem with code and an optional public detail.
func New(code apierrors.Code, detail string) *Error { return &Error{Code: code, Detail: detail} }

// Wrap returns a problem with code whose cause is logged but never sent.
func Wrap(code apierrors.Code, cause error) *Error { return &Error{Code: code, cause: cause} }

// Validation returns a validation_failed problem with field errors.
func Validation(fields ...FieldError) *Error {
	return &Error{Code: apierrors.ValidationFailed, Fields: fields}
}

// Field returns one field error.
func Field(pointer string, code apierrors.Code) FieldError {
	return FieldError{Pointer: pointer, Code: code}
}

// RateLimited returns a rate_limited problem with Retry-After.
func RateLimited(after time.Duration) *Error {
	return &Error{Code: apierrors.RateLimited, RetryAfter: after}
}

// CodeOf returns the public code of err (internal for unknown errors).
func CodeOf(err error) apierrors.Code {
	var p *Error
	if errors.As(err, &p) {
		return p.Code
	}
	return apierrors.Internal
}

type body struct {
	Type   string         `json:"type"`
	Title  string         `json:"title"`
	Status int            `json:"status"`
	Detail string         `json:"detail,omitempty"`
	Code   apierrors.Code `json:"code"`
	Reason string         `json:"reason,omitempty"`
	Errors []FieldError   `json:"errors,omitempty"`
	// Conflicts is an RFC 9457 extension member (SPEC-0005 § Behavior 1.4).
	Conflicts []string `json:"conflicts,omitempty"`
	// DeployRejections is an RFC 9457 extension member (SPEC-0014 D21).
	DeployRejections *[]DeployRejection `json:"deploy_rejections,omitempty"`
}

// maxFields bounds errors[] (contract Problem.errors maxItems).
const maxFields = 100

// fieldCodes are the codes whose problems carry errors[]: validation_failed
// and cron_invalid (422), plus the field pointers of a 403 or 409 (the
// subuser granting rule, SPEC-0005 D16: /permissions/<i>; a client startup
// change of a read or hidden variable, D27: /variables/<NAME>; a taken
// external ID, D24: /external_id; a node setting the node keeps at its local
// value or a listener port in use, SPEC-0017 D9: /<field>) and of a refused
// settings update (SPEC-0008 D20: /values/<key>), also for an integration that is
// on without an address (SPEC-0010 D56). An entry has the pointer and
// the code, never the refused value. This is the one place that decides it
// (GA-07); a contract-driven rule from contracts/errors.yaml needs a
// contract task.
var fieldCodes = map[apierrors.Code]bool{
	apierrors.ValidationFailed:         true,
	apierrors.CronInvalid:              true,
	apierrors.Forbidden:                true,
	apierrors.Conflict:                 true,
	apierrors.RemoteSettingsDisabled:   true,
	apierrors.DaemonPortInUse:          true,
	apierrors.SettingInvalid:           true,
	apierrors.IntegrationNotConfigured: true,
}

// Write answers with the problem for err. Errors that are not *Error become
// internal; their text is logged, never sent. Request bodies are never
// logged (S-13).
func Write(w http.ResponseWriter, r *http.Request, logger *slog.Logger, err error) {
	var p *Error
	if !errors.As(err, &p) {
		p = &Error{Code: apierrors.Internal, cause: err}
	}
	def, ok := apierrors.Describe(p.Code)
	if !ok {
		p = &Error{Code: apierrors.Internal, cause: err}
		def, _ = apierrors.Describe(apierrors.Internal)
	}
	if logger != nil && (p.Code == apierrors.Internal || p.cause != nil) {
		logger.LogAttrs(r.Context(), levelFor(p.Code), "request failed",
			slog.String("method", r.Method), slog.String("path", r.URL.Path),
			slog.String("code", string(p.Code)), slog.String("error", errText(err)))
	}
	b := body{Type: def.Type, Title: def.Title, Status: def.Status, Code: p.Code, Detail: p.Detail, Reason: p.Reason, Conflicts: p.Conflicts}
	if p.Code == apierrors.NoDeployableNode {
		rej := append([]DeployRejection{}, p.DeployRejections...)
		b.DeployRejections = &rej
	}
	if fieldCodes[p.Code] && len(p.Fields) > 0 {
		b.Errors = p.Fields
		if len(b.Errors) > maxFields {
			b.Errors = b.Errors[:maxFields]
		}
	}
	h := w.Header()
	h.Set("Content-Type", "application/problem+json")
	h.Set("Cache-Control", "no-store")
	if p.RetryAfter > 0 {
		h.Set("Retry-After", strconv.Itoa(RetryAfterSeconds(p.RetryAfter)))
	}
	w.WriteHeader(def.Status)
	_ = json.NewEncoder(w).Encode(b)
}

// RetryAfterSeconds rounds d up to whole seconds (at least 1).
func RetryAfterSeconds(d time.Duration) int {
	s := math.Ceil(d.Seconds())
	if s < 1 {
		return 1
	}
	if s > math.MaxInt32 {
		return math.MaxInt32
	}
	return int(s)
}

func levelFor(code apierrors.Code) slog.Level {
	if code == apierrors.Internal {
		return slog.LevelError
	}
	return slog.LevelInfo
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// TypeURI returns the problem type URI of a code ("" for an unknown code).
func TypeURI(code string) string {
	def, ok := apierrors.Describe(apierrors.Code(code))
	if !ok {
		return ""
	}
	return def.Type
}
