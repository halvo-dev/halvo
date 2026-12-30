// Package eggs is the panel's eggs module (SPEC-0002 § Behavior 1, 3, 4;
// P-EGG-01/02/04): stored egg definitions, the import preview → confirm
// flow with the per-user quota and rate limit (D26), URL import through
// safehttp (D27), and egg CRUD with D17 applied to the servers of an egg in
// the same transaction.
//
// Every operation checks its permission on the admin resource (S-01).
// Sources and preview contents are never logged (S-13); the raw source is
// never stored (D6).
package eggs

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/export"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
	"github.com/halvo/halvo/internal/panel/eggs/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/ratelimit"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/units"
)

// Limits (SPEC-0002 § Limits, D26, D27).
const (
	MaxOpenPreviews    = 20
	ImportsPerMinute   = 30
	PreviewTTL         = time.Hour
	FetchTimeout       = 20 * time.Second
	MaxFetchBytes      = importer.MaxSourceBytes
	MaxURLBytes        = 2048
	MaxContentBytes    = importer.MaxSourceBytes
	TestServerEggID    = "egg_01m82v7m00ee9a1gxjf9j38rc5"
	importLimiterClass = "egg-import"
)

// The update check and the bulk update (TASK-0570).
const (
	// The daily check runs often and takes a few eggs at a time, the ones
	// with the oldest check first: 1 440 eggs a day, never all at once.
	UpdateCheckInterval = 10 * time.Minute
	UpdateCheckBatch    = 10
	// UpdateCheckAfter is when an egg is due again: one interval early, so
	// that its next check comes within 24 h.
	UpdateCheckAfter = 24*time.Hour - UpdateCheckInterval

	// MaxBulkUpdates is EggBulkUpdateRequest.egg_ids; a user can update
	// BulkUpdatesPerMinute eggs, however they are split over requests.
	MaxBulkUpdates       = 50
	BulkUpdatesPerMinute = 300
	bulkLimiterClass     = "egg-bulk-update"
	// A bulk update answers within the 30 s of a REST request
	// (httpserver.DefaultDeadline), so its result is never lost: it fetches
	// bulkFetches sources at a time, all of them within FetchTimeout, and
	// starts or waits for no change after BulkTimeout.
	bulkFetches = 10
	BulkTimeout = 26 * time.Second
	// bulkReloadTimeout bounds the read of an egg whose commit got no answer.
	bulkReloadTimeout = 2 * time.Second
)

var errNotFound = problem.New(apierrors.NotFound, "The egg does not exist.")

// Source is where an imported egg came from.
type Source struct {
	Format     string
	SourceUUID *string
	UpdateURL  *string
	SHA256     string
	ImportedAt time.Time
	// definitionSHA256 is definitionHash of what the source gave, before any
	// edit in the confirmation; only an import sets it, to store it.
	definitionSHA256 *string
}

// Egg is a stored egg (EggRecord).
type Egg struct {
	ID          string
	Version     int64
	Definition  format.Definition
	Source      *Source
	ServerCount int64
	CreatedAt   time.Time
	UpdatedAt   time.Time
	// ImportWarnings is EggRecord.import_warnings (SPEC-0014 D35).
	ImportWarnings []string
	// IconUpdatedAt is when the icon was last set, nil without one.
	IconUpdatedAt *time.Time
	UpdateCheck
}

// UpdateCheck is the update marker of an egg (TASK-0570): when its source was
// last checked, successful or not, and whether the last successful check found
// a newer version. Both are nil without a source URL and before a check.
type UpdateCheck struct {
	UpdateCheckedAt *time.Time
	UpdateAvailable *bool
}

// ImportWarningParserReimport marks an egg imported before the ini, xml
// and toml parsers existed (SPEC-0014 D35): its import may have dropped
// such config files (parser_unsupported), and only an explicit re-import
// restores them. Halvo kept no per-egg import record before SPEC-0014, so
// 00101_server_runtime.sql marks every egg imported from a Pelican or
// Pterodactyl source; every later import clears it.
const ImportWarningParserReimport = "parser_reimport"

// Summary is an EggSummary.
type Summary struct {
	ID           string
	Version      int64
	Name         string
	Tags         []string
	ImageCount   int64
	ServerCount  int64
	SourceFormat *string
	UpdatedAt    time.Time
	// IconUpdatedAt is when the icon was last set, nil without one.
	IconUpdatedAt *time.Time
	// StartupMode is the egg's startup mode, nil for argv (SPEC-0002 D67).
	StartupMode *string
	UpdateCheck
}

// Match is the existing egg an import updates.
type Match struct {
	EggID   string
	Version int64
}

// Preview is a stored import preview.
type Preview struct {
	ID           string
	Format       string
	Encoding     string
	SHA256       string
	SourceUUID   *string
	UpdateURL    *string
	Definition   *format.Definition
	Issues       []importer.Issue
	Truncated    bool
	ErrorCount   int
	WarningCount int
	Match        *Match
	ExpiresAt    time.Time
}

// ServerHooks is the servers module as the eggs module needs it (the
// servers module owns the server tables; it imports this package, so the
// dependency is injected).
type ServerHooks interface {
	// CountServers returns the number of servers per egg.
	CountServers(ctx context.Context, dbtx db.DBTX, eggIDs []string) (map[string]int64, error)
	// ApplyEggUpdate applies D17 to every server of the egg inside the egg
	// update transaction (the egg row is locked; new variables exist in
	// eggs.egg_variables): it returns egg_update_incompatible if a server
	// would become invalid, else falls back labels, stores defaults of new
	// variables and increments the servers' generation. old is the definition
	// that the servers have so far.
	ApplyEggUpdate(ctx context.Context, tx pgx.Tx, eggID string, old, def format.Definition) error
	// LockServersOfEgg locks every server of the egg like ApplyEggUpdate, for
	// a transaction that locks another row in between (the egg row is locked).
	LockServersOfEgg(ctx context.Context, tx pgx.Tx, eggID string) error
}

// Fetcher sends the URL import requests (a safehttp public client, D27).
type Fetcher interface {
	Do(req *http.Request) (*http.Response, error)
}

// Deps are the service's collaborators.
type Deps struct {
	Pool    *pgxpool.Pool
	Clock   clock.Clock
	Logger  *slog.Logger
	Authz   *authz.Authorizer
	Fetcher Fetcher
	// FetchTimeout bounds one URL fetch; 0 is FetchTimeout (20 s, D27).
	FetchTimeout time.Duration
	// BulkTimeout bounds a bulk update; 0 is BulkTimeout.
	BulkTimeout time.Duration
	// Recorder records the module's activity events in the change's
	// transaction (SPEC-0008 D6, D57); nil records nothing.
	Recorder genactivity.Recorder
	// Icons processes and fetches icon pictures (TASK-0571); it is shared
	// with the servers module.
	Icons *icon.Service
}

// record records an admin:egg.* event by subj with the egg subject (if
// any) in tx.
func (s *Service) record(ctx context.Context, tx pgx.Tx, subj authz.Subject, name genactivity.Name, props map[string]any, eggID string) error {
	if s.Recorder == nil {
		return nil
	}
	var subjects []genactivity.Subject
	if eggID != "" {
		subjects = append(subjects, genactivity.Subject{Type: "egg", ID: eggID})
	}
	return s.Recorder.Record(ctx, tx, activity.With(activity.Origin(ctx, subj), name, props, subjects...))
}

// Service is the eggs module's public interface.
type Service struct {
	Deps
	servers ServerHooks
	limiter *ratelimit.Limiter
	bulk    *ratelimit.Limiter
	// beforeCommit, if set, runs at the end of write transactions (tests).
	beforeCommit atomic.Pointer[func(ctx context.Context, tx pgx.Tx) error]
	// point, if set, is called at named steps inside transactions, so
	// tests can pause one transaction at an exact lock (interleavings).
	point atomic.Pointer[func(name string)]
}

// NewService returns the eggs service.
func NewService(d Deps) (*Service, error) {
	if d.Pool == nil || d.Clock == nil || d.Authz == nil {
		return nil, errors.New("eggs: missing dependency")
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.FetchTimeout <= 0 {
		d.FetchTimeout = FetchTimeout
	}
	if d.BulkTimeout <= 0 {
		d.BulkTimeout = BulkTimeout
	}
	lim, err := ratelimit.New(d.Pool, d.Clock, importLimiterClass, ImportsPerMinute, time.Minute)
	if err != nil {
		return nil, err
	}
	bulk, err := ratelimit.New(d.Pool, d.Clock, bulkLimiterClass, BulkUpdatesPerMinute, time.Minute)
	if err != nil {
		return nil, err
	}
	return &Service{Deps: d, limiter: lim, bulk: bulk}, nil
}

// SetServers wires the servers module (set once at startup).
func (s *Service) SetServers(h ServerHooks) { s.servers = h }

func denied(err error) error {
	if errors.Is(err, authz.ErrDenied) {
		return problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	}
	return err
}

func (s *Service) check(ctx context.Context, subj authz.Subject, p permissions.Permission) error {
	return denied(s.Authz.Check(ctx, subj, p, authz.Admin()))
}

// Authorize checks p on the admin resource (403 forbidden on denial); the
// handlers call it before they read a body, the service methods again.
func (s *Service) Authorize(ctx context.Context, subj authz.Subject, p permissions.Permission) error {
	return s.check(ctx, subj, p)
}

func fromRow(id string, version int64, definition []byte, format_, uuid, update, sha *string, imported *time.Time, created, updated time.Time) (Egg, error) {
	def, err := format.ParseCanonical(definition)
	if err != nil {
		return Egg{}, fmt.Errorf("eggs: stored definition of %s: %w", id, err)
	}
	e := Egg{ID: id, Version: version, Definition: def, CreatedAt: created, UpdatedAt: updated}
	if format_ != nil && sha != nil && imported != nil {
		e.Source = &Source{Format: *format_, SourceUUID: uuid, UpdateURL: update, SHA256: *sha, ImportedAt: *imported}
	}
	return e, nil
}

func fromGetRow(r store.GetEggRow) (Egg, error) {
	return fromRow(r.ID, r.Version, r.Definition, r.SourceFormat, r.SourceUuid, r.SourceUpdateUrl, r.SourceSha256, r.SourceImportedAt, r.CreatedAt, r.UpdatedAt)
}

// Load reads an egg on dbtx without a lock (GetServer, result handling).
func (s *Service) Load(ctx context.Context, dbtx db.DBTX, eggID string) (Egg, error) {
	if !ids.Valid(ids.Egg, eggID) {
		return Egg{}, errNotFound
	}
	r, err := store.New(dbtx).GetEgg(ctx, eggID)
	if db.IsNoRows(err) {
		return Egg{}, errNotFound
	}
	if err != nil {
		return Egg{}, err
	}
	return fromGetRow(r)
}

// LockForShare reads an egg under a share lock (server creation, § Behavior
// 4): a concurrent update or delete waits for the caller's commit.
func (s *Service) LockForShare(ctx context.Context, tx pgx.Tx, eggID string) (Egg, error) {
	if !ids.Valid(ids.Egg, eggID) {
		return Egg{}, errNotFound
	}
	r, err := store.New(tx).LockEggForShare(ctx, eggID)
	if db.IsNoRows(err) {
		return Egg{}, errNotFound
	}
	if err != nil {
		return Egg{}, err
	}
	return fromGetRow(store.GetEggRow(r))
}

// EnsureTestServerEgg returns the migrated test-server egg under a share
// lock, inserting it first if the database never had M1 servers (D30: a
// create with egg: halvo-test-server uses it).
func (s *Service) EnsureTestServerEgg(ctx context.Context, tx pgx.Tx) (Egg, error) {
	canon, err := format.Canonical(format.TestServer())
	if err != nil {
		return Egg{}, err
	}
	q := store.New(tx)
	n, err := q.InsertTestServerEgg(ctx, store.InsertTestServerEggParams{ID: TestServerEggID, Definition: canon, Now: s.Clock.Now()})
	if err != nil {
		return Egg{}, err
	}
	if n == 1 {
		for _, v := range format.TestServer().Variables {
			if err := q.InsertEggVariable(ctx, store.InsertEggVariableParams{EggID: TestServerEggID, EnvName: v.EnvName}); err != nil {
				return Egg{}, err
			}
		}
	}
	return s.LockForShare(ctx, tx, TestServerEggID)
}

func (s *Service) withCount(ctx context.Context, dbtx db.DBTX, e Egg) (Egg, error) {
	// SPEC-0014 D35 (TASK-0136): the re-import warning of an egg whose
	// earlier import may have dropped ini, xml or toml config files.
	var reimport bool
	if err := dbtx.QueryRow(ctx, `SELECT parser_reimport FROM eggs.eggs WHERE id = $1`, e.ID).Scan(&reimport); err != nil && !db.IsNoRows(err) {
		return Egg{}, err
	}
	e.ImportWarnings = []string{}
	if reimport {
		e.ImportWarnings = append(e.ImportWarnings, ImportWarningParserReimport)
	}
	icons, err := s.IconTimes(ctx, dbtx, []string{e.ID})
	if err != nil {
		return Egg{}, err
	}
	if t, ok := icons[e.ID]; ok {
		e.IconUpdatedAt = &t
	}
	checks, err := s.updateChecks(ctx, dbtx, []string{e.ID})
	if err != nil {
		return Egg{}, err
	}
	e.UpdateCheck = checks[e.ID]
	if s.servers == nil {
		return e, nil
	}
	counts, err := s.servers.CountServers(ctx, dbtx, []string{e.ID})
	if err != nil {
		return Egg{}, err
	}
	e.ServerCount = counts[e.ID]
	return e, nil
}

// List returns egg summaries after the cursor (admin.eggs.read).
func (s *Service) List(ctx context.Context, subj authz.Subject, after string, limit int) ([]Summary, bool, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsRead); err != nil {
		return nil, false, err
	}
	rows, err := store.New(s.Pool).ListEggs(ctx, store.ListEggsParams{After: after, Max: int32(limit + 1)}) //nolint:gosec // limit ≤ 100
	if err != nil {
		return nil, false, err
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	idList := make([]string, 0, len(rows))
	for _, r := range rows {
		idList = append(idList, r.ID)
	}
	counts := map[string]int64{}
	if s.servers != nil && len(idList) > 0 {
		if counts, err = s.servers.CountServers(ctx, s.Pool, idList); err != nil {
			return nil, false, err
		}
	}
	icons, err := s.IconTimes(ctx, s.Pool, idList)
	if err != nil {
		return nil, false, err
	}
	checks, err := s.updateChecks(ctx, s.Pool, idList)
	if err != nil {
		return nil, false, err
	}
	modeRows, err := store.New(s.Pool).EggStartupModes(ctx, idList)
	if err != nil {
		return nil, false, err
	}
	modes := make(map[string]string, len(modeRows))
	for _, r := range modeRows {
		modes[r.ID] = r.StartupMode
	}
	out := make([]Summary, 0, len(rows))
	for _, r := range rows {
		var tags []string
		if err := json.Unmarshal(r.Tags, &tags); err != nil || tags == nil {
			tags = []string{}
		}
		sum := Summary{ID: r.ID, Version: r.Version, Name: r.Name, Tags: tags, ImageCount: r.ImageCount,
			ServerCount: counts[r.ID], SourceFormat: r.SourceFormat, UpdatedAt: r.UpdatedAt, UpdateCheck: checks[r.ID]}
		if t, ok := icons[r.ID]; ok {
			sum.IconUpdatedAt = &t
		}
		if mode, ok := modes[r.ID]; ok {
			sum.StartupMode = &mode
		}
		out = append(out, sum)
	}
	return out, more, nil
}

// Get returns an egg with its definition (admin.eggs.read).
func (s *Service) Get(ctx context.Context, subj authz.Subject, eggID string) (Egg, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsRead); err != nil {
		return Egg{}, err
	}
	e, err := s.Load(ctx, s.Pool, eggID)
	if err != nil {
		return Egg{}, err
	}
	return s.withCount(ctx, s.Pool, e)
}

// MaxEggsPerRead bounds GetMany: a definition can be large.
const MaxEggsPerRead = 100

// GetMany reads eggs with their definitions (admin.eggs.read), by ID, in one
// statement; at most MaxEggsPerRead at once, else 422 (TASK-0529). An egg that
// does not exist is left out. The warnings, the picture and the update marker of Get
// are not read.
func (s *Service) GetMany(ctx context.Context, subj authz.Subject, eggIDs []string) (map[string]Egg, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsRead); err != nil {
		return nil, err
	}
	eggIDs = slices.Compact(slices.Sorted(slices.Values(eggIDs)))
	if len(eggIDs) > MaxEggsPerRead {
		return nil, problem.Validation(problem.Field("/egg_ids", apierrors.ValidationFailed))
	}
	rows, err := store.New(s.Pool).GetEggs(ctx, eggIDs)
	if err != nil {
		return nil, fmt.Errorf("eggs: read eggs: %w", err)
	}
	counts := map[string]int64{}
	if s.servers != nil && len(rows) > 0 {
		if counts, err = s.servers.CountServers(ctx, s.Pool, eggIDs); err != nil {
			return nil, err
		}
	}
	out := make(map[string]Egg, len(rows))
	for _, r := range rows {
		e, err := fromGetRow(store.GetEggRow(r))
		if err != nil {
			return nil, err
		}
		e.ServerCount = counts[e.ID]
		out[e.ID] = e
	}
	return out, nil
}

// invalid is the 422 of a definition that fails the validator.
func invalid(errs []problem.FieldError) error {
	return problem.Validation(format.WithPrefix("/definition", errs)...)
}

func (s *Service) insert(ctx context.Context, tx pgx.Tx, def format.Definition, src *Source) (Egg, error) {
	canon, err := format.Canonical(def)
	if err != nil {
		return Egg{}, err
	}
	now := s.Clock.Now()
	e := Egg{ID: ids.New(ids.Egg), Version: 1, Definition: def, Source: src, CreatedAt: now, UpdatedAt: now}
	p := store.InsertEggParams{ID: e.ID, Definition: canon, Now: now}
	if src != nil {
		p.SourceFormat, p.SourceUuid, p.SourceUpdateUrl = &src.Format, src.SourceUUID, src.UpdateURL
		p.SourceSha256, p.SourceImportedAt, p.SourceDefinitionSha256 = &src.SHA256, &src.ImportedAt, src.definitionSHA256
	}
	q := store.New(tx)
	if err := q.InsertEgg(ctx, p); err != nil {
		if isUnique(err) {
			return Egg{}, problem.New(apierrors.Conflict, "An egg with this source UUID exists already.")
		}
		return Egg{}, err
	}
	for _, v := range def.Variables {
		if err := q.InsertEggVariable(ctx, store.InsertEggVariableParams{EggID: e.ID, EnvName: v.EnvName}); err != nil {
			return Egg{}, err
		}
	}
	return e, nil
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// Create stores a new egg from a definition (admin.eggs.manage).
func (s *Service) Create(ctx context.Context, subj authz.Subject, def format.Definition) (Egg, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsManage); err != nil {
		return Egg{}, err
	}
	if errs := format.Validate(def); len(errs) > 0 {
		return Egg{}, invalid(errs)
	}
	var e Egg
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var err error
		if e, err = s.insert(ctx, tx, def, nil); err != nil {
			return err
		}
		if err := s.record(ctx, tx, subj, genactivity.AdminEggCreate, map[string]any{"name": def.Name}, e.ID); err != nil {
			return err
		}
		return s.hook(ctx, tx)
	})
	return e, err
}

// Duplicate stores a copy of an egg's definition under a new name
// (admin.eggs.manage, TASK-0569): an independent egg at version 1 without
// servers, import source or export UUID. It keeps the icon.
func (s *Service) Duplicate(ctx context.Context, subj authz.Subject, eggID, name string) (Egg, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsManage); err != nil {
		return Egg{}, err
	}
	var out Egg
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		src, err := s.LockForShare(ctx, tx, eggID)
		if err != nil {
			return err
		}
		def := src.Definition.Clone()
		def.Name = name
		// The stored definition is valid, so only the name can fail: by its
		// own rule, or by growing the definition over its size bound.
		for _, e := range format.Validate(def) {
			if e.Pointer == "/name" || e.Pointer == "" {
				return problem.Validation(problem.Field("/name", apierrors.ValidationFailed))
			}
		}
		if out, err = s.insert(ctx, tx, def, nil); err != nil {
			return err
		}
		if err := store.New(tx).CopyEggImportWarning(ctx, store.CopyEggImportWarningParams{ID: out.ID, OriginalID: src.ID}); err != nil {
			return err
		}
		if err := store.New(tx).CopyEggIcon(ctx, store.CopyEggIconParams{ID: out.ID, OriginalID: src.ID, Now: out.CreatedAt}); err != nil {
			return err
		}
		if err := s.record(ctx, tx, subj, genactivity.AdminEggDuplicate, map[string]any{"name": name}, out.ID); err != nil {
			return err
		}
		if out, err = s.withCount(ctx, tx, out); err != nil {
			return err
		}
		return s.hook(ctx, tx)
	})
	return out, err
}

// Export renders an egg as an export file (admin.eggs.read, ADR-0048 §1) and
// returns it with the egg's name. It is a read for the audit log; it only
// stores the export UUID of an egg without a source UUID, once.
func (s *Service) Export(ctx context.Context, subj authz.Subject, eggID string, opt export.Options, encoding string) ([]byte, string, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsRead); err != nil {
		return nil, "", err
	}
	e, uuid, err := loadForExport(ctx, s.Pool, eggID)
	if err == nil && uuid == "" {
		e, uuid, err = s.firstExport(ctx, eggID)
	}
	if err != nil {
		return nil, "", err
	}
	in, err := s.exportInput(ctx, e)
	if err != nil {
		return nil, "", err
	}
	in.UUID, in.ExportedAt = uuid, s.Clock.Now()
	data, err := export.File(in, opt, encoding)
	return data, e.Definition.Name, err
}

// exportInput is what the file and the report have in common.
func (s *Service) exportInput(ctx context.Context, e Egg) (export.Input, error) {
	in := export.Input{Definition: e.Definition}
	var err error
	if in.Icon, err = s.iconDataURI(ctx, e.ID); err != nil {
		return export.Input{}, err
	}
	if e.Source != nil && e.Source.UpdateURL != nil {
		// A URL with user info is a credential, and no import can fetch it.
		if in.UpdateURLDropped = !ValidURL(*e.Source.UpdateURL); !in.UpdateURLDropped {
			in.UpdateURL = e.Source.UpdateURL
		}
	}
	return in, nil
}

// loadForExport reads an egg and the UUID of its export files (the imported
// source_uuid, else the one of its first export, else "") as one state.
func loadForExport(ctx context.Context, dbtx db.DBTX, eggID string) (Egg, string, error) {
	if !ids.Valid(ids.Egg, eggID) {
		return Egg{}, "", errNotFound
	}
	r, err := store.New(dbtx).EggForExport(ctx, eggID)
	if db.IsNoRows(err) {
		return Egg{}, "", errNotFound
	}
	if err != nil {
		return Egg{}, "", err
	}
	e, err := fromRow(r.ID, r.Version, r.Definition, r.SourceFormat, r.SourceUuid, r.SourceUpdateUrl, r.SourceSha256, r.SourceImportedAt, r.CreatedAt, r.UpdatedAt)
	switch {
	case r.SourceUuid != nil:
		return e, *r.SourceUuid, err
	case r.ExportUuid != nil:
		return e, *r.ExportUuid, err
	}
	return e, "", err
}

// firstExport stores a random version 4 UUID for an egg without one. It
// reads the egg again under the row lock, so concurrent first exports agree
// and an import that committed meanwhile gives its definition and its UUID.
func (s *Service) firstExport(ctx context.Context, eggID string) (e Egg, uuid string, err error) {
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := s.lockExclusive(ctx, tx, eggID); err != nil {
			return err
		}
		if e, uuid, err = loadForExport(ctx, tx, eggID); err != nil || uuid != "" {
			return err
		}
		var b [16]byte
		_, _ = rand.Read(b[:]) // never fails
		b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
		uuid = fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
		return store.New(tx).SetEggExportUUID(ctx, store.SetEggExportUUIDParams{ID: eggID, ExportUuid: uuid})
	})
	return e, uuid, err
}

// ExportReport lists what Export with opt leaves out (admin.eggs.read).
func (s *Service) ExportReport(ctx context.Context, subj authz.Subject, eggID string, opt export.Options) (export.Report, error) {
	e, err := s.Get(ctx, subj, eggID)
	if err != nil {
		return export.Report{}, err
	}
	in, err := s.exportInput(ctx, e)
	if err != nil {
		return export.Report{}, err
	}
	return export.ReportOf(in, opt), nil
}

func (s *Service) at(name string) {
	if fn := s.point.Load(); fn != nil && *fn != nil {
		(*fn)(name)
	}
}

func (s *Service) hook(ctx context.Context, tx pgx.Tx) error {
	if fn := s.beforeCommit.Load(); fn != nil && *fn != nil {
		return (*fn)(ctx, tx)
	}
	return nil
}

// replace applies a new definition to a locked egg: D17 on its servers,
// the variable rows, the version increment (§ Behavior 4).
func (s *Service) replace(ctx context.Context, tx pgx.Tx, e Egg, def format.Definition) (Egg, error) {
	canon, err := format.Canonical(def)
	if err != nil {
		return Egg{}, err
	}
	q := store.New(tx)
	keep := make([]string, 0, len(def.Variables))
	for _, v := range def.Variables {
		keep = append(keep, v.EnvName)
		if err := q.InsertEggVariable(ctx, store.InsertEggVariableParams{EggID: e.ID, EnvName: v.EnvName}); err != nil {
			return Egg{}, err
		}
	}
	if s.servers == nil {
		return Egg{}, errors.New("eggs: servers module not wired")
	}
	if err := s.servers.ApplyEggUpdate(ctx, tx, e.ID, e.Definition, def); err != nil {
		return Egg{}, err
	}
	if err := q.DeleteEggVariablesExcept(ctx, store.DeleteEggVariablesExceptParams{EggID: e.ID, Keep: keep}); err != nil {
		return Egg{}, err
	}
	now := s.Clock.Now()
	if err := q.UpdateEgg(ctx, store.UpdateEggParams{ID: e.ID, Definition: canon, Now: now}); err != nil {
		return Egg{}, err
	}
	e.Version++
	e.Definition = def
	e.UpdatedAt = now
	return e, nil
}

// lock locks the egg row FOR NO KEY UPDATE for a change of the egg. It
// excludes every other change, a deletion and every reader of the definition
// (FOR SHARE), but not the FOR KEY SHARE of a foreign key: an egg update waits
// for the servers of the egg, and a transaction that holds one of them reaches
// the egg through its foreign key when it updates the server a second time
// (lock order, internal/panel/doc.go).
func (s *Service) lock(ctx context.Context, tx pgx.Tx, eggID string) (Egg, error) {
	if !ids.Valid(ids.Egg, eggID) {
		return Egg{}, errNotFound
	}
	r, err := store.New(tx).LockEgg(ctx, eggID)
	return lockedEgg(store.GetEggRow(r), err)
}

// lockExclusive locks the egg row FOR UPDATE, which excludes foreign keys too:
// only to delete the egg or set its export UUID, a unique key. Its holder
// never waits for a server row.
func (s *Service) lockExclusive(ctx context.Context, tx pgx.Tx, eggID string) (Egg, error) {
	if !ids.Valid(ids.Egg, eggID) {
		return Egg{}, errNotFound
	}
	r, err := store.New(tx).LockEggExclusive(ctx, eggID)
	return lockedEgg(store.GetEggRow(r), err)
}

func lockedEgg(r store.GetEggRow, err error) (Egg, error) {
	if db.IsNoRows(err) {
		return Egg{}, errNotFound
	}
	if err != nil {
		return Egg{}, err
	}
	return fromGetRow(r)
}

var errVersion = problem.New(apierrors.Conflict, "The egg was changed in the meantime; reload it.")

// changed is the changed list of an admin:egg.update event: fields, and
// startup_mode if the update moves the egg into or out of shell mode, so the
// log shows who let its startup lines reach a shell (SPEC-0002 D63).
func changed(before, after format.Definition, fields ...string) []string {
	if before.Shell() != after.Shell() {
		fields = append(fields, "startup_mode")
	}
	return fields
}

// Update replaces the definition of an egg (admin.eggs.manage): the version
// must match; the version increments; D17 applies to its servers in the
// same transaction under the egg row lock.
func (s *Service) Update(ctx context.Context, subj authz.Subject, eggID string, expected int64, def format.Definition) (Egg, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsManage); err != nil {
		return Egg{}, err
	}
	if errs := format.Validate(def); len(errs) > 0 {
		// The transaction refuses the update if another version is stored then.
		if stored, err := s.Load(ctx, s.Pool, eggID); err == nil && stored.Version == expected {
			errs = format.ValidateUpdate(def, stored.Definition)
		}
		if len(errs) > 0 {
			return Egg{}, invalid(errs)
		}
	}
	var out Egg
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		e, err := s.lock(ctx, tx, eggID)
		if err != nil {
			return err
		}
		if e.Version != expected {
			return errVersion
		}
		before, err := format.Canonical(e.Definition)
		if err != nil {
			return err
		}
		if out, err = s.replace(ctx, tx, e, def); err != nil {
			return err
		}
		// D3 (review N1): an update with the stored definition records
		// nothing; the definition is the only field the update writes.
		after, err := format.Canonical(def)
		if err != nil {
			return err
		}
		if !bytes.Equal(before, after) {
			if err := s.record(ctx, tx, subj, genactivity.AdminEggUpdate, map[string]any{"changed": changed(e.Definition, def, "definition")}, e.ID); err != nil {
				return err
			}
			if err := store.New(tx).ResetNewerEggUpdateCheck(ctx, e.ID); err != nil {
				return err
			}
		}
		if out, err = s.withCount(ctx, tx, out); err != nil {
			return err
		}
		return s.hook(ctx, tx)
	})
	return out, err
}

// Delete removes an egg without servers (admin.eggs.manage).
func (s *Service) Delete(ctx context.Context, subj authz.Subject, eggID string) error {
	if err := s.check(ctx, subj, permissions.AdminEggsManage); err != nil {
		return err
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		e, err := s.lockExclusive(ctx, tx, eggID)
		if err != nil {
			return err
		}
		if e, err = s.withCount(ctx, tx, e); err != nil {
			return err
		}
		if e.ServerCount > 0 {
			return problem.New(apierrors.EggInUse, "Servers use this egg.")
		}
		s.at("delete:egg-locked")
		// The FK action of import_previews.match_egg_id (SET NULL) runs
		// after the egg row lock: egg before preview (doc.go).
		if err := store.New(tx).DeleteEgg(ctx, e.ID); err != nil {
			return err
		}
		if err := s.record(ctx, tx, subj, genactivity.AdminEggDelete, map[string]any{"name": e.Definition.Name}, e.ID); err != nil {
			return err
		}
		return s.hook(ctx, tx)
	})
}

// ImportInput is a validated EggImportRequest: the source text, or the URL to
// fetch it from, and the egg that the source inherits from, if any.
type ImportInput struct {
	Content     []byte
	URL         string
	ParentEggID string
}

// ImportContent is Import of a source text without a parent.
func (s *Service) ImportContent(ctx context.Context, subj authz.Subject, content []byte) (Preview, error) {
	return s.Import(ctx, subj, ImportInput{Content: content})
}

// Import creates a preview from a source (admin.eggs.manage); a URL is fetched
// through safehttp (D27).
func (s *Service) Import(ctx context.Context, subj authz.Subject, in ImportInput) (Preview, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsManage); err != nil {
		return Preview{}, err
	}
	if in.ParentEggID != "" { // the preview shows parts of the parent (S-01)
		if err := s.check(ctx, subj, permissions.AdminEggsRead); err != nil {
			return Preview{}, err
		}
	}
	if err := s.rate(ctx, subj); err != nil {
		return Preview{}, err
	}
	var parent *Egg
	if in.ParentEggID != "" {
		e, err := s.Load(ctx, s.Pool, in.ParentEggID)
		if problem.CodeOf(err) == apierrors.NotFound {
			return Preview{}, errParent
		}
		if err != nil {
			return Preview{}, err
		}
		parent = &e
	}
	data := in.Content
	if in.URL != "" {
		var err error
		if data, err = s.fetch(ctx, in.URL); err != nil {
			return Preview{}, err
		}
	}
	return s.preview(ctx, subj, data, parent, nil)
}

// errParent refuses a parent egg that does not exist or that the source itself
// would replace: an egg cannot inherit from itself.
var errParent = problem.Validation(problem.Field("/parent_egg_id", apierrors.ValidationFailed))

// Refresh fetches the stored update_url of an egg and creates a preview
// that matches this egg (§ Behavior 3.7).
func (s *Service) Refresh(ctx context.Context, subj authz.Subject, eggID string) (Preview, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsManage); err != nil {
		return Preview{}, err
	}
	e, err := s.Load(ctx, s.Pool, eggID)
	if err != nil {
		return Preview{}, err
	}
	updateURL := e.updateURL()
	if updateURL == "" {
		return Preview{}, problem.New(apierrors.Conflict, "The egg has no update URL.")
	}
	if err := s.rate(ctx, subj); err != nil {
		return Preview{}, err
	}
	data, err := s.fetch(ctx, updateURL)
	if err != nil {
		return Preview{}, err
	}
	return s.preview(ctx, subj, data, nil, &Match{EggID: e.ID, Version: e.Version})
}

// rate is the per-user import limit (S-09: the key is the user, never
// global).
func (s *Service) rate(ctx context.Context, subj authz.Subject) error {
	return allow(ctx, s.limiter, subj)
}

func allow(ctx context.Context, l *ratelimit.Limiter, subj authz.Subject) error {
	ok, retry, err := l.Allow(ctx, subj.UserID)
	if err != nil {
		return err
	}
	if !ok {
		return problem.RateLimited(retry)
	}
	return nil
}

var errFetch = problem.New(apierrors.EggFetchFailed, "The egg could not be fetched from the URL.")

// ValidURL checks an import URL: https, at most 2048 bytes, a host, no user
// info.
func ValidURL(raw string) bool {
	if len(raw) > MaxURLBytes || !format.ValidValueText(raw) {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

// fetch runs one URL fetch outside any transaction: https only, ≤ 3
// redirects rechecked per hop (the client), 20 s in total, ≤ 2 MiB. The URL
// is never logged (it may carry a token, AC-43).
func (s *Service) fetch(ctx context.Context, raw string) ([]byte, error) {
	if !ValidURL(raw) || s.Fetcher == nil {
		return nil, errFetch // http, user info or no host: never contacted
	}
	ctx, cancel := context.WithTimeout(ctx, s.FetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, errFetch
	}
	req.Header.Set("Accept", "application/json, application/yaml, text/plain")
	res, err := s.Fetcher.Do(req)
	if err != nil {
		s.Logger.InfoContext(ctx, "egg URL fetch failed")
		return nil, errFetch
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		s.Logger.InfoContext(ctx, "egg URL fetch failed", "status", res.StatusCode)
		return nil, errFetch
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, MaxFetchBytes+1))
	if err != nil || len(data) > MaxFetchBytes {
		s.Logger.InfoContext(ctx, "egg URL fetch failed: body unreadable or over the bound", "max", units.Bound(MaxFetchBytes))
		return nil, errFetch
	}
	return data, nil
}

// translate runs the importer on a fetched or uploaded source; parent is the
// egg it inherits from, or nil.
func (s *Service) translate(ctx context.Context, data []byte, parent *Egg) (importer.Result, error) {
	opt := importer.Options{Now: s.Clock.Now}
	if parent != nil {
		opt.Parent = &parent.Definition
	}
	res, err := importer.ImportContext(ctx, data, opt)
	if se, ok := errors.AsType[*importer.SourceError](err); ok {
		return importer.Result{}, problem.New(apierrors.EggSourceInvalid, se.Detail)
	}
	return res, err
}

type storedIssue struct {
	Severity      string  `json:"severity"`
	Code          string  `json:"code"`
	SourcePointer *string `json:"source_pointer"`
	TargetPointer *string `json:"target_pointer"`
	Detail        string  `json:"detail"`
}

// preview runs the importer and stores the preview under the per-user
// quota (D26: ≤ 20 open, checked under a row lock on the user, S-11).
func (s *Service) preview(ctx context.Context, subj authz.Subject, data []byte, parent *Egg, match *Match) (Preview, error) {
	res, err := s.translate(ctx, data, parent)
	if err != nil {
		return Preview{}, err
	}
	now := s.Clock.Now()
	p := Preview{
		ID: ids.New(ids.EggImport), Format: res.Format, Encoding: res.Encoding, SHA256: res.SHA256,
		SourceUUID: res.SourceUUID, UpdateURL: res.UpdateURL, Definition: res.Definition, Issues: res.Issues,
		Truncated: res.Truncated, ErrorCount: res.ErrorCount, WarningCount: res.WarningCount, Match: match,
		ExpiresAt: now.Add(PreviewTTL),
	}
	var canon []byte
	if p.Definition != nil {
		if canon, err = format.Canonical(*p.Definition); err != nil {
			return Preview{}, err
		}
	}
	issues := make([]storedIssue, 0, len(p.Issues))
	for _, i := range p.Issues {
		issues = append(issues, storedIssue(i))
	}
	issueJSON, err := json.Marshal(issues)
	if err != nil {
		return Preview{}, err
	}
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		// Lock order (doc.go): the matched egg (FOR SHARE) before the preview
		// and the quota row. A deleted egg leaves the preview without a match.
		matchID := ""
		switch {
		case match != nil:
			matchID = match.EggID
		case p.SourceUUID != nil:
			m, err := q.EggBySourceUUID(ctx, *p.SourceUUID)
			switch {
			case err == nil:
				matchID = m.ID
			case !db.IsNoRows(err):
				return err
			}
		}
		if parent != nil && matchID == parent.ID {
			return errParent
		}
		p.Match = nil
		if matchID != "" {
			m, err := q.LockEggVersionForShare(ctx, matchID)
			switch {
			case err == nil:
				p.Match = &Match{EggID: m.ID, Version: m.Version}
			case !db.IsNoRows(err):
				return err
			}
		}
		s.at("preview:egg-locked")
		ip := store.InsertPreviewParams{
			ID: p.ID, CreatedBy: subj.UserID, Format: p.Format, Encoding: p.Encoding, Sha256: p.SHA256,
			SourceUuid: p.SourceUUID, UpdateUrl: p.UpdateURL, Definition: canon, Issues: issueJSON,
			IssuesTruncated: p.Truncated, ErrorCount: int32(p.ErrorCount), WarningCount: int32(p.WarningCount), //nolint:gosec // counts are bounded by the source size
			ExpiresAt: p.ExpiresAt, CreatedAt: now,
		}
		if p.Match != nil {
			ip.MatchEggID, ip.MatchVersion = &p.Match.EggID, &p.Match.Version
		}
		// The preview comes before the quota row: its foreign key locks the
		// user, and the deletion of the account holds the user when it reaches
		// the quota row. The count under the lock includes the new preview.
		if err := q.InsertPreview(ctx, ip); err != nil {
			return err
		}
		if err := q.EnsureQuotaRow(ctx, subj.UserID); err != nil {
			return err
		}
		if _, err := q.LockQuotaRow(ctx, subj.UserID); err != nil {
			return err
		}
		open, err := q.CountOpenPreviews(ctx, store.CountOpenPreviewsParams{UserID: subj.UserID, Now: now})
		if err != nil {
			return err
		}
		if open > MaxOpenPreviews {
			return problem.RateLimited(PreviewTTL)
		}
		// SPEC-0008 D5, D56: a refresh (match given) records
		// admin:egg.refresh of the egg; an import preview records
		// admin:egg.import with the parsed name and the matched egg, if
		// any. The confirmation is admin:egg.create or admin:egg.update.
		if match != nil {
			if err := s.record(ctx, tx, subj, genactivity.AdminEggRefresh, map[string]any{}, match.EggID); err != nil {
				return err
			}
		} else {
			name, egg := "", ""
			if p.Definition != nil {
				name = p.Definition.Name
			}
			if p.Match != nil {
				egg = p.Match.EggID
			}
			if err := s.record(ctx, tx, subj, genactivity.AdminEggImport, map[string]any{"name": name}, egg); err != nil {
				return err
			}
		}
		return s.hook(ctx, tx)
	})
	if err != nil {
		return Preview{}, err
	}
	return p, nil
}

func previewFromRow(r store.EggsImportPreview) (Preview, error) {
	p := Preview{ID: r.ID, Format: r.Format, Encoding: r.Encoding, SHA256: r.Sha256, SourceUUID: r.SourceUuid,
		UpdateURL: r.UpdateUrl, Truncated: r.IssuesTruncated, ErrorCount: int(r.ErrorCount),
		WarningCount: int(r.WarningCount), ExpiresAt: r.ExpiresAt}
	if len(r.Definition) > 0 {
		d, err := format.ParseCanonical(r.Definition)
		if err != nil {
			return Preview{}, err
		}
		p.Definition = &d
	}
	var issues []storedIssue
	if err := json.Unmarshal(r.Issues, &issues); err != nil {
		return Preview{}, err
	}
	p.Issues = make([]importer.Issue, 0, len(issues))
	for _, i := range issues {
		p.Issues = append(p.Issues, importer.Issue(i))
	}
	if r.MatchEggID != nil && r.MatchVersion != nil {
		p.Match = &Match{EggID: *r.MatchEggID, Version: *r.MatchVersion}
	}
	return p, nil
}

var errPreviewNotFound = problem.New(apierrors.NotFound, "The import preview does not exist or has expired.")

// GetImport returns the caller's own unexpired preview (admin.eggs.manage).
func (s *Service) GetImport(ctx context.Context, subj authz.Subject, id string) (Preview, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsManage); err != nil {
		return Preview{}, err
	}
	if !ids.Valid(ids.EggImport, id) {
		return Preview{}, errPreviewNotFound
	}
	r, err := store.New(s.Pool).GetPreview(ctx, store.GetPreviewParams{ID: id, CreatedBy: subj.UserID, Now: s.Clock.Now()})
	if db.IsNoRows(err) {
		return Preview{}, errPreviewNotFound
	}
	if err != nil {
		return Preview{}, err
	}
	return previewFromRow(r)
}

// DiscardImport deletes a preview of the caller that nobody will confirm, so
// that it does not count against MaxOpenPreviews until it expires. One that
// does not exist is no error.
func (s *Service) DiscardImport(ctx context.Context, subj authz.Subject, id string) error {
	if err := s.check(ctx, subj, permissions.AdminEggsManage); err != nil {
		return err
	}
	if err := store.New(s.Pool).DiscardPreview(ctx, store.DiscardPreviewParams{ID: id, CreatedBy: subj.UserID}); err != nil {
		return fmt.Errorf("eggs: discard import: %w", err)
	}
	return nil
}

// ConfirmInput is a validated EggImportConfirmRequest.
type ConfirmInput struct {
	TargetEggID     *string
	ExpectedVersion *int64
	Definition      *format.Definition
}

// Confirm saves exactly the previewed definition (or the edited one, after
// validation) without fetching again, and deletes the preview in the same
// transaction (§ Behavior 3.6). created reports a new egg.
func (s *Service) Confirm(ctx context.Context, subj authz.Subject, id string, in ConfirmInput) (Egg, bool, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsManage); err != nil {
		return Egg{}, false, err
	}
	if !ids.Valid(ids.EggImport, id) {
		return Egg{}, false, errPreviewNotFound
	}
	if in.Definition != nil {
		if errs := format.Validate(*in.Definition); len(errs) > 0 {
			return Egg{}, false, invalid(errs)
		}
	}
	var out Egg
	created := false
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		// Lock order (doc.go): the target egg, its servers, the preview. The
		// preview is read without a lock to find its target, the egg and its
		// servers are locked, then the preview is locked and revalidated.
		r0, err := q.GetPreview(ctx, store.GetPreviewParams{ID: id, CreatedBy: subj.UserID, Now: s.Clock.Now()})
		if db.IsNoRows(err) {
			return errPreviewNotFound
		}
		if err != nil {
			return err
		}
		target, fromMatch := in.TargetEggID, false
		if target == nil && r0.MatchEggID != nil {
			target, fromMatch = r0.MatchEggID, true
		}
		var e Egg
		haveEgg := false
		if target != nil {
			e, err = s.lock(ctx, tx, *target)
			switch {
			case errors.Is(err, errNotFound) && fromMatch:
				// The matched egg was deleted since the preview: create one.
			case err != nil:
				return err
			default:
				haveEgg = true
			}
		}
		s.at("confirm:egg-locked")
		// The deletion of the caller's account holds the servers of its
		// memberships when it reaches the preview.
		if haveEgg && s.servers != nil {
			if err := s.servers.LockServersOfEgg(ctx, tx, e.ID); err != nil {
				return err
			}
		}
		r, err := q.LockPreview(ctx, store.LockPreviewParams{ID: id, CreatedBy: subj.UserID, Now: s.Clock.Now()})
		if db.IsNoRows(err) {
			return errPreviewNotFound // confirmed or expired meanwhile
		}
		if err != nil {
			return err
		}
		p, err := previewFromRow(r)
		if err != nil {
			return err
		}
		// Only the matched egg's deletion changes the match (SET NULL), and
		// the egg lock excludes it; anything else is a changed preview.
		if fromMatch && haveEgg && (p.Match == nil || p.Match.EggID != e.ID) {
			return errVersion
		}
		def := in.Definition
		if def == nil {
			if p.ErrorCount > 0 || p.Definition == nil {
				return problem.New(apierrors.EggImportInvalid, "The preview has errors; confirm it with an edited definition.")
			}
			def = p.Definition
		}
		src := &Source{Format: p.Format, SourceUUID: p.SourceUUID, UpdateURL: p.UpdateURL, SHA256: p.SHA256, ImportedAt: s.Clock.Now()}
		if src.definitionSHA256, err = definitionHash(p.Definition); err != nil {
			return err
		}
		if !haveEgg {
			if out, err = s.insert(ctx, tx, *def, src); err != nil {
				return err
			}
			created = true
			if err := s.record(ctx, tx, subj, genactivity.AdminEggCreate, map[string]any{"name": def.Name}, out.ID); err != nil {
				return err
			}
		} else {
			if in.ExpectedVersion == nil || *in.ExpectedVersion != e.Version {
				return errVersion
			}
			if out, err = s.replace(ctx, tx, e, *def); err != nil {
				return err
			}
			if err := s.setSource(ctx, tx, out.ID, src); err != nil {
				return err
			}
			out.Source = src
			if err := s.record(ctx, tx, subj, genactivity.AdminEggUpdate, map[string]any{"changed": changed(e.Definition, *def, "definition", "source")}, out.ID); err != nil {
				return err
			}
		}
		if err := q.DeletePreview(ctx, p.ID); err != nil {
			return err
		}
		if out, err = s.withCount(ctx, tx, out); err != nil {
			return err
		}
		return s.hook(ctx, tx)
	})
	return out, created, err
}

var errSourceTaken = problem.New(apierrors.Conflict, "Another egg has this source UUID.")

func (s *Service) setSource(ctx context.Context, tx pgx.Tx, eggID string, src *Source) error {
	q := store.New(tx)
	if src.SourceUUID != nil {
		// The constraints do not compare source_uuid with export_uuid. A
		// plain read is enough: an export UUID is random and leaves the panel
		// only in a file, after the transaction that stored it committed. So
		// a preview that names it is newer, and this statement sees the row.
		// For the same reason insert needs no check: the preview of such a
		// file matches the egg, and creates one only if that egg is gone.
		taken, err := q.OtherEggExportsUUID(ctx, store.OtherEggExportsUUIDParams{Uuid: *src.SourceUUID, EggID: eggID})
		if err != nil {
			return err
		}
		if taken {
			return errSourceTaken
		}
	}
	err := q.UpdateEggSource(ctx, store.UpdateEggSourceParams{
		ID: eggID, SourceFormat: &src.Format, SourceUuid: src.SourceUUID, SourceUpdateUrl: src.UpdateURL,
		SourceSha256: &src.SHA256, SourceImportedAt: &src.ImportedAt, SourceDefinitionSha256: src.definitionSHA256,
	})
	if isUnique(err) {
		return errSourceTaken
	}
	if err != nil {
		return err
	}
	if err := q.ResetEggUpdateCheck(ctx, eggID); err != nil {
		return err
	}
	// SPEC-0014 D35: an import maps ini, xml and toml, so it ends the
	// re-import warning.
	_, err = tx.Exec(ctx, `UPDATE eggs.eggs SET parser_reimport = false WHERE id = $1`, eggID)
	return err
}

// updateURL is the source URL of an egg, "" without one.
func (e Egg) updateURL() string {
	if e.Source == nil || e.Source.UpdateURL == nil {
		return ""
	}
	return *e.Source.UpdateURL
}

// updateChecks returns the update marker of each egg in one statement; an egg
// without a source URL or before its first check is absent.
func (s *Service) updateChecks(ctx context.Context, dbtx db.DBTX, eggIDs []string) (map[string]UpdateCheck, error) {
	rows, err := store.New(dbtx).EggUpdateChecks(ctx, eggIDs)
	if err != nil {
		return nil, fmt.Errorf("eggs: update checks: %w", err)
	}
	out := make(map[string]UpdateCheck, len(rows))
	for _, r := range rows {
		at := r.CheckedAt.UTC()
		out[r.ID] = UpdateCheck{UpdateCheckedAt: &at, UpdateAvailable: r.UpdateAvailable}
	}
	return out, nil
}

// definitionHash is the SHA-256 of the canonical form of d, nil without one.
func definitionHash(d *format.Definition) (*string, error) {
	if d == nil {
		return nil, nil
	}
	canon, err := format.Canonical(*d)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(canon)
	h := hex.EncodeToString(sum[:])
	return &h, nil
}

// upstream is what the source URL of an egg serves now.
type upstream struct {
	importer.Result
	definitionSHA256 *string
	// differs: the definition is not the stored one.
	differs bool
	// newer: the source gives another definition than at the import. An egg
	// that an admin edited differs from an unchanged source, but there is no
	// newer version of it, also when the source is only exported again.
	newer bool
}

// upstream fetches and translates the source of e, outside any transaction.
func (s *Service) upstream(ctx context.Context, e Egg) (upstream, error) {
	data, err := s.fetch(ctx, e.updateURL())
	if err != nil {
		return upstream{}, err
	}
	res, err := s.translate(ctx, data, nil)
	if err != nil {
		return upstream{}, err
	}
	u := upstream{Result: res, differs: true}
	if u.definitionSHA256, err = definitionHash(res.Definition); err != nil || u.definitionSHA256 == nil {
		return u, err
	}
	stored, err := definitionHash(&e.Definition)
	if err != nil {
		return upstream{}, err
	}
	u.differs = *stored != *u.definitionSHA256
	// The hash of the import is one of the panel version that stored it. A
	// later version may read or write the same source differently, so the hash
	// decides only when nothing else does: neither an egg that equals its
	// source nor a file that is still the imported one is newer, and mark
	// renews the hash of both.
	if !u.differs || res.SHA256 == e.Source.SHA256 {
		return u, nil
	}
	imported, err := store.New(s.Pool).EggSourceDefinitionSHA256(ctx, e.ID)
	if err != nil && !db.IsNoRows(err) {
		return upstream{}, err
	}
	// Without a hash (an egg from before 00129) nobody can tell an edit by
	// hand from a newer version: say that there is one.
	u.newer = imported == nil || *imported != *u.definitionSHA256
	return u, nil
}

// needsReview reports an update that only a confirmed preview may make: one
// with an import error, one that needs the parent of the egg, or one that
// changes who interprets the startup line or what the installer may write
// (SPEC-0002 D67, D68).
func (u upstream) needsReview(e Egg) bool {
	return u.ErrorCount > 0 || u.Definition == nil || u.needsParent(e) ||
		u.Definition.Shell() != e.Definition.Shell() || u.Definition.WritableInstaller() != e.Definition.WritableInstaller()
}

// mark stores the result of a check of e: err is why there is none. An egg
// that was changed since e was read stays as it is; e has no version if it
// could not be read.
func (s *Service) mark(ctx context.Context, e Egg, u upstream, err error) error {
	q, now := store.New(s.Pool), s.Clock.Now()
	if err != nil || u.Definition == nil {
		p := store.SetEggUpdateCheckFailedParams{ID: e.ID, Now: now}
		if e.Version > 0 {
			p.Version = &e.Version
		}
		return q.SetEggUpdateCheckFailed(ctx, p)
	}
	p := store.SetEggUpdateCheckParams{ID: e.ID, Version: e.Version, Available: u.newer, Now: now}
	if !u.newer {
		p.SourceDefinitionSha256 = u.definitionSHA256
	}
	_, err = q.SetEggUpdateCheck(ctx, p)
	return err
}

// CheckUpdates checks the eggs that are due for a newer version of their
// source (the periodic job): it only sets their update marker. A check without
// a result keeps the marker of the last one and counts as a check, whatever
// the reason: an egg that stayed due would keep the others from their turn.
func (s *Service) CheckUpdates(ctx context.Context) error {
	now := s.Clock.Now()
	due, err := store.New(s.Pool).EggsDueForUpdateCheck(ctx, store.EggsDueForUpdateCheckParams{
		CheckedBefore: now.Add(-UpdateCheckAfter), Now: now, Max: UpdateCheckBatch})
	if err != nil {
		return fmt.Errorf("eggs: due for an update check: %w", err)
	}
	var failed error
	for _, id := range due {
		c := s.candidate(ctx, id)
		if ctx.Err() != nil {
			return ctx.Err() // the panel stops: not a result of the source
		}
		if errors.Is(c.err, errNotFound) || c.egg.Version > 0 && c.egg.updateURL() == "" {
			continue // deleted or imported again meanwhile
		}
		if c.err != nil {
			code := problem.CodeOf(c.err)
			s.Logger.InfoContext(ctx, "egg update check failed", "egg_id", id, "error_code", code)
			if code == apierrors.Internal {
				failed = errors.Join(failed, fmt.Errorf("eggs: update check of %s: %w", id, c.err))
			}
		}
		if c.up.newer && c.up.needsParent(c.egg) {
			s.Logger.InfoContext(ctx, "egg update needs its parent egg", "egg_id", id)
		}
		if err := s.mark(ctx, c.egg, c.up, c.err); err != nil {
			return fmt.Errorf("eggs: update marker: %w", err)
		}
	}
	return failed
}

// UpdateOutcome is an EggBulkUpdateOutcome.
type UpdateOutcome string

// The outcomes of one egg in a bulk update.
const (
	OutcomeUpdated     UpdateOutcome = "updated"
	OutcomeUnchanged   UpdateOutcome = "unchanged"
	OutcomeNeedsReview UpdateOutcome = "needs_review"
	OutcomeFailed      UpdateOutcome = "failed"
)

// UpdateResult is the result of one egg in a bulk update.
type UpdateResult struct {
	EggID   string
	Outcome UpdateOutcome
	// Version is the egg's version afterwards, nil for an unknown egg.
	Version *int64
	// ErrorCode is set for OutcomeFailed.
	ErrorCode *apierrors.Code
}

// candidate is an egg with what its source serves, or why that is not known.
type candidate struct {
	egg Egg
	up  upstream
	err error
}

// candidate reads one egg and fetches its source. In a bulk update it runs in
// its own goroutine, so a panic must not end the panel; in the update check it
// must not keep the other eggs from theirs.
func (s *Service) candidate(ctx context.Context, eggID string) (c candidate) {
	defer func() {
		if p := recover(); p != nil {
			s.Logger.ErrorContext(ctx, "egg update panicked", "egg_id", eggID, "panic", fmt.Sprintf("%T", p), "stack", string(debug.Stack()))
			c.egg.ID, c.err = eggID, errors.New("eggs: update panicked")
		}
	}()
	c.egg, c.err = s.Load(ctx, s.Pool, eggID)
	c.egg.ID = eggID
	switch {
	case c.err != nil:
	case c.egg.updateURL() == "":
		c.err = problem.New(apierrors.ValidationFailed, "The egg has no update URL.")
	default:
		c.up, c.err = s.upstream(ctx, c.egg)
	}
	if c.err != nil && ctx.Err() != nil {
		c.err = errFetch // its time was over
	}
	return c
}

// UpdateFromSources updates each egg from its source URL (admin.eggs.manage):
// one transaction and one result per egg, in the order of eggIDs. An egg that
// fails does not stop the others. It returns an error only if it did nothing
// or the caller is gone.
func (s *Service) UpdateFromSources(ctx context.Context, subj authz.Subject, eggIDs []string) ([]UpdateResult, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsManage); err != nil {
		return nil, err
	}
	for range eggIDs {
		if err := allow(ctx, s.bulk, subj); err != nil {
			return nil, err
		}
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, s.BulkTimeout)
	deadline, _ := ctx.Deadline()
	fetchEnd := time.Now().Add(s.FetchTimeout)
	fetched := make([]chan candidate, len(eggIDs))
	for i := range fetched {
		fetched[i] = make(chan candidate, 1)
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	for range min(bulkFetches, len(eggIDs)) {
		wg.Go(func() {
			for i := next.Add(1) - 1; i < int64(len(eggIDs)); i = next.Add(1) - 1 {
				// An equal share of the time that is left, so sources that do
				// not answer cannot use up the time of the ones after them.
				rounds := (len(eggIDs) - int(i) + bulkFetches - 1) / bulkFetches
				fctx, done := context.WithTimeout(ctx, time.Until(fetchEnd)/time.Duration(rounds))
				fetched[i] <- s.candidate(fctx, eggIDs[i])
				done()
			}
		})
	}
	out := make([]UpdateResult, len(eggIDs))
	type waiting struct {
		index int
		candidate
	}
	var busy []waiting
	for i := range eggIDs {
		c := <-fetched[i]
		// An egg that waits for a busy server leaves time for the others.
		var late bool
		if out[i], late = s.apply(ctx, subj, c, time.Until(deadline)/time.Duration(len(eggIDs)-i)); late {
			busy = append(busy, waiting{i, c})
		}
		if err := caller.Err(); err != nil {
			return nil, err
		}
	}
	// What the others left is for the eggs whose share was too short.
	for i, w := range busy {
		if ctx.Err() != nil {
			break
		}
		out[w.index], _ = s.apply(ctx, subj, w.candidate, time.Until(deadline)/time.Duration(len(busy)-i))
	}
	if err := caller.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// bulkCode is the code of a failed egg in a bulk update. The contract lists
// what it can be; every other error is the panel's own, which the log explains
// and a later attempt may not have.
func bulkCode(err error) apierrors.Code {
	switch code := problem.CodeOf(err); code {
	case apierrors.EggFetchFailed, apierrors.EggSourceInvalid, apierrors.EggUpdateIncompatible, apierrors.ServerBusy,
		apierrors.Conflict, apierrors.NotFound, apierrors.ValidationFailed:
		return code
	}
	return apierrors.ServerBusy
}

// apply saves the update of one egg within budget, if there is one to save.
// late reports that the budget was too short and nothing was saved.
func (s *Service) apply(ctx context.Context, subj authz.Subject, c candidate, budget time.Duration) (r UpdateResult, late bool) {
	r = UpdateResult{EggID: c.egg.ID}
	if c.egg.Version > 0 {
		r.Version = &c.egg.Version
	}
	err := c.err
	switch {
	case err != nil:
	case !c.up.differs:
		r.Outcome = OutcomeUnchanged
	case c.up.needsReview(c.egg):
		r.Outcome = OutcomeNeedsReview
	default:
		sctx, cancel := context.WithTimeout(ctx, budget)
		defer cancel()
		var saved int64
		if saved, err = s.saveUpdate(sctx, subj, c.egg, c.up); err == nil {
			r.Outcome, r.Version = OutcomeUpdated, &saved
			return r, false // the transaction set the marker
		}
		late = sctx.Err() != nil
		if late && problem.CodeOf(err) == apierrors.Internal {
			err = problem.New(apierrors.ServerBusy, "The update waited too long for a server of the egg.")
		}
		if now, ok := s.reload(ctx, c.egg.ID); ok {
			if late && now.Version == c.egg.Version+1 && now.Source != nil && now.Source.SHA256 == c.up.SHA256 {
				r.Outcome, r.Version = OutcomeUpdated, &now.Version // the time ran out during the commit
				return r, false
			}
			r.Version = &now.Version
		}
	}
	if err != nil {
		code := bulkCode(err)
		if code != problem.CodeOf(err) {
			s.Logger.ErrorContext(ctx, "egg update failed", "egg_id", c.egg.ID, "error", err)
		}
		r.Outcome, r.ErrorCode = OutcomeFailed, &code
	}
	if c.egg.updateURL() != "" {
		if merr := s.mark(ctx, c.egg, c.up, c.err); merr != nil {
			s.Logger.WarnContext(ctx, "egg update marker not stored", "egg_id", c.egg.ID, "error", merr)
		}
	}
	return r, late
}

// reload reads an egg after a failed update, also when the time of the bulk
// update has run out.
func (s *Service) reload(ctx context.Context, eggID string) (Egg, bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bulkReloadTimeout)
	defer cancel()
	e, err := s.Load(ctx, s.Pool, eggID)
	return e, err == nil
}

// saveUpdate is the transaction of one egg in a bulk update, the same as the
// confirmation of an unedited preview: the egg row, then its servers (doc.go).
func (s *Service) saveUpdate(ctx context.Context, subj authz.Subject, read Egg, u upstream) (version int64, err error) {
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		e, err := s.lock(ctx, tx, read.ID)
		if err != nil {
			return err
		}
		if e.Version != read.Version {
			return errVersion
		}
		out, err := s.replace(ctx, tx, e, *u.Definition)
		if err != nil {
			return err
		}
		now := s.Clock.Now()
		if err := s.setSource(ctx, tx, e.ID, &Source{Format: u.Format, SourceUUID: u.SourceUUID, UpdateURL: u.UpdateURL, SHA256: u.SHA256, ImportedAt: now,
			definitionSHA256: u.definitionSHA256}); err != nil {
			return err
		}
		if _, err := store.New(tx).SetEggUpdateCheck(ctx, store.SetEggUpdateCheckParams{ID: e.ID, Version: out.Version, Available: false, Now: now}); err != nil {
			return err
		}
		if err := s.record(ctx, tx, subj, genactivity.AdminEggUpdate, map[string]any{"changed": changed(e.Definition, *u.Definition, "definition", "source")}, e.ID); err != nil {
			return err
		}
		version = out.Version
		return s.hook(ctx, tx)
	})
	return version, err
}

// Prune deletes expired previews (the periodic job).
func (s *Service) Prune(ctx context.Context) error {
	_, err := store.New(s.Pool).PrunePreviews(ctx, s.Clock.Now())
	return err
}

// SetBeforeCommit installs a hook at the end of the write transactions.
// Only tests use it (race tests of this and the servers module); nil
// removes it.
func (s *Service) SetBeforeCommit(fn func(ctx context.Context, tx pgx.Tx) error) {
	s.beforeCommit.Store(&fn)
}

// SetTestPoint installs a callback for named steps inside transactions
// (delete:egg-locked, confirm:egg-locked, preview:egg-locked). Only tests
// use it, to pause a transaction at an exact lock; nil removes it.
func (s *Service) SetTestPoint(fn func(name string)) { s.point.Store(&fn) }
