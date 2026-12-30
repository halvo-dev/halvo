package identity

import (
	"context"
	"fmt"
	"time"

	"github.com/halvo/halvo/internal/panel/compat/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// Untagged is the tag text of the location of the nodes without a tag and of
// the nest of the eggs without one, which the other panels see under the name
// UntaggedName (D16).
const (
	Untagged     = ""
	UntaggedName = "untagged"
)

// CatalogLocation is a location that the compatible API created: a tag that no
// node needs to have yet, with the long name that only the other panels know.
type CatalogLocation struct {
	Tag       string    `json:"tag"`
	Long      *string   `json:"long,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Locations returns the created locations in the order of their tags. The
// other locations are the tags of the nodes that the subject may see.
func (s *Service) Locations(ctx context.Context) ([]CatalogLocation, error) {
	rows, err := s.q.ListLocations(ctx)
	if err != nil {
		return nil, fmt.Errorf("compat: locations: %w", err)
	}
	out := make([]CatalogLocation, len(rows))
	for i, r := range rows {
		out[i] = CatalogLocation(r)
	}
	return out, nil
}

// LocationCreated reports whether the location of a tag is a created one. The
// caller holds the lock of the tag names (infra.Service.LockTagNames), like
// that of every function below with a transaction, so that two requests do not
// decide at the same time.
func (s *Service) LocationCreated(ctx context.Context, tx db.DBTX, tag string) (bool, error) {
	created, err := store.New(tx).LocationCreated(ctx, tag)
	if err != nil {
		return false, fmt.Errorf("compat: created location: %w", err)
	}
	return created, nil
}

// LocationHasNumber reports whether the location of a tag still has a number:
// a deleted one has none, and a renamed one took it along.
func (s *Service) LocationHasNumber(ctx context.Context, tx db.DBTX, tag string, number int64) (bool, error) {
	has, err := store.New(tx).LocationHasNumber(ctx, store.LocationHasNumberParams{Tag: tag, Number: number})
	if err != nil {
		return false, fmt.Errorf("compat: number of a location: %w", err)
	}
	return has, nil
}

// SaveLocation creates a location or changes its long name.
func (s *Service) SaveLocation(ctx context.Context, tx db.DBTX, tag string, long *string) error {
	if err := store.New(tx).UpsertLocation(ctx, store.UpsertLocationParams{Tag: tag, Long: long, CreatedAt: s.clock.Now()}); err != nil {
		return fmt.Errorf("compat: save location: %w", err)
	}
	return nil
}

// DeleteLocation removes a created location and ends its number. The caller
// checked that no node has the tag.
func (s *Service) DeleteLocation(ctx context.Context, tx db.DBTX, tag string) error {
	q, now := store.New(tx), s.clock.Now()
	if err := q.DeleteLocation(ctx, tag); err != nil {
		return fmt.Errorf("compat: delete location: %w", err)
	}
	if err := q.RetireLegacyIDs(ctx, store.RetireLegacyIDsParams{Now: &now, Kind: string(Location), NativeIds: []string{tag}}); err != nil {
		return fmt.Errorf("compat: delete location: %w", err)
	}
	return nil
}

// RenameLocation gives the number of a location to another tag, in the
// transaction that renames the tag on the nodes. The caller checked that no
// location has the new tag. The number that the new tag once had stays retired
// for ever.
func (s *Service) RenameLocation(ctx context.Context, tx db.DBTX, tag, newTag string, long *string) error {
	q, now := store.New(tx), s.clock.Now()
	if err := q.RetireLocationForGood(ctx, store.RetireLocationForGoodParams{Now: &now, Tag: newTag}); err != nil {
		return fmt.Errorf("compat: rename location: %w", err)
	}
	if _, err := q.RenameLocationID(ctx, store.RenameLocationIDParams{OldTag: tag, NewTag: newTag}); err != nil {
		return fmt.Errorf("compat: rename location: %w", err)
	}
	if err := q.DeleteLocation(ctx, tag); err != nil {
		return fmt.Errorf("compat: rename location: %w", err)
	}
	return s.SaveLocation(ctx, tx, newTag, long)
}

// Lowest returns the ID of the location of a node or of the nest of an egg:
// of several tags the one with the lowest number (D16). ok is false without a
// tag that has an ID.
func Lowest(known map[string]ID, tags []string) (tag string, id ID, ok bool) {
	for _, t := range tags {
		if candidate, has := known[t]; has && (!ok || candidate.Number < id.Number) {
			tag, id, ok = t, candidate, true
		}
	}
	return tag, id, ok
}
