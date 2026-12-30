package core

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Failure is a native error with what the compatible API knows besides: the
// condition that chooses the row of the error table, the values of its text,
// and the fields of a validation error (D23). There is no compatible error
// without a native code behind it.
type Failure struct {
	Err       error
	Condition compat.Condition
	Values    compat.ErrorValues
	Fields    []Invalid
}

// Invalid is one entry of a validation error: a field of the request, the
// upstream name of the rule it breaks, and the upstream text.
type Invalid struct{ Field, Rule, Detail string }

func (f *Failure) Error() string { return f.Err.Error() }

func (f *Failure) Unwrap() error { return f.Err }

// Fail returns the native error err with a condition of the error table.
func Fail(err error, condition compat.Condition, values compat.ErrorValues) error {
	return &Failure{Err: err, Condition: condition, Values: values}
}

// fail is Fail for a native code.
func fail(code apierrors.Code, condition compat.Condition, values compat.ErrorValues) error {
	return Fail(problem.New(code, ""), condition, values)
}

// Refuse returns a validation error for fields of the request.
func Refuse(fields ...Invalid) error {
	return &Failure{Err: problem.New(apierrors.ValidationFailed, ""), Fields: fields}
}

// RefuseField returns err, a refusal of a native service, as a validation
// error of field: names gives the field of the request for the JSON pointer
// that the native error has.
func RefuseField(err error, names map[string]string) error {
	var p *problem.Error
	if !errors.As(err, &p) || len(p.Fields) == 0 {
		return err
	}
	fields := make([]Invalid, 0, len(p.Fields))
	for _, f := range p.Fields {
		name, ok := names[f.Pointer]
		if !ok {
			name = strings.ReplaceAll(strings.TrimPrefix(f.Pointer, "/"), "/", ".")
		}
		fields = append(fields, Invalid{Field: name, Rule: string(f.Code), Detail: "The " + attribute(name) + " is invalid."})
	}
	return &Failure{Err: err, Fields: fields}
}

// NotImplemented is the answer of a mapped route whose handler is not there
// yet, and of a route that Halvo does not offer (501).
func NotImplemented() error { return problem.New(apierrors.NotImplemented, "") }

// maxFields bounds the entries of one validation error, as natively.
const maxFields = 100

// failureAnswer turns err into the answer of dialect d on a route.
func failureAnswer(d compat.Dialect, routeID string, err error) (status int, body compat.ErrorList, fault error) {
	var failure Failure
	if f := (*Failure)(nil); errors.As(err, &f) {
		failure = *f
	}
	code := problem.CodeOf(err)
	if _, ok := apierrors.Describe(code); !ok {
		code = apierrors.Internal
	}
	var refusal *datapath.Refusal
	if code == apierrors.NotFound && failure.Condition == "" && errors.As(err, &refusal) {
		failure.Condition = compat.ConditionDaemonNotFound // a file, not a resource of the API
	}
	var native *problem.Error
	if failure.Condition == "" && errors.As(err, &native) && native.Reason == "node_outdated" {
		failure.Condition = compat.ConditionNodeOutdated
	}
	answer, fault := compat.AnswerTo(d, code, failure.Condition, routeID, failure.Values)
	if fault != nil {
		return 0, compat.ErrorList{}, fault
	}
	entry := compat.Error{
		Code: answer.Code, Status: strconv.Itoa(answer.Status), Detail: answer.Detail,
		Meta: compat.ErrorMeta{HalvoCode: string(code)},
	}
	if answer.Status != http.StatusUnprocessableEntity {
		return answer.Status, compat.ErrorList{Errors: []compat.Error{entry}}, nil
	}
	fields := failure.Fields
	if len(fields) == 0 {
		var invalid *Failure
		if errors.As(RefuseField(err, nil), &invalid) {
			fields = invalid.Fields
		}
	}
	if len(fields) == 0 {
		// A refusal without a field has the title of the code, the field of
		// the error table, and the code as the rule.
		fields = []Invalid{{Field: compat.ErrorField(code), Rule: string(code), Detail: answer.Detail}}
	}
	for _, f := range fields[:min(len(fields), maxFields)] {
		one := entry
		one.Detail = f.Detail
		if f.Field != "" {
			one.Meta.SourceField = &f.Field
		}
		one.Meta.Rule = &f.Rule
		body.Errors = append(body.Errors, one)
	}
	return answer.Status, body, nil
}

// writeFailure answers with err and returns the status. The cause of an internal error is logged and
// never sent; a request body, a query and a key are never logged (S-13).
func (a *API) writeFailure(ctx context.Context, w http.ResponseWriter, call *Call, err error) int {
	d, routeID := call.Dialect, ""
	if call.Route != nil {
		routeID = call.Route.ID
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		err = problem.New(apierrors.MessageTooLarge, "")
	}
	if problem.CodeOf(err) == apierrors.Internal {
		a.cfg.Logger.LogAttrs(ctx, slog.LevelError, "compat request failed", slog.String("route", routeID), slog.String("error", err.Error()))
	}
	status, body, fault := failureAnswer(d, routeID, err)
	raw, encodeErr := []byte(nil), fault
	if fault == nil {
		raw, encodeErr = compat.Encode(d, body)
	}
	if encodeErr != nil {
		a.cfg.Logger.LogAttrs(ctx, slog.LevelError, "compat error answer failed", slog.String("route", routeID), slog.String("error", encodeErr.Error()))
		http.Error(w, "", http.StatusInternalServerError)
		return http.StatusInternalServerError
	}
	var p *problem.Error
	if errors.As(err, &p) && p.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(problem.RetryAfterSeconds(p.RetryAfter)))
	}
	write(w, status, raw)
	return status
}

func write(w http.ResponseWriter, status int, body []byte) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body) //nolint:gosec // G705: JSON under its own Content-Type with nosniff, never a page
}

// attribute is a field as the upstream texts name it.
func attribute(field string) string { return strings.ReplaceAll(field, "_", " ") }

// ServeUpdating answers Updating outside of /api/, where a person may read it.
func ServeUpdating(w http.ResponseWriter) {
	w.Header().Set("Retry-After", strconv.Itoa(problem.RetryAfterSeconds(maintenanceRetryAfter)))
	http.Error(w, "The panel is being updated; try again shortly.", http.StatusServiceUnavailable)
}
