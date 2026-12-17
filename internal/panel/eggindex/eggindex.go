// Package eggindex implements the egg index of SPEC-0012 (P-EGG-06; D24,
// D38(13), D47(5); TASK-0116).
//
// An admin keeps up to 32 sources (egg_index.sources); the default source is
// Halvo's index (a placeholder URL until ADR-0016). A source is fetched
// through the panel's safehttp public client (T-B12) when its cached index is
// older than an hour: the index (at most 1 MiB) and its detached signature
// document "<url>.sigs" (the D1 format). The index is parsed only after the
// signature check: an index that verifies with the built-in catalog keys
// (CatalogChecker, TASK-0619) is signed, any other is unsigned (shown,
// never trusted silently); a source whose last accepted index was signed
// never falls back to an unsigned one. The parsed index must be schema 1 with
// at most 1 000 entries, an issued_at not before the last accepted one and at
// most 24 h in the future, an expires_at in the future and at most 30 days
// after issued_at (as D2, D48), and every egg_url an absolute https URL.
// Every source with the default URL (IsDefaultURL) needs a catalog
// signature, whatever its ID. A failing fetch keeps the last
// accepted index and reports the failure in the source's state; entries of an
// index past its expires_at are neither listed nor imported, nor are those of
// an unsigned index cached for the default source.
//
// Installing an entry is the SPEC-0002 import preview with the fetched bytes
// (SHA-256 checked against the entry); nothing installs before the preview is
// confirmed.
package eggindex

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/strictjson"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// Limits (D24, D38(13)).
const (
	MaxIndexBytes = 1 << 20
	MaxSigsBytes  = release.MaxSigsBytes
	MaxEntries    = 1000
	MaxSources    = 32
	RefreshAfter  = time.Hour
	// ListBudget bounds the fetches one list request makes (F8): sources
	// left stale once it is spent are served from their cached index and
	// fetched by a later request.
	ListBudget     = 15 * time.Second
	FetchTimeout   = 20 * time.Second
	MaxFutureSkew  = release.MaxIndexClockSkew
	MaxEggBytes    = eggs.MaxContentBytes // the SPEC-0002 import limit (D38(13))
	MaxNameLen     = 64
	MaxURLBytes    = 2048
	maxEntryName   = 191
	maxDescription = 4096
	maxTags        = 16
	maxTagLen      = 32
)

// The default source (00093_setup_eggindex.sql).
const (
	DefaultSourceID = "eis_01m8cgah5cepx81wx0begrj196"
	DefaultURL      = "https://eggs.halvo.invalid/index.json"
)

// Source states (contract EggIndexSourceState).
const (
	StateNeverFetched = "never_fetched"
	StateSigned       = "signed"
	StateUnsigned     = "unsigned"
	StateExpired      = "expired"
	StateInvalid      = "invalid"
	StateUnreachable  = "unreachable"
)

// Checker verifies the detached signature document sigs over data; nil
// means signed. Production uses CatalogChecker: the egg catalog key slots
// (release.CatalogKeys), never the release keys (SPEC-0012 D24 as amended
// on 2026-12-16, TASK-0619).
type Checker func(data, sigs []byte) error

// BuiltinChecker returns the production checker, CatalogChecker. It is never
// nil: while the catalog key slots are empty every signature fails, so the
// default source stays refused and every other source is unsigned.
func BuiltinChecker() Checker { return CatalogChecker() }

// Fetcher sends the index and egg requests (a safehttp public client).
type Fetcher interface {
	Do(req *http.Request) (*http.Response, error)
}

// Deps are the service's collaborators.
type Deps struct {
	Pool     *pgxpool.Pool
	Clock    clock.Clock
	Logger   *slog.Logger
	Authz    *authz.Authorizer
	Fetcher  Fetcher
	Checker  Checker
	Eggs     *eggs.Service
	Recorder genactivity.Recorder
}

// Service is the egg index module.
type Service struct {
	Deps
	// ListBudget overrides the constant ListBudget (tests).
	ListBudget time.Duration
}

// New returns the service.
func New(d Deps) (*Service, error) {
	if d.Pool == nil || d.Clock == nil || d.Authz == nil || d.Eggs == nil {
		return nil, errors.New("eggindex: missing dependency")
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{Deps: d, ListBudget: ListBudget}, nil
}

// Source is one index source with the state of its last fetch.
type Source struct {
	ID        string
	Name      string
	URL       string
	Enabled   bool
	State     string
	ErrorCode *string
	FetchedAt *time.Time
	IssuedAt  *time.Time
	ExpiresAt *time.Time
	EggCount  int
	CreatedAt time.Time
	Signed    bool
	entries   []Entry
}

// Default reports whether s is Halvo's index (IsDefaultURL).
func (s Source) Default() bool { return IsDefaultURL(s.URL) }

// Entry is one egg of an index.
type Entry struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	EggURL      string   `json:"egg_url"`
	SHA256      string   `json:"sha256"`
	Format      string   `json:"format"`
}

// IndexEgg is an entry with its source.
type IndexEgg struct {
	Entry
	SourceID string
	Signed   bool
}

// Index is the egg index document (D24).
type Index struct {
	Schema    int       `json:"schema"`
	Eggs      []Entry   `json:"eggs"`
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

var (
	entryIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	sha256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidEntryID reports whether id is an index entry ID.
func ValidEntryID(id string) bool { return entryIDPattern.MatchString(id) }

func denied(err error) error {
	if errors.Is(err, authz.ErrDenied) {
		return problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	}
	return err
}

// Authorize checks p on the admin resource (handlers call it before reading
// a body, S-01).
func (s *Service) Authorize(ctx context.Context, subj authz.Subject, p permissions.Permission) error {
	return denied(s.Authz.Check(ctx, subj, p, authz.Admin()))
}

const sourceColumns = `id, name, url, enabled, state, error_code, fetched_at, issued_at, expires_at, entries, signed, created_at`

func scanSource(r pgx.Row) (Source, error) {
	var s Source
	var entries []byte
	if err := r.Scan(&s.ID, &s.Name, &s.URL, &s.Enabled, &s.State, &s.ErrorCode, &s.FetchedAt, &s.IssuedAt, &s.ExpiresAt, &entries, &s.Signed, &s.CreatedAt); err != nil {
		return Source{}, err
	}
	if len(entries) > 0 {
		if err := json.Unmarshal(entries, &s.entries); err != nil {
			return Source{}, fmt.Errorf("eggindex: stored entries: %w", err)
		}
	}
	s.EggCount = len(s.entries)
	return s, nil
}

func (s *Service) sources(ctx context.Context, q db.DBTX) ([]Source, error) {
	rows, err := q.Query(ctx, `SELECT `+sourceColumns+` FROM egg_index.sources ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Source
	for rows.Next() {
		src, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

// List returns every source sorted by name (admin.eggs.read).
func (s *Service) List(ctx context.Context, subj authz.Subject) ([]Source, error) {
	if err := s.Authorize(ctx, subj, permissions.AdminEggsRead); err != nil {
		return nil, err
	}
	return s.sources(ctx, s.Pool)
}

// ValidSourceURL checks a source URL as it is added: absolute https, a
// host, no user info, at most 2048 bytes, printable, and a canonical host
// and port (canonicalAuthority: lowercase IDNA ASCII host without a
// trailing dot, a port without leading zeros). A stored source is fetched
// through CanonicalSourceURL.
func ValidSourceURL(raw string) bool {
	if len(raw) > MaxURLBytes || !utf8.ValidString(raw) || strings.ContainsFunc(raw, func(r rune) bool { return r < 0x21 || r == 0x7f }) {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == "" && u.Opaque == "" && canonicalAuthority(u)
}

// ValidSourceName checks a source name: 1–64 characters without control
// characters.
func ValidSourceName(name string) bool {
	n := utf8.RuneCountInString(name)
	return n >= 1 && n <= MaxNameLen && label(name)
}

var errConflict = problem.New(apierrors.Conflict, "A source with this name or URL exists, or the 32-source limit is reached.")

// Create adds a source (admin.eggs.manage) and records
// admin:egg-index.source-add.
func (s *Service) Create(ctx context.Context, subj authz.Subject, name, rawURL string, enabled bool) (Source, error) {
	if err := s.Authorize(ctx, subj, permissions.AdminEggsManage); err != nil {
		return Source{}, err
	}
	id := ids.New(ids.EggIndexSource)
	var out Source
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// The table lock serializes creations, so the count holds (S-11).
		if _, err := tx.Exec(ctx, `LOCK TABLE egg_index.sources IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM egg_index.sources`).Scan(&n); err != nil {
			return err
		}
		if n >= MaxSources {
			return errConflict
		}
		src, err := scanSource(tx.QueryRow(ctx, `INSERT INTO egg_index.sources (id, name, url, enabled, created_at) VALUES ($1, $2, $3, $4, $5)
			RETURNING `+sourceColumns, id, name, rawURL, enabled, s.Clock.Now()))
		if db.IsUniqueViolation(err) {
			return errConflict
		}
		if err != nil {
			return err
		}
		out = src
		return s.record(ctx, tx, subj, genactivity.AdminEggIndexSourceAdd, map[string]any{"name": name, "enabled": enabled}, id)
	})
	return out, err
}

// Delete removes a source and its cached index (admin.eggs.manage); eggs
// imported from it stay. It records admin:egg-index.source-delete.
func (s *Service) Delete(ctx context.Context, subj authz.Subject, id string) error {
	if err := s.Authorize(ctx, subj, permissions.AdminEggsManage); err != nil {
		return err
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var name string
		err := tx.QueryRow(ctx, `DELETE FROM egg_index.sources WHERE id = $1 RETURNING name`, id).Scan(&name)
		if db.IsNoRows(err) {
			return problem.New(apierrors.NotFound, "The source does not exist.")
		}
		if err != nil {
			return err
		}
		return s.record(ctx, tx, subj, genactivity.AdminEggIndexSourceDelete, map[string]any{"name": name}, id)
	})
}

func (s *Service) record(ctx context.Context, tx pgx.Tx, subj authz.Subject, name genactivity.Name, props map[string]any, sourceID string) error {
	if s.Recorder == nil {
		return nil
	}
	return s.Recorder.Record(ctx, tx, activity.With(activity.Origin(ctx, subj), name, props,
		genactivity.Subject{Type: "egg_index_source", ID: sourceID}))
}

// fresh reports whether the cached index of src may be listed and imported:
// it has not expired and it meets the current trust rule. The cache of the
// default source (by ID or default URL) is served only when it was signed,
// that is verified with the catalog keys; an unsigned cache an earlier
// version accepted for it is never served, also not while a refresh fails
// (fail-closed, TASK-0619 review). A signed cache stays the fallback while
// a refresh fails.
func (s *Service) fresh(src Source) bool {
	if src.entries == nil || src.ExpiresAt == nil || !s.Clock.Now().Before(*src.ExpiresAt) {
		return false
	}
	return src.Signed || !src.needsCatalogSignature()
}

// needsCatalogSignature reports whether src is Halvo's index: the seeded
// default source, or any source whose URL is the default URL in canonical
// form.
func (src Source) needsCatalogSignature() bool {
	return src.ID == DefaultSourceID || src.Default()
}

// Cursor is the opaque position after one entry.
func Cursor(sourceID, entryID string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(sourceID + "/" + entryID))
}

// ParseCursor decodes a Cursor.
func ParseCursor(c string) (sourceID, entryID string, ok bool) {
	if c == "" || len(c) > 512 {
		return "", "", false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(c)
	if err != nil {
		return "", "", false
	}
	src, entry, found := strings.Cut(string(b), "/")
	if !found || !ids.Valid(ids.EggIndexSource, src) || !ValidEntryID(entry) {
		return "", "", false
	}
	return src, entry, true
}

// ListEggs lists the entries of every enabled source (or only sourceID), sorted
// by source and entry ID, after the cursor position (admin.eggs.read).
// Stale sources are fetched first, outside any transaction.
func (s *Service) ListEggs(ctx context.Context, subj authz.Subject, sourceID, afterSource, afterEntry string, limit int) ([]IndexEgg, bool, error) {
	if err := s.Authorize(ctx, subj, permissions.AdminEggsRead); err != nil {
		return nil, false, err
	}
	list, err := s.sources(ctx, s.Pool)
	if err != nil {
		return nil, false, err
	}
	var picked []Source
	for _, src := range list {
		if !src.Enabled || (sourceID != "" && src.ID != sourceID) {
			continue
		}
		picked = append(picked, src)
	}
	if sourceID != "" && len(picked) == 0 {
		return nil, false, problem.New(apierrors.NotFound, "The source does not exist or is disabled.")
	}
	slices.SortFunc(picked, func(a, b Source) int { return strings.Compare(a.ID, b.ID) })
	var out []IndexEgg
	budget := time.Now().Add(s.ListBudget) // network time, not the panel clock
	for i, src := range picked {
		if afterSource != "" && src.ID < afterSource {
			continue
		}
		if src.FetchedAt == nil || !s.Clock.Now().Before(src.FetchedAt.Add(RefreshAfter)) {
			if left := time.Until(budget); left >= time.Second {
				if picked[i], err = s.refresh(ctx, src.ID, min(left, FetchTimeout)); err != nil {
					return nil, false, err
				}
				src = picked[i]
			}
		}
		if !s.fresh(src) {
			continue
		}
		entries := slices.Clone(src.entries)
		slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.ID, b.ID) })
		for _, e := range entries {
			if src.ID == afterSource && e.ID <= afterEntry {
				continue
			}
			if len(out) == limit {
				return out, true, nil
			}
			out = append(out, IndexEgg{Entry: e, SourceID: src.ID, Signed: src.Signed})
		}
	}
	return out, false, nil
}

// fetchErr is a fetch failure with its state and error code.
type fetchErr struct {
	state, code string
}

func (e *fetchErr) Error() string { return "eggindex: " + e.code }

func failed(state, code string) error { return &fetchErr{state: state, code: code} }

// get fetches raw with at most limit bytes (limit+1 means too large).
func (s *Service) get(ctx context.Context, raw string, limit int) ([]byte, error) {
	if s.Fetcher == nil {
		return nil, failed(StateUnreachable, "fetch_failed")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, failed(StateInvalid, "url_invalid")
	}
	res, err := s.Fetcher.Do(req)
	if err != nil {
		return nil, failed(StateUnreachable, "fetch_failed")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		if res.StatusCode == http.StatusNotFound {
			return nil, failed(StateUnreachable, "not_found")
		}
		return nil, failed(StateUnreachable, "http_status")
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if errors.Is(err, safehttp.ErrResponseTooLarge) {
		return nil, failed(StateInvalid, "too_large") // the client's 1 MiB bound
	}
	if err != nil {
		return nil, failed(StateUnreachable, "fetch_failed")
	}
	if len(data) > limit {
		return nil, failed(StateInvalid, "too_large")
	}
	return data, nil
}

func sigsURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.Path += ".sigs"
	u.RawPath = ""
	return u.String()
}

// Refresh fetches the index of the source id now and stores the result:
// the accepted index, or the failure with the last accepted index kept. The
// URL is never logged (it may carry a token).
func (s *Service) Refresh(ctx context.Context, id string) (Source, error) {
	return s.refresh(ctx, id, FetchTimeout)
}

func (s *Service) refresh(ctx context.Context, id string, timeout time.Duration) (Source, error) {
	src, err := scanSource(s.Pool.QueryRow(ctx, `SELECT `+sourceColumns+` FROM egg_index.sources WHERE id = $1`, id))
	if db.IsNoRows(err) {
		return Source{}, problem.New(apierrors.NotFound, "The source does not exist.")
	}
	if err != nil {
		return Source{}, err
	}
	fctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	idx, signed, ferr := s.fetchIndex(fctx, src)
	now := s.Clock.Now()
	// The result is stored even when the request ends meanwhile (F8).
	ctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer wcancel()
	var fe *fetchErr
	switch {
	case ferr == nil:
		entries, err := json.Marshal(idx.Eggs)
		if err != nil {
			return Source{}, err
		}
		state := StateUnsigned
		if signed {
			state = StateSigned
		}
		// The WHERE clause keeps issued_at monotonic against a concurrent
		// refresh.
		_, err = s.Pool.Exec(ctx, `UPDATE egg_index.sources SET state = $2, error_code = NULL, fetched_at = $3, entries = $4, signed = $5,
			issued_at = $6, expires_at = $7 WHERE id = $1 AND (issued_at IS NULL OR issued_at <= $6)`,
			id, state, now, entries, signed, idx.IssuedAt, idx.ExpiresAt)
		if err != nil {
			return Source{}, err
		}
	case errors.As(ferr, &fe):
		s.Logger.InfoContext(ctx, "egg index fetch failed", "source_id", id, "error_code", fe.code)
		if _, err := s.Pool.Exec(ctx, `UPDATE egg_index.sources SET state = $2, error_code = $3, fetched_at = $4 WHERE id = $1`,
			id, fe.state, fe.code, now); err != nil {
			return Source{}, err
		}
	default:
		return Source{}, ferr
	}
	return scanSource(s.Pool.QueryRow(ctx, `SELECT `+sourceColumns+` FROM egg_index.sources WHERE id = $1`, id))
}

func (s *Service) fetchIndex(ctx context.Context, src Source) (*Index, bool, error) {
	// A source stored before ValidSourceURL required a canonical authority
	// is fetched and classified in its canonical form (CanonicalSourceURL).
	fetchURL, ok := CanonicalSourceURL(src.URL)
	if !ok {
		return nil, false, failed(StateInvalid, "url_invalid")
	}
	data, err := s.get(ctx, fetchURL, MaxIndexBytes)
	if err != nil {
		return nil, false, err
	}
	signed := false
	if s.Checker != nil {
		if sigs, err := s.get(ctx, sigsURL(fetchURL), MaxSigsBytes); err == nil && s.Checker(data, sigs) == nil {
			signed = true
		}
	}
	// A source whose accepted index was signed never falls back to an
	// unsigned one (stripped signatures, D24).
	// The default source is Halvo's signed index (D24): the seeded source
	// and every source with the default URL, whatever its ID, is never
	// accepted unsigned (F7, TASK-0619 review B2).
	if !signed && (src.ID == DefaultSourceID || IsDefaultURL(fetchURL)) {
		return nil, false, failed(StateInvalid, "signature_invalid")
	}
	if src.Signed && !signed {
		return nil, false, failed(StateInvalid, "signature_invalid")
	}
	idx, err := ParseIndex(data)
	if err != nil {
		return nil, false, err
	}
	if err := checkValidity(idx, s.Clock.Now()); err != nil {
		return nil, false, err
	}
	if src.IssuedAt != nil && idx.IssuedAt.Before(*src.IssuedAt) {
		return nil, false, failed(StateInvalid, "index_rollback")
	}
	return idx, signed, nil
}

// ParseIndex decodes and validates an index document strictly (S-07): at
// most 1 MiB, unknown fields refused, schema 1, at most 1 000 entries with
// unique valid IDs, bounded plain-text fields, absolute https egg URLs, hex
// SHA-256 digests, known formats and both timestamps present. Freshness is
// the caller's.
func ParseIndex(data []byte) (*Index, error) {
	if len(data) > MaxIndexBytes {
		return nil, failed(StateInvalid, "too_large")
	}
	var idx Index
	if err := strictjson.UnmarshalKnown(data, &idx, strictjson.Limits{MaxDepth: 8}); err != nil {
		return nil, failed(StateInvalid, "malformed")
	}
	if idx.Schema != 1 {
		return nil, failed(StateInvalid, "schema_unsupported")
	}
	if idx.IssuedAt.IsZero() || idx.ExpiresAt.IsZero() || idx.Eggs == nil {
		return nil, failed(StateInvalid, "malformed")
	}
	if len(idx.Eggs) > MaxEntries {
		return nil, failed(StateInvalid, "too_many_entries")
	}
	seen := map[string]bool{}
	for i := range idx.Eggs {
		e := &idx.Eggs[i]
		if e.Tags == nil {
			e.Tags = []string{}
		}
		if !validEntry(*e) || seen[e.ID] {
			return nil, failed(StateInvalid, "entry_invalid")
		}
		seen[e.ID] = true
	}
	return &idx, nil
}

// label is plain text without format characters (bidi overrides and
// isolates, zero-width characters: no visual spoofing of names, N6).
func label(s string) bool {
	return plain(s, false) && !strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Cf, r) })
}

func plain(s string, allowNewline bool) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		if allowNewline && (r == '\n' || r == '\t') {
			return false
		}
		return r < 0x20 || r == 0x7f
	})
}

func validEntry(e Entry) bool {
	n := utf8.RuneCountInString(e.Name)
	if !ValidEntryID(e.ID) || n < 1 || n > maxEntryName || !label(e.Name) {
		return false
	}
	if len(e.Description) > maxDescription || !plain(e.Description, true) {
		return false
	}
	if len(e.Tags) > maxTags {
		return false
	}
	for _, t := range e.Tags {
		if l := utf8.RuneCountInString(t); l < 1 || l > maxTagLen || !label(t) {
			return false
		}
	}
	return eggs.ValidURL(e.EggURL) && sha256Pattern.MatchString(e.SHA256) && openapi.EggSourceFormat(e.Format).Valid()
}

var errFetch = problem.New(apierrors.EggFetchFailed, "The egg could not be fetched from the index.")

// Import fetches an index entry's egg and stores the SPEC-0002 import
// preview (admin.eggs.manage); admin:egg.import is recorded by the eggs
// module. Nothing is installed before the preview is confirmed.
func (s *Service) Import(ctx context.Context, subj authz.Subject, sourceID, entryID string) (eggs.Preview, error) {
	if err := s.Authorize(ctx, subj, permissions.AdminEggsManage); err != nil {
		return eggs.Preview{}, err
	}
	notFound := problem.New(apierrors.NotFound, "The index entry does not exist.")
	src, err := scanSource(s.Pool.QueryRow(ctx, `SELECT `+sourceColumns+` FROM egg_index.sources WHERE id = $1`, sourceID))
	if db.IsNoRows(err) {
		return eggs.Preview{}, notFound
	}
	if err != nil {
		return eggs.Preview{}, err
	}
	if !src.Enabled || !s.fresh(src) {
		return eggs.Preview{}, notFound
	}
	i := slices.IndexFunc(src.entries, func(e Entry) bool { return e.ID == entryID })
	if i < 0 {
		return eggs.Preview{}, notFound
	}
	entry := src.entries[i]
	fctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	data, err := s.get(fctx, entry.EggURL, MaxEggBytes)
	if err != nil {
		var fe *fetchErr
		if errors.As(err, &fe) && fe.code == "too_large" {
			return eggs.Preview{}, problem.New(apierrors.EggSourceInvalid, "The egg is larger than the import limit.")
		}
		return eggs.Preview{}, errFetch
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != entry.SHA256 {
		return eggs.Preview{}, problem.New(apierrors.EggSourceInvalid, "The egg does not match the SHA-256 of its index entry.")
	}
	return s.Eggs.ImportContent(ctx, subj, data)
}
