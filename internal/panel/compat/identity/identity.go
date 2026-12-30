package identity

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/compat/store"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Kind is a kind of entity; each counts its numbers from 1 (D13).
type Kind string

// The kinds. A location is a tag of nodes, a nest a tag of eggs (D16), and a
// variable of an egg has the native ID of VariableID.
const (
	User         Kind = "user"
	Server       Kind = "server"
	Node         Kind = "node"
	Allocation   Kind = "allocation"
	Location     Kind = "location"
	Nest         Kind = "nest"
	Egg          Kind = "egg"
	EggVariable  Kind = "egg_variable"
	Database     Kind = "database"
	DatabaseHost Kind = "database_host"
	Schedule     Kind = "schedule"
	Task         Kind = "task"
	Subuser      Kind = "subuser"
	Mount        Kind = "mount"
	Role         Kind = "role"
	Webhook      Kind = "webhook"
)

// Kinds returns every kind.
func Kinds() []Kind {
	return []Kind{User, Server, Node, Allocation, Location, Nest, Egg, EggVariable, Database, DatabaseHost, Schedule, Task, Subuser, Mount, Role, Webhook}
}

// comesBack says that the native ID of an entity of k is a text, so that one
// that was deleted can be there again and then has its number back.
func (k Kind) comesBack() bool { return k == Location || k == Nest || k == EggVariable }

// ID is what an entity is called in the other panels.
type ID struct {
	// Number is the integer id.
	Number int64
	// Short is the random identifier of 8 characters that a server and a
	// database have besides (D15).
	Short string
	// CreatedAt is when the number was given: the creation of a tag, which
	// natively has no time.
	CreatedAt time.Time
}

// Service translates between the native IDs and those of the other panels. It
// answers nothing about permissions: who gets a native ID here still asks the
// native service for the entity (T-A07).
type Service struct {
	pool  *pgxpool.Pool
	q     *store.Queries
	clock clock.Clock
	// enabled is compat.enabled, without which the job does nothing.
	enabled func(context.Context) (bool, error)
	// draw returns a short identifier; tests force a collision with it.
	draw func(Kind) string
}

// New returns the service.
func New(pool *pgxpool.Pool, clk clock.Clock, enabled func(context.Context) (bool, error)) (*Service, error) {
	if pool == nil || clk == nil || enabled == nil {
		return nil, errors.New("compat: missing dependency")
	}
	return &Service{pool: pool, q: store.New(pool), clock: clk, enabled: enabled, draw: draw}, nil
}

// drawAttempts bounds the attempts to find a free short identifier.
const drawAttempts = 5

// Assign returns the IDs of entities that exist, and gives one to each that
// has none (D14). Any number of first reads at the same time get the same ID.
func (s *Service) Assign(ctx context.Context, kind Kind, nativeIDs ...string) (map[string]ID, error) {
	out := make(map[string]ID, len(nativeIDs))
	missing := without(nativeIDs, nil)
	// One order for everybody, or two readers of the same entities could wait
	// for each other. It is the order of creation, too.
	slices.Sort(missing)
	if len(missing) == 0 {
		return out, nil
	}
	for attempt := 0; ; attempt++ {
		var retired []string
		rows, err := s.q.LegacyIDsOf(ctx, store.LegacyIDsOfParams{Kind: string(kind), NativeIds: missing})
		if err != nil {
			return nil, fmt.Errorf("compat: ids of %s: %w", kind, err)
		}
		for _, r := range rows {
			id := ID{Number: r.LegacyID, CreatedAt: r.CreatedAt}
			if r.ShortID != nil {
				id.Short = *r.ShortID
			}
			out[r.NativeID] = id
			if r.Retired && kind.comesBack() {
				retired = append(retired, r.NativeID)
			}
		}
		if len(retired) > 0 {
			if err := s.q.ReviveLegacyIDs(ctx, store.ReviveLegacyIDsParams{Kind: string(kind), NativeIds: retired}); err != nil {
				return nil, fmt.Errorf("compat: ids of %s: %w", kind, err)
			}
		}
		if missing = without(missing, out); len(missing) == 0 {
			return out, nil
		}
		if attempt > drawAttempts {
			return nil, fmt.Errorf("compat: no free identifier for a %s", kind)
		}
		if err := s.insert(ctx, kind, missing); err != nil {
			return nil, err
		}
	}
}

// insert gives the next numbers to entities in the order of nativeIDs.
func (s *Service) insert(ctx context.Context, kind Kind, nativeIDs []string) error {
	short := make([]string, len(nativeIDs))
	for i := range short {
		short[i] = s.draw(kind)
	}
	err := s.q.AssignLegacyIDs(ctx, store.AssignLegacyIDsParams{Kind: string(kind), CreatedAt: s.clock.Now(), NativeIds: nativeIDs, ShortIds: short})
	if err != nil {
		return fmt.Errorf("compat: assign ids of %s: %w", kind, err)
	}
	return nil
}

// without returns the elements of list that have no ID yet, each once.
func without(list []string, known map[string]ID) []string {
	seen := map[string]bool{}
	var out []string
	for _, id := range list {
		if _, ok := known[id]; !ok && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// draw returns the short identifier of a new entity: hexadecimal digits for a
// server, letters and digits for a database, nothing for the other kinds.
func draw(kind Kind) string {
	const length = 8
	alphabet := ""
	switch kind {
	case Server:
		alphabet = "0123456789abcdef"
	case Database:
		alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	default:
		return ""
	}
	limit := 256 - 256%len(alphabet) // above it the first digits would be more frequent
	out := make([]byte, 0, length)
	var one [1]byte
	for len(out) < length {
		_, _ = rand.Read(one[:]) // crypto/rand.Read never returns an error
		if int(one[0]) < limit {
			out = append(out, alphabet[int(one[0])%len(alphabet)])
		}
	}
	return string(out)
}

// NativeIDs returns the native IDs of numbers. One that no entity has, or that
// a deleted one had, is not in the result.
func (s *Service) NativeIDs(ctx context.Context, kind Kind, numbers ...int64) (map[int64]string, error) {
	rows, err := s.q.NativeIDsOf(ctx, store.NativeIDsOfParams{Kind: string(kind), LegacyIds: numbers})
	if err != nil {
		return nil, fmt.Errorf("compat: %s by number: %w", kind, err)
	}
	out := make(map[int64]string, len(rows))
	for _, r := range rows {
		out[r.LegacyID] = r.NativeID
	}
	return out, nil
}

// NativeID is NativeIDs for one number.
func (s *Service) NativeID(ctx context.Context, kind Kind, number int64) (id string, ok bool, err error) {
	found, err := s.NativeIDs(ctx, kind, number)
	id, ok = found[number]
	return id, ok, err
}

// ByShort returns the native ID of a server or database by its identifier.
func (s *Service) ByShort(ctx context.Context, kind Kind, short string) (id string, ok bool, err error) {
	id, err = s.q.NativeIDOfShortID(ctx, store.NativeIDOfShortIDParams{Kind: string(kind), ShortID: &short})
	if db.IsNoRows(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("compat: %s by identifier: %w", kind, err)
	}
	return id, true, nil
}

// ServerID returns the native ID of a {server} in the path of a client route:
// its identifier or its UUID (D15).
func (s *Service) ServerID(ctx context.Context, reference string) (id string, ok bool, err error) {
	if id, ok = Native(ids.Server, reference); ok {
		return id, true, nil
	}
	if !isShort(reference) {
		return "", false, nil
	}
	return s.ByShort(ctx, Server, reference)
}

// isShort reports whether text can be the identifier of a server.
func isShort(text string) bool {
	if len(text) != 8 {
		return false
	}
	for _, c := range []byte(text) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Retire ends the numbers of entities that were just deleted; the job does it
// for those that nothing else reports.
func (s *Service) Retire(ctx context.Context, kind Kind, nativeIDs ...string) error {
	now := s.clock.Now()
	if err := s.q.RetireLegacyIDs(ctx, store.RetireLegacyIDsParams{Now: &now, Kind: string(kind), NativeIds: nativeIDs}); err != nil {
		return fmt.Errorf("compat: retire ids of %s: %w", kind, err)
	}
	return nil
}
