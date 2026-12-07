package backups

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
)

// probeTarget uses a disposable canonical repository, so both authentication and
// the real backend are exercised without opening the proxy's layout allowlist.
func (s *Service) probeTarget(ctx context.Context, g *GatewayFiles, t Target) (result error) {
	if t.View.Kind == "node_local" || s.Runner == nil {
		return unavailable()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1,0))`, t.View.Id); err != nil {
		return err
	}
	defer func() {
		unlock, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second*10)
		defer stop()
		_, _ = conn.Exec(unlock, `SELECT pg_advisory_unlock(hashtextextended($1,0))`, t.View.Id)
	}()
	// Re-read after taking the configuration writer lock.
	t, err = s.Target(ctx, nil, t.View.Id)
	if err != nil {
		return err
	}
	rows, err := s.Pool.Query(ctx, `SELECT id,credential_password,credential_previous,bound_bytes,coalesce(used_bytes,0),uploaded_at_measure_start FROM backups.repositories WHERE target_id=$1 ORDER BY id`, t.View.Id)
	if err != nil {
		return err
	}
	var credentials []Credential
	for rows.Next() {
		var c Credential
		var cipher, previous []byte
		if err := rows.Scan(&c.RepositoryID, &cipher, &previous, &c.Bound, &c.Used, &c.UploadedAtStart); err != nil {
			rows.Close()
			return err
		}
		c.Password, err = s.open("repository/"+c.RepositoryID+"/credential", cipher)
		if err != nil {
			rows.Close()
			return err
		}
		if previous != nil {
			c.Previous, err = s.open("repository/"+c.RepositoryID+"/credential", previous)
			if err != nil {
				rows.Close()
				return err
			}
		}
		credentials = append(credentials, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	id := ids.New(ids.BackupRepository)
	pass, err := password()
	if err != nil {
		return err
	}
	key, err := password()
	if err != nil {
		return err
	}
	if t.View.Kind == "gateway_disk" {
		if t.View.Root == nil {
			return unavailable()
		}
		// SPEC-0012 D57: a missing root is created by the root helper when
		// the sync starts the upstream; the panel never creates one.
		if _, err := os.Stat(*t.View.Root); errors.Is(err, fs.ErrNotExist) {
			if g.Sync(ctx, t, credentials) != nil {
				return unavailable()
			}
		}
		if err := os.Mkdir(filepath.Join(*t.View.Root, id), 0o700); err != nil {
			return unavailable()
		}
	} else {
		b := &S3Backend{Open: s.openS3HTTP, Secret: s.targetSecret, Clock: s.Clock}
		c, close, err := b.client(ctx, t)
		if err != nil {
			return err
		}
		defer close()
		if err := c.objects(ctx, objectPrefix(t)+id+"/", func(string, int64) error { return unavailable() }); err != nil {
			return unavailable()
		}
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
		defer stop()
		// Revoke the probe even if init/probe/cleanup failed. Never expose an external error.
		if g.Sync(cleanup, t, credentials) != nil {
			result = unavailable()
		}
		if s.removeProbe(cleanup, t, id) != nil {
			result = unavailable()
		}
	}()
	repo, err := s.fullTargetAccess(ctx, t, id, key)
	if err != nil {
		return err
	}
	defer repo.Close()
	if s.Runner.Init(ctx, repo) != nil {
		return unavailable()
	}
	if g.Sync(ctx, t, append(credentials, Credential{RepositoryID: id, Password: pass, Bound: 1 << 30})) != nil {
		return unavailable()
	}
	return nil
}

func (s *Service) removeProbe(ctx context.Context, t Target, id string) error {
	if !ids.Valid(ids.BackupRepository, id) {
		return unavailable()
	}
	if t.View.Kind == "gateway_disk" {
		root, err := os.OpenRoot(*t.View.Root)
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()
		return root.RemoveAll(id)
	}
	b := &S3Backend{Open: s.openS3HTTP, Secret: s.targetSecret, Clock: s.Clock}
	c, close, err := b.client(ctx, t)
	if err != nil {
		return err
	}
	defer close()
	return c.objects(ctx, objectPrefix(t)+id+"/", func(key string, _ int64) error {
		_, _, err := c.request(ctx, http.MethodDelete, key, nil, nil)
		return err
	})
}
