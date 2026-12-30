package eggs

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/defaults"
	"github.com/halvo/halvo/internal/panel/eggs/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// SeedBundled imports the eggs of list that this install is not done with yet
// (TASK-0573): on a fresh install all of them, after an update the new ones.
//
// An egg comes at most once, because its key stays in eggs.bundled_eggs. So an
// egg that an admin edited is never overwritten, one that an admin deleted
// never comes back, and a newer file reaches only installs without the egg.
//
// Each egg has a transaction of its own. One that fails does not hold up the
// others, and the next run tries it again.
func (s *Service) SeedBundled(ctx context.Context, list []defaults.Bundled) error {
	done, err := store.New(s.Pool).SeededBundledEggs(ctx)
	if err != nil {
		return fmt.Errorf("eggs: bundled eggs: %w", err)
	}
	var failed error
	for _, b := range list {
		if slices.Contains(done, b.Key) {
			continue
		}
		if err := s.seed(ctx, b); err != nil {
			failed = errors.Join(failed, fmt.Errorf("eggs: bundled egg %s: %w", b.Key, err))
		}
	}
	return failed
}

func (s *Service) seed(ctx context.Context, b defaults.Bundled) error {
	res, err := s.translate(ctx, b.Source, nil)
	if err != nil {
		return err
	}
	if res.ErrorCount > 0 || res.Definition == nil {
		return errors.New("the import has errors")
	}
	src := &Source{Format: res.Format, SourceUUID: res.SourceUUID, UpdateURL: res.UpdateURL, SHA256: res.SHA256, ImportedAt: s.Clock.Now()}
	if src.definitionSHA256, err = definitionHash(res.Definition); err != nil {
		return err
	}
	name := res.Definition.Name
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		n, err := q.SettleBundledEgg(ctx, store.SettleBundledEggParams{Key: b.Key, Now: src.ImportedAt})
		if err != nil || n == 0 {
			return err
		}
		// An admin imported this egg before: it is theirs.
		has, err := q.HasEggLike(ctx, store.HasEggLikeParams{Name: name, SourceSha256: src.SHA256, SourceUuid: src.SourceUUID})
		if err != nil || has {
			return err
		}
		e, err := s.insert(ctx, tx, *res.Definition, src)
		if err != nil {
			return err
		}
		if err := s.record(ctx, tx, authz.Subject{}, genactivity.AdminEggCreate, map[string]any{"name": name}, e.ID); err != nil {
			return err
		}
		return s.hook(ctx, tx)
	})
}
