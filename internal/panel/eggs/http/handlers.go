// Package http holds the eggs module's REST handlers (SPEC-0002 § Contract
// delta): egg CRUD, import, preview and confirm, refresh. They replace the
// contract stubs of TASK-0016 (D31, AC-15). Every operation's permission is
// checked by the service (S-01). Request bodies (egg sources) are never
// logged (S-13).
package http

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Handlers implements the egg operations of the generated ServerInterface.
type Handlers struct {
	svc    *eggs.Service
	logger *slog.Logger
}

// New returns the egg handlers.
func New(svc *eggs.Service, logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{svc: svc, logger: logger}
}

// allow checks the operation's permission before the body is read (S-01).
func (h *Handlers) allow(w http.ResponseWriter, r *http.Request, p permissions.Permission) bool {
	if err := h.svc.Authorize(r.Context(), authz.SubjectFrom(r.Context()), p); err != nil {
		problem.Write(w, r, h.logger, err)
		return false
	}
	return true
}

// RecordJSON is an EggRecord; the definition is sent in its canonical form
// (schema key order).
type RecordJSON struct {
	ID          string             `json:"id"`
	Version     int64              `json:"version"`
	Definition  json.RawMessage    `json:"definition"`
	Source      *openapi.EggSource `json:"source"`
	ServerCount int64              `json:"server_count"`
	CreatedAt   time.Time          `json:"created_at"`
	UpdatedAt   time.Time          `json:"updated_at"`
	// SPEC-0014 D35 (TASK-0136).
	ImportWarnings []openapi.EggImportWarning `json:"import_warnings"`
	// TASK-0571: always sent, also as null.
	IconUpdatedAt *time.Time `json:"icon_updated_at"`
	// TASK-0570: the marker is absent until a check had a result.
	UpdateAvailable *bool      `json:"update_available,omitempty"`
	UpdateCheckedAt *time.Time `json:"update_checked_at"`
}

func canonical(d format.Definition) json.RawMessage {
	b, err := format.Canonical(d)
	if err != nil {
		return json.RawMessage("null")
	}
	return b
}

// Record renders a stored egg.
func Record(e eggs.Egg) RecordJSON {
	out := RecordJSON{ID: e.ID, Version: e.Version, Definition: canonical(e.Definition), ServerCount: e.ServerCount,
		CreatedAt: e.CreatedAt.UTC(), UpdatedAt: e.UpdatedAt.UTC(), ImportWarnings: []openapi.EggImportWarning{}, IconUpdatedAt: e.IconUpdatedAt,
		UpdateAvailable: e.UpdateAvailable, UpdateCheckedAt: e.UpdateCheckedAt}
	for _, w := range e.ImportWarnings {
		out.ImportWarnings = append(out.ImportWarnings, openapi.EggImportWarning(w))
	}
	if s := e.Source; s != nil {
		out.Source = &openapi.EggSource{Format: openapi.EggSourceFormat(s.Format), SourceUuid: s.SourceUUID,
			UpdateUrl: s.UpdateURL, Sha256: s.SHA256, ImportedAt: s.ImportedAt.UTC()}
	}
	return out
}

// PreviewJSON is an EggImportPreview.
type PreviewJSON struct {
	ID              string                   `json:"id"`
	Format          string                   `json:"format"`
	Encoding        string                   `json:"encoding"`
	SHA256          string                   `json:"sha256"`
	SourceUUID      *string                  `json:"source_uuid"`
	UpdateURL       *string                  `json:"update_url"`
	Definition      json.RawMessage          `json:"definition"`
	Issues          []openapi.EggImportIssue `json:"issues"`
	IssuesTruncated bool                     `json:"issues_truncated"`
	ErrorCount      int                      `json:"error_count"`
	WarningCount    int                      `json:"warning_count"`
	Match           *openapi.EggImportMatch  `json:"match"`
	ExpiresAt       time.Time                `json:"expires_at"`
}

// PreviewOf renders a preview; it never contains the raw source (D6).
func PreviewOf(p eggs.Preview) PreviewJSON {
	out := PreviewJSON{ID: p.ID, Format: p.Format, Encoding: p.Encoding, SHA256: p.SHA256, SourceUUID: p.SourceUUID,
		UpdateURL: p.UpdateURL, Definition: json.RawMessage("null"), Issues: []openapi.EggImportIssue{},
		IssuesTruncated: p.Truncated, ErrorCount: p.ErrorCount, WarningCount: p.WarningCount, ExpiresAt: p.ExpiresAt.UTC()}
	if p.Definition != nil {
		out.Definition = canonical(*p.Definition)
	}
	for _, i := range p.Issues {
		out.Issues = append(out.Issues, openapi.EggImportIssue{Severity: openapi.EggImportIssueSeverity(i.Severity),
			Code: openapi.EggImportIssueCode(i.Code), SourcePointer: i.SourcePointer, TargetPointer: i.TargetPointer, Detail: i.Detail})
	}
	if p.Match != nil {
		out.Match = &openapi.EggImportMatch{EggId: p.Match.EggID, Version: int(p.Match.Version)}
	}
	return out
}

// SummaryListJSON is an EggSummaryList.
type SummaryListJSON struct {
	Data       []openapi.EggSummary `json:"data"`
	NextCursor *string              `json:"next_cursor"`
}

// ListEggs implements GET /api/application/eggs.
func (h *Handlers) ListEggs(w http.ResponseWriter, r *http.Request, params openapi.ListEggsParams) {
	if !h.allow(w, r, permissions.AdminEggsRead) {
		return
	}
	after, limit, err := page.Params(params.Limit, params.Cursor, ids.Egg)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	list, more, err := h.svc.List(r.Context(), authz.SubjectFrom(r.Context()), after, limit)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := SummaryListJSON{Data: []openapi.EggSummary{}}
	for _, s := range list {
		e := openapi.EggSummary{Id: s.ID, Version: int(s.Version), Name: s.Name, Tags: s.Tags, ImageCount: int(s.ImageCount),
			ServerCount: int(s.ServerCount), UpdatedAt: s.UpdatedAt.UTC(), IconUpdatedAt: s.IconUpdatedAt, UpdateAvailable: s.UpdateAvailable}
		if s.SourceFormat != nil {
			f := openapi.EggSourceFormat(*s.SourceFormat)
			e.SourceFormat = &f
		}
		if s.StartupMode != nil {
			m := openapi.EggStartupMode(*s.StartupMode)
			e.StartupMode = &m
		}
		out.Data = append(out.Data, e)
	}
	if more && len(list) > 0 {
		out.NextCursor = page.Cursor(list[len(list)-1].ID)
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// definition decodes the definition member strictly (pointers below
// /definition).
func definition(f *jsonbody.Fields, obj jsonbody.Object) (format.Definition, []problem.FieldError) {
	v, ok := obj["definition"]
	if !ok {
		f.Add("/definition", apierrors.ValidationFailed)
		return format.Definition{}, nil
	}
	return format.Decode("/definition", v)
}

func fail(f *jsonbody.Fields, errs []problem.FieldError) error {
	all := f.Err()
	if all == nil && len(errs) == 0 {
		return nil
	}
	var fields []problem.FieldError
	if p, ok := errors.AsType[*problem.Error](all); ok {
		fields = append(fields, p.Fields...)
	}
	return problem.Validation(append(fields, errs...)...)
}

// CreateEgg implements POST /api/application/eggs.
func (h *Handlers) CreateEgg(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, permissions.AdminEggsManage) {
		return
	}
	obj, err := jsonbody.ReadUpTo(r, format.MaxValues)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "definition")
	def, derrs := definition(&f, obj)
	if err := fail(&f, derrs); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	e, err := h.svc.Create(r.Context(), authz.SubjectFrom(r.Context()), def)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusCreated, Record(e))
}

// GetEgg implements GET /api/application/eggs/{egg_id}.
func (h *Handlers) GetEgg(w http.ResponseWriter, r *http.Request, eggID openapi.EggID) {
	e, err := h.svc.Get(r.Context(), authz.SubjectFrom(r.Context()), eggID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, Record(e))
}

// UpdateEgg implements PUT /api/application/eggs/{egg_id}.
func (h *Handlers) UpdateEgg(w http.ResponseWriter, r *http.Request, eggID openapi.EggID) {
	if !h.allow(w, r, permissions.AdminEggsManage) {
		return
	}
	obj, err := jsonbody.ReadUpTo(r, format.MaxValues)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "expected_version", "definition")
	version, _ := f.Int("", obj, "expected_version", 1, format.MaxSafeInteger)
	def, derrs := definition(&f, obj)
	if err := fail(&f, derrs); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	e, err := h.svc.Update(r.Context(), authz.SubjectFrom(r.Context()), eggID, version, def)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, Record(e))
}

// DeleteEgg implements DELETE /api/application/eggs/{egg_id}.
func (h *Handlers) DeleteEgg(w http.ResponseWriter, r *http.Request, eggID openapi.EggID) {
	if err := h.svc.Delete(r.Context(), authz.SubjectFrom(r.Context()), eggID); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// RefreshEgg implements POST /api/application/eggs/{egg_id}/refresh.
func (h *Handlers) RefreshEgg(w http.ResponseWriter, r *http.Request, eggID openapi.EggID) {
	p, err := h.svc.Refresh(r.Context(), authz.SubjectFrom(r.Context()), eggID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusCreated, PreviewOf(p))
}

// ApplyEggUpdates implements POST /api/application/egg-updates (TASK-0570).
func (h *Handlers) ApplyEggUpdates(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, permissions.AdminEggsManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	eggIDs, err := parseEggIDs(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	results, err := h.svc.UpdateFromSources(r.Context(), authz.SubjectFrom(r.Context()), eggIDs)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.EggBulkUpdateResult{Results: make([]openapi.EggBulkUpdateItem, 0, len(results))}
	for _, u := range results {
		item := openapi.EggBulkUpdateItem{EggId: u.EggID, Outcome: openapi.EggBulkUpdateOutcome(u.Outcome)}
		if u.Version != nil {
			v := int(*u.Version)
			item.Version = &v
		}
		if u.ErrorCode != nil {
			c := string(*u.ErrorCode)
			item.ErrorCode = &c
		}
		out.Results = append(out.Results, item)
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// parseEggIDs reads an EggBulkUpdateRequest: 1 to 50 unique egg IDs.
func parseEggIDs(obj jsonbody.Object) ([]string, error) {
	var f jsonbody.Fields
	f.Only("", obj, "egg_ids")
	arr, ok := obj["egg_ids"].([]any)
	if !ok || len(arr) < 1 || len(arr) > eggs.MaxBulkUpdates {
		f.Add("/egg_ids", apierrors.ValidationFailed)
		return nil, f.Err()
	}
	out := make([]string, 0, len(arr))
	for i, v := range arr {
		id, _ := v.(string)
		if !ids.Valid(ids.Egg, id) || slices.Contains(out, id) {
			f.Add("/egg_ids/"+strconv.Itoa(i), apierrors.ValidationFailed)
		}
		out = append(out, id)
	}
	return out, f.Err()
}

// ParseImport reads an EggImportRequest: exactly one of content and url is
// non-null and it matches source_kind (otherwise 422).
func ParseImport(obj jsonbody.Object) (eggs.ImportInput, error) {
	var in eggs.ImportInput
	var f jsonbody.Fields
	f.Only("", obj, "source_kind", "content", "url", "parent_egg_id")
	kind, ok := f.String("", obj, "source_kind", true)
	if ok && kind != "content" && kind != "url" {
		f.Add("/source_kind", apierrors.ValidationFailed)
	}
	read := func(name string) (string, bool) {
		v, present := obj[name]
		if !present {
			f.Add("/"+name, apierrors.ValidationFailed)
			return "", false
		}
		if v == nil {
			return "", false
		}
		s, isString := v.(string)
		if !isString {
			f.Add("/"+name, apierrors.ValidationFailed)
			return "", false
		}
		return s, true
	}
	content, hasContent := read("content")
	u, hasURL := read("url")
	switch {
	case kind == "content" && (!hasContent || hasURL):
		f.Add("/content", apierrors.ValidationFailed)
	case kind == "url" && (!hasURL || hasContent):
		f.Add("/url", apierrors.ValidationFailed)
	case kind == "content" && (len(content) < 1 || len(content) > eggs.MaxContentBytes):
		f.Add("/content", apierrors.ValidationFailed)
	case kind == "url" && (u == "" || len(u) > eggs.MaxURLBytes):
		f.Add("/url", apierrors.ValidationFailed)
	}
	if kind == "url" {
		in.URL = u
	} else {
		in.Content = []byte(content)
	}
	if obj["parent_egg_id"] != nil { // optional and nullable
		if id, ok := f.String("", obj, "parent_egg_id", true); ok {
			if !ids.Valid(ids.Egg, id) {
				f.Add("/parent_egg_id", apierrors.ValidationFailed)
			}
			in.ParentEggID = id
		}
	}
	return in, f.Err()
}

// CreateEggImport implements POST /api/application/egg-imports.
func (h *Handlers) CreateEggImport(w http.ResponseWriter, r *http.Request) {
	if !h.allow(w, r, permissions.AdminEggsManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseImport(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	p, err := h.svc.Import(r.Context(), authz.SubjectFrom(r.Context()), in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusCreated, PreviewOf(p))
}

// GetEggImport implements GET /api/application/egg-imports/{import_id}.
func (h *Handlers) GetEggImport(w http.ResponseWriter, r *http.Request, importID openapi.EggImportID) {
	p, err := h.svc.GetImport(r.Context(), authz.SubjectFrom(r.Context()), importID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, PreviewOf(p))
}

// ParseConfirm reads an EggImportConfirmRequest strictly.
func ParseConfirm(obj jsonbody.Object) (eggs.ConfirmInput, error) {
	var in eggs.ConfirmInput
	var f jsonbody.Fields
	f.Only("", obj, "target_egg_id", "expected_version", "definition")
	for _, name := range []string{"target_egg_id", "expected_version", "definition"} {
		if _, ok := obj[name]; !ok {
			f.Add("/"+name, apierrors.ValidationFailed)
		}
	}
	if v := obj["target_egg_id"]; v != nil {
		if id, ok := f.String("", obj, "target_egg_id", true); ok {
			if !ids.Valid(ids.Egg, id) {
				f.Add("/target_egg_id", apierrors.ValidationFailed)
			}
			in.TargetEggID = &id
		}
	}
	if v := obj["expected_version"]; v != nil {
		if n, ok := f.Int("", obj, "expected_version", 1, format.MaxSafeInteger); ok {
			in.ExpectedVersion = &n
		}
	}
	if in.TargetEggID != nil && in.ExpectedVersion == nil {
		f.Add("/expected_version", apierrors.ValidationFailed)
	}
	var derrs []problem.FieldError
	if v := obj["definition"]; v != nil {
		var d format.Definition
		d, derrs = format.Decode("/definition", v)
		in.Definition = &d
	}
	return in, fail(&f, derrs)
}

// ConfirmEggImport implements POST /api/application/egg-imports/{import_id}/confirm.
func (h *Handlers) ConfirmEggImport(w http.ResponseWriter, r *http.Request, importID openapi.EggImportID) {
	if !h.allow(w, r, permissions.AdminEggsManage) {
		return
	}
	obj, err := jsonbody.ReadUpTo(r, format.MaxValues)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseConfirm(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	e, created, err := h.svc.Confirm(r.Context(), authz.SubjectFrom(r.Context()), importID, in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	jsonbody.Write(w, status, Record(e))
}

// messageKeys prefixes a report code to the catalog key the SPA renders.
const messageKeys = "egg.export."

// exportOptions reads the query of the export operations. The generated
// router binds the enums as plain strings; an unknown value is 422.
func exportOptions(f *openapi.EggExportFormat, hidden *openapi.EggExportIncludeHiddenDefaults) (export.Options, error) {
	opt := export.Options{Format: export.FormatHalvo, IncludeHiddenDefaults: hidden != nil && *hidden}
	if f != nil {
		opt.Format = string(*f)
	}
	switch opt.Format {
	case export.FormatHalvo, export.FormatPTDLv2, export.FormatPLCNv3:
		return opt, nil
	}
	return opt, problem.Validation(problem.Field("/format", apierrors.ValidationFailed))
}

// ExportEgg implements GET /api/application/eggs/{egg_id}/export.
func (h *Handlers) ExportEgg(w http.ResponseWriter, r *http.Request, eggID openapi.EggID, params openapi.ExportEggParams) {
	if !h.allow(w, r, permissions.AdminEggsRead) {
		return
	}
	opt, err := exportOptions(params.Format, params.IncludeHiddenDefaults)
	encoding := export.EncodingJSON
	if params.Encoding != nil {
		encoding = string(*params.Encoding)
	}
	if err == nil && encoding != export.EncodingJSON && (encoding != export.EncodingYAML || opt.Format == export.FormatPTDLv2) {
		err = problem.Validation(problem.Field("/encoding", apierrors.ValidationFailed))
	}
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	data, name, err := h.svc.Export(r.Context(), authz.SubjectFrom(r.Context()), eggID, opt, encoding)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "application/"+encoding)
	hdr.Set("Content-Disposition", `attachment; filename="`+export.Filename(name, encoding)+`"`)
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// GetEggExportReport implements GET /api/application/eggs/{egg_id}/export/report.
func (h *Handlers) GetEggExportReport(w http.ResponseWriter, r *http.Request, eggID openapi.EggID, params openapi.GetEggExportReportParams) {
	if !h.allow(w, r, permissions.AdminEggsRead) {
		return
	}
	opt, err := exportOptions(params.Format, params.IncludeHiddenDefaults)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	rep, err := h.svc.ExportReport(r.Context(), authz.SubjectFrom(r.Context()), eggID, opt)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.EggExportReport{Format: openapi.EggExportFormat(opt.Format), Lossy: []openapi.EggExportLossyEntry{}, HiddenDefaults: rep.HiddenDefaults}
	for _, l := range rep.Lossy {
		out.Lossy = append(out.Lossy, openapi.EggExportLossyEntry{Pointer: l.Pointer, Code: openapi.EggExportReportCode(l.Code), MessageKey: messageKeys + l.Code})
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// DuplicateEgg implements POST /api/application/eggs/{egg_id}/duplicate.
func (h *Handlers) DuplicateEgg(w http.ResponseWriter, r *http.Request, eggID openapi.EggID) {
	if !h.allow(w, r, permissions.AdminEggsManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "name")
	name, _ := f.String("", obj, "name", true)
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	e, err := h.svc.Duplicate(r.Context(), authz.SubjectFrom(r.Context()), eggID, name)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusCreated, Record(e))
}
