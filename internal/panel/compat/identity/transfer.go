package identity

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/compat/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// Entry is a number and the entity that has it or, once it is retired, had it.
type Entry struct {
	Kind      Kind       `json:"kind"`
	Number    int64      `json:"number"`
	NativeID  string     `json:"native_id"`
	Short     *string    `json:"short_id,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	RetiredAt *time.Time `json:"retired_at,omitempty"`
}

// Export is everything that the numbers of an installation consist of: with
// it a restored panel is the same panel to its integrations (D17).
type Export struct {
	Entries   []Entry           `json:"entries"`
	Locations []CatalogLocation `json:"locations"`
}

// ErrImport refuses an export that contradicts itself or the numbers that the
// panel has already given out.
var ErrImport = errors.New("compat: the numbers cannot be imported")

// maxNumber is the highest number that every client reads exactly (D13).
const maxNumber = 1<<53 - 1

// Export reads the numbers from q, which is a snapshot of the database.
func (s *Service) Export(ctx context.Context, q db.DBTX) (Export, error) {
	queries := store.New(q)
	rows, err := queries.ExportLegacyIDs(ctx)
	if err != nil {
		return Export{}, fmt.Errorf("compat: export: %w", err)
	}
	locations, err := queries.ListLocations(ctx)
	if err != nil {
		return Export{}, fmt.Errorf("compat: export: %w", err)
	}
	out := Export{Entries: make([]Entry, len(rows)), Locations: make([]CatalogLocation, len(locations))}
	for i, r := range rows {
		out.Entries[i] = Entry{Kind: Kind(r.Kind), Number: r.LegacyID, NativeID: r.NativeID, Short: r.ShortID, CreatedAt: r.CreatedAt, RetiredAt: r.RetiredAt}
	}
	for i, r := range locations {
		out.Locations[i] = CatalogLocation(r)
	}
	return out, nil
}

// Import adds the numbers of an export in tx, which the caller rolls back on
// an error. What the panel has already is left as it is; a number, an entity
// or a short identifier that is taken by another one, twice in the export or
// retired here is refused. The next number of each kind is above all of them,
// also above the retired ones.
func (s *Service) Import(ctx context.Context, tx pgx.Tx, export Export) error {
	q := store.New(tx)
	if err := q.LockLegacyIDs(ctx); err != nil {
		return fmt.Errorf("compat: import: %w", err)
	}
	present, err := s.Export(ctx, tx)
	if err != nil {
		return err
	}
	added, err := missing(present.Entries, export.Entries)
	if err != nil {
		return err
	}
	for _, e := range added {
		if err := q.ImportLegacyID(ctx, store.ImportLegacyIDParams{Kind: string(e.Kind), LegacyID: e.Number, NativeID: e.NativeID, ShortID: e.Short,
			CreatedAt: e.CreatedAt, RetiredAt: e.RetiredAt}); err != nil {
			return fmt.Errorf("compat: import: %w", err)
		}
	}
	for _, kind := range Kinds() {
		if err := q.AdvanceLegacyIDs(ctx, string(kind)); err != nil {
			return fmt.Errorf("compat: import: %w", err)
		}
	}
	for _, l := range export.Locations {
		if err := q.ImportLocation(ctx, store.ImportLocationParams(l)); err != nil {
			return fmt.Errorf("compat: import: %w", err)
		}
	}
	return nil
}

// missing returns the entries that the panel does not have.
func missing(present, imported []Entry) ([]Entry, error) {
	type number struct {
		kind Kind
		n    int64
	}
	type text struct {
		kind Kind
		s    string
	}
	numbers, entities, shorts := map[number]Entry{}, map[text]bool{}, map[text]bool{}
	take := func(e Entry) bool {
		n, entity := number{e.Kind, e.Number}, text{e.Kind, e.NativeID}
		if _, taken := numbers[n]; taken || entities[entity] {
			return false
		}
		numbers[n], entities[entity] = e, true
		if e.Short != nil {
			short := text{e.Kind, *e.Short}
			if shorts[short] {
				return false
			}
			shorts[short] = true
		}
		return true
	}
	for _, e := range present {
		take(e)
	}
	seen := map[number]bool{}
	var out []Entry
	for _, e := range imported {
		n := number{e.Kind, e.Number}
		if !slices.Contains(Kinds(), e.Kind) || e.Number < 1 || e.Number > maxNumber || seen[n] {
			return nil, fmt.Errorf("%w: %s %d is unknown or listed twice", ErrImport, e.Kind, e.Number)
		}
		seen[n] = true
		if p, ok := numbers[n]; ok && same(p, e) {
			if p.RetiredAt != nil && e.RetiredAt == nil {
				return nil, fmt.Errorf("%w: %s %d is retired", ErrImport, e.Kind, e.Number)
			}
			continue
		}
		if !take(e) {
			return nil, fmt.Errorf("%w: %s %d or its entity is taken", ErrImport, e.Kind, e.Number)
		}
		out = append(out, e)
	}
	return out, nil
}

// same reports whether two entries with the same number are the same entity.
func same(a, b Entry) bool {
	return a.NativeID == b.NativeID && (a.Short == nil) == (b.Short == nil) && (a.Short == nil || *a.Short == *b.Short)
}
