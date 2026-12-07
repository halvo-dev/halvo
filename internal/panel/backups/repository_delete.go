package backups

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"sort"
	"strings"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/jackc/pgx/v5"
)

// refuseUnknownSnapshots protects unrecorded snapshots even when the owning
// server was deleted. Explicit suspicious-snapshot review is a separate action.
func (s *Service) refuseUnknownSnapshots(ctx context.Context, r Repository, p *Repo) error {
	rows, err := s.Pool.Query(ctx, `SELECT snapshot_id FROM backups.backups WHERE repository_id=$1 AND snapshot_id IS NOT NULL`, r.ID)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		known[id] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	unknown := false
	if p != nil {
		if err := s.Runner.ListSnapshotIDs(ctx, *p, func(id string) error {
			if !known[id] {
				unknown = true
			}
			return nil
		}); err != nil {
			return err
		}
	} else {
		access, err := s.nodeAccess(ctx, r)
		if err != nil {
			return err
		}
		cursor := ""
		complete := false
		for range 1000 {
			res, err := s.nodeEffect(ctx, r, "delete-list/"+s.Clock.Now().UTC().Format("200601021504")+"/"+cursor, "snapshots", func(c *daemonv1.Command) error {
				c.Action = &daemonv1.Command_ListSnapshots{ListSnapshots: &daemonv1.ListSnapshots{Repository: access, Cursor: cursor, Limit: 1000}}
				return nil
			})
			if err != nil {
				return err
			}
			list := res.GetSnapshots()
			if list == nil {
				return unavailable()
			}
			for _, snapshot := range list.Snapshots {
				if !known[snapshot.Id] {
					unknown = true
				}
			}
			if !list.Truncated {
				complete = true
				break
			}
			if list.NextCursor == "" || list.NextCursor == cursor {
				return unavailable()
			}
			cursor = list.NextCursor
		}
		if !complete {
			return unavailable()
		}
	}
	if unknown {
		if err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error { return s.enqueue(ctx, tx, JobArgs{Operation: "scan", RepositoryID: r.ID}) }); err != nil {
			return err
		}
		return busy()
	}
	return nil
}

func (s *Service) removeRepositoryLayout(ctx context.Context, t Target, r Repository) error {
	// Unknown paths are a separate admin decision (D86), even when the server
	// was deleted without keeping known backups.
	if s.Backend == nil {
		return unavailable()
	}
	_, unknown, err := s.Backend.Measure(ctx, t, r)
	if err != nil {
		return err
	}
	if len(unknown) > 0 {
		return busy()
	}
	switch b := s.Backend.(type) {
	case TargetBackend:
		if t.View.Kind == "gateway_s3" {
			if b.S3 == nil {
				return unavailable()
			}
			if err := b.S3.removeRepository(ctx, t, r); err != nil {
				return err
			}
			return s.removeRepositorySidecars(ctx, t, r)
		}
	case *S3Backend:
		if err := b.removeRepository(ctx, t, r); err != nil {
			return err
		}
		return s.removeRepositorySidecars(ctx, t, r)
	}
	if t.View.Kind != "gateway_disk" || t.View.Root == nil || !ids.Valid(ids.BackupRepository, r.ID) {
		return unavailable()
	}
	root, err := diskRoot(t, r)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer func() { _ = root.Close() }()
	var files, dirs []string
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		if len(files)+len(dirs) >= 1000000 {
			return unavailable()
		}
		if d.IsDir() {
			dirs = append(dirs, name)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || !gatewayproxy.StorageLayout(r.ID, name) {
			return busy()
		}
		files = append(files, name)
		return nil
	})
	if err != nil {
		return err
	}
	for _, name := range files {
		if err := root.Remove(name); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
	for _, name := range dirs {
		if err := root.Remove(name); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	parent, err := os.OpenRoot(*t.View.Root)
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	if err := parent.Remove(r.ID); err != nil && !os.IsNotExist(err) {
		return err
	}
	return s.removeRepositorySidecars(ctx, t, r)
}

func (s *Service) removeRepositorySidecars(ctx context.Context, t Target, r Repository) error {
	if len(r.RecoveryFile) == 0 {
		return nil
	}
	var f struct {
		Fingerprint string `json:"recipient_fingerprint"`
	}
	if json.Unmarshal(r.RecoveryFile, &f) != nil {
		return unavailable()
	}
	if err := s.Backend.RemoveRecovery(ctx, t, r, f.Fingerprint); err != nil {
		return err
	}
	rows, err := s.Pool.Query(ctx, `SELECT old_fingerprint,new_fingerprint FROM backups.recovery_rotations WHERE repository_id=$1`, r.ID)
	if err != nil {
		return err
	}
	var fps []string
	for rows.Next() {
		var old, new string
		if err := rows.Scan(&old, &new); err != nil {
			rows.Close()
			return err
		}
		fps = append(fps, old, new)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, fp := range fps {
		if fp != "" {
			if err := s.Backend.RemoveRecovery(ctx, t, r, fp); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *S3Backend) removeRepository(ctx context.Context, t Target, r Repository) error {
	c, close, err := b.client(ctx, t)
	if err != nil {
		return err
	}
	defer close()
	prefix := objectPrefix(t) + r.ID + "/"
	if err := c.multipartPolicy(ctx, prefix, func(string, int64) error { return nil }, true); err != nil {
		return err
	}
	var keys []string
	if err := c.objects(ctx, prefix, func(key string, _ int64) error {
		if len(keys) >= 1000000 || !gatewayproxy.StorageLayout(r.ID, strings.TrimPrefix(key, prefix)) {
			return busy()
		}
		keys = append(keys, key)
		return nil
	}); err != nil {
		return err
	}
	for _, key := range keys {
		_, status, err := c.request(ctx, http.MethodDelete, key, nil, nil)
		if err != nil && status != http.StatusNotFound {
			return err
		}
	}
	return nil
}
