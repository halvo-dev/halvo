package http

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	openapitypes "github.com/oapi-codegen/runtime/types"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/admin/logs"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// logError maps the log package's refusals to problems (S-12: 422 for a
// date or cursor that is not valid, 404 for a day without files).
func logError(err error) error {
	switch {
	case errors.Is(err, logs.ErrInvalidDate):
		return problem.Validation(problem.Field("/date", apierrors.ValidationFailed))
	case errors.Is(err, logs.ErrInvalidCursor):
		return problem.Validation(problem.Field("/cursor", apierrors.ValidationFailed))
	case errors.Is(err, logs.ErrNotFound):
		return problem.New(apierrors.LogsNotFound, "There are no panel logs for this day.")
	}
	return err
}

// logDate validates the path date (the router parsed its format already;
// this re-checks it as a calendar day, S-12).
func logDate(d openapi.LogDate) (logs.Date, error) {
	return logs.ParseDate(d.Format(logs.DateLayout))
}

func dateJSON(d logs.Date) openapitypes.Date { return openapitypes.Date{Time: d.Time()} }

// files returns the log directory or answers as for a day without files.
func (o *operations) files() (*logs.Files, error) {
	if o.Logs == nil {
		return nil, logs.ErrNotFound
	}
	return o.Logs, nil
}

// ListPanelLogs implements GET /api/application/logs (admin.logs.read).
func (h *Handlers) ListPanelLogs(w http.ResponseWriter, r *http.Request) {
	o := h.ops(w, r)
	if o == nil || !h.check(w, r, o, permissions.AdminLogsRead) {
		return
	}
	out := openapi.PanelLogDayList{Data: []openapi.PanelLogDay{}}
	if o.Logs != nil {
		days, err := o.LogRetention(r.Context())
		if err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
		list, err := o.Logs.Days(days)
		if err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
		for _, d := range list {
			out.Data = append(out.Data, openapi.PanelLogDay{Date: dateJSON(d.Date), SizeBytes: d.Size, Parts: len(d.Parts)})
		}
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// GetPanelLogPage implements GET /api/application/logs/{date}
// (admin.logs.read; D12, D34).
func (h *Handlers) GetPanelLogPage(w http.ResponseWriter, r *http.Request, date openapi.LogDate, params openapi.GetPanelLogPageParams) {
	o := h.ops(w, r)
	if o == nil || !h.check(w, r, o, permissions.AdminLogsRead) {
		return
	}
	d, err := logDate(date)
	if err != nil {
		problem.Write(w, r, h.logger, logError(err))
		return
	}
	req := logs.PageRequest{Date: d, Level: logs.LevelDebug, Limit: logs.DefaultPageLines}
	if params.Level != nil {
		lvl, ok := logs.ParseLevel(string(*params.Level))
		if !ok {
			problem.Write(w, r, h.logger, problem.Validation(problem.Field("/level", apierrors.ValidationFailed)))
			return
		}
		req.Level = lvl
	}
	if params.Limit != nil {
		if *params.Limit < 1 || *params.Limit > logs.MaxPageLines {
			problem.Write(w, r, h.logger, problem.Validation(problem.Field("/limit", apierrors.ValidationFailed)))
			return
		}
		req.Limit = *params.Limit
	}
	if params.Cursor != nil {
		req.Cursor = *params.Cursor
	}
	f, err := o.files()
	if err != nil {
		problem.Write(w, r, h.logger, logError(err))
		return
	}
	page, err := f.Page(req)
	if err != nil {
		problem.Write(w, r, h.logger, logError(err))
		return
	}
	out := openapi.PanelLogPage{Date: dateJSON(d), Lines: page.Lines}
	if page.Next != nil {
		next := page.Next.String()
		out.NextCursor = &next
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, out)
}

// DownloadPanelLog implements GET /api/application/logs/{date}/download
// (admin.logs.read; D12, D13): one JSON-lines attachment, oldest part
// first; nothing is uploaded anywhere.
func (h *Handlers) DownloadPanelLog(w http.ResponseWriter, r *http.Request, date openapi.LogDate) {
	o := h.ops(w, r)
	if o == nil || !h.check(w, r, o, permissions.AdminLogsRead) {
		return
	}
	d, err := logDate(date)
	if err != nil {
		problem.Write(w, r, h.logger, logError(err))
		return
	}
	f, err := o.files()
	if err == nil {
		_, err = f.Day(d)
	}
	if err != nil {
		problem.Write(w, r, h.logger, logError(err))
		return
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "application/x-ndjson")
	hdr.Set("Content-Disposition", `attachment; filename="panel-`+d.String()+`.jsonl"`)
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if err := f.Download(d, w); err != nil {
		// The status is sent; the client sees a truncated body.
		h.logger.WarnContext(r.Context(), "Panel log download ended early", "date", d.String(), "error", err.Error())
	}
}

// DeletePanelLog implements DELETE /api/application/logs/{date}
// (admin.settings.manage; D12): every file of a past day; today (UTC) is
// refused with 409 conflict. Records admin:logs.delete with the date.
func (h *Handlers) DeletePanelLog(w http.ResponseWriter, r *http.Request, date openapi.LogDate) {
	o := h.ops(w, r)
	if o == nil || !h.check(w, r, o, permissions.AdminSettingsManage) {
		return
	}
	d, err := logDate(date)
	if err != nil {
		problem.Write(w, r, h.logger, logError(err))
		return
	}
	f, err := o.files()
	if err != nil {
		problem.Write(w, r, h.logger, logError(err))
		return
	}
	if d == f.Today() {
		problem.Write(w, r, h.logger, problem.New(apierrors.Conflict, "Today's panel log cannot be deleted."))
		return
	}
	if _, err := f.Day(d); err != nil {
		problem.Write(w, r, h.logger, logError(err))
		return
	}
	// The event and the deletion commit together: a failed deletion
	// records nothing.
	err = o.record(r.Context(), genactivity.AdminLogsDelete, map[string]any{"date": d.String()}, func(pgx.Tx) error {
		return f.Delete(d)
	})
	if err != nil {
		problem.Write(w, r, h.logger, logError(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
