package http

import (
	"net/http"
	"regexp"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggindex"
	eggshttp "github.com/halvo/halvo/internal/panel/eggs/http"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// eggIndexURLPattern is the contract's EggIndexURL pattern.
var eggIndexURLPattern = regexp.MustCompile(`^https://[^\s@/?#]+(/[^\s]*)?$`)

func (h *Handlers) allowEggIndex(w http.ResponseWriter, r *http.Request, p permissions.Permission) bool {
	if h.eggIndex == nil {
		h.spec0012Unavailable(w, r)
		return false
	}
	return !h.fail(w, r, h.eggIndex.Authorize(r.Context(), authz.SubjectFrom(r.Context()), p))
}

func sourceJSON(s eggindex.Source) openapi.EggIndexSource {
	st := openapi.EggIndexSourceState{State: openapi.EggIndexSourceStateState(s.State), ErrorCode: s.ErrorCode, EggCount: s.EggCount}
	if s.FetchedAt != nil {
		t := s.FetchedAt.UTC()
		st.FetchedAt = &t
	}
	if s.IssuedAt != nil {
		t := s.IssuedAt.UTC()
		st.IssuedAt = &t
	}
	if s.ExpiresAt != nil {
		t := s.ExpiresAt.UTC()
		st.ExpiresAt = &t
	}
	return openapi.EggIndexSource{Id: s.ID, Name: s.Name, Url: s.URL, Enabled: s.Enabled, Default: s.Default(), State: st, CreatedAt: s.CreatedAt.UTC()}
}

// ListEggIndexSources implements GET /api/application/egg-index/sources.
func (h *Handlers) ListEggIndexSources(w http.ResponseWriter, r *http.Request) {
	if !h.allowEggIndex(w, r, permissions.AdminEggsRead) {
		return
	}
	list, err := h.eggIndex.List(r.Context(), authz.SubjectFrom(r.Context()))
	if h.fail(w, r, err) {
		return
	}
	out := openapi.EggIndexSourceList{Data: []openapi.EggIndexSource{}}
	for _, s := range list {
		out.Data = append(out.Data, sourceJSON(s))
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// CreateEggIndexSource implements POST /api/application/egg-index/sources.
func (h *Handlers) CreateEggIndexSource(w http.ResponseWriter, r *http.Request) {
	if !h.allowEggIndex(w, r, permissions.AdminEggsManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "name", "url", "enabled")
	name, ok := f.String("", obj, "name", true)
	if ok && !eggindex.ValidSourceName(name) {
		f.Add("/name", apierrors.ValidationFailed)
	}
	url, ok := f.String("", obj, "url", true)
	if ok && (!eggIndexURLPattern.MatchString(url) || !eggindex.ValidSourceURL(url)) {
		f.Add("/url", apierrors.ValidationFailed)
	}
	enabled := true
	if v, present := obj["enabled"]; present {
		b, isBool := v.(bool)
		if !isBool {
			f.Add("/enabled", apierrors.ValidationFailed)
		}
		enabled = b
	}
	if h.fail(w, r, f.Err()) {
		return
	}
	src, err := h.eggIndex.Create(r.Context(), authz.SubjectFrom(r.Context()), name, url, enabled)
	if h.fail(w, r, err) {
		return
	}
	jsonbody.Write(w, http.StatusCreated, sourceJSON(src))
}

// DeleteEggIndexSource implements DELETE
// /api/application/egg-index/sources/{source_id}.
func (h *Handlers) DeleteEggIndexSource(w http.ResponseWriter, r *http.Request, sourceID openapi.EggIndexSourceID) {
	if !h.allowEggIndex(w, r, permissions.AdminEggsManage) {
		return
	}
	if !ids.Valid(ids.EggIndexSource, sourceID) {
		h.fail(w, r, problem.Validation(problem.Field("/source_id", apierrors.ValidationFailed)))
		return
	}
	if h.fail(w, r, h.eggIndex.Delete(r.Context(), authz.SubjectFrom(r.Context()), sourceID)) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListIndexEggs implements GET /api/application/egg-index/eggs.
func (h *Handlers) ListIndexEggs(w http.ResponseWriter, r *http.Request, params openapi.ListIndexEggsParams) {
	if !h.allowEggIndex(w, r, permissions.AdminEggsRead) {
		return
	}
	var fields []problem.FieldError
	limit := page.DefaultLimit
	if params.Limit != nil {
		if *params.Limit < 1 || *params.Limit > page.MaxLimit {
			fields = append(fields, problem.Field("/limit", apierrors.ValidationFailed))
		}
		limit = *params.Limit
	}
	var afterSource, afterEntry string
	if params.Cursor != nil {
		var ok bool
		if afterSource, afterEntry, ok = eggindex.ParseCursor(*params.Cursor); !ok {
			fields = append(fields, problem.Field("/cursor", apierrors.ValidationFailed))
		}
	}
	source := ""
	if params.SourceId != nil {
		source = *params.SourceId
		if !ids.Valid(ids.EggIndexSource, source) {
			fields = append(fields, problem.Field("/source_id", apierrors.ValidationFailed))
		}
	}
	if len(fields) > 0 {
		h.fail(w, r, problem.Validation(fields...))
		return
	}
	list, more, err := h.eggIndex.ListEggs(r.Context(), authz.SubjectFrom(r.Context()), source, afterSource, afterEntry, limit)
	if h.fail(w, r, err) {
		return
	}
	out := openapi.IndexEggList{Data: []openapi.IndexEgg{}}
	for _, e := range list {
		out.Data = append(out.Data, openapi.IndexEgg{Id: e.ID, SourceId: e.SourceID, Name: e.Name, Description: e.Description,
			Tags: e.Tags, Format: openapi.EggSourceFormat(e.Format), Sha256: e.SHA256, Signed: e.Signed})
	}
	if more && len(list) > 0 {
		last := list[len(list)-1]
		c := eggindex.Cursor(last.SourceID, last.ID)
		out.NextCursor = &c
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// ImportIndexEgg implements POST
// /api/application/egg-index/eggs/{index_egg_id}/import: the SPEC-0002
// import preview of the entry's egg (nothing installs before
// confirmEggImport).
func (h *Handlers) ImportIndexEgg(w http.ResponseWriter, r *http.Request, indexEggID openapi.IndexEggID) {
	if !h.allowEggIndex(w, r, permissions.AdminEggsManage) {
		return
	}
	var f jsonbody.Fields
	if !eggindex.ValidEntryID(indexEggID) {
		f.Add("/index_egg_id", apierrors.ValidationFailed)
	}
	obj, err := jsonbody.Read(r)
	if h.fail(w, r, err) {
		return
	}
	f.Only("", obj, "source_id")
	source, ok := f.String("", obj, "source_id", true)
	if ok && !ids.Valid(ids.EggIndexSource, source) {
		f.Add("/source_id", apierrors.ValidationFailed)
	}
	if h.fail(w, r, f.Err()) {
		return
	}
	p, err := h.eggIndex.Import(r.Context(), authz.SubjectFrom(r.Context()), source, indexEggID)
	if h.fail(w, r, err) {
		return
	}
	jsonbody.Write(w, http.StatusCreated, eggshttp.PreviewOf(p))
}
