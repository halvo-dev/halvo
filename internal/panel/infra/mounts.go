package infra

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Admin-defined mounts (SPEC-0011 D15–D17, D32, D47(5); TASK-0106): a host
// directory bind-mounted into server containers, restricted to nodes and
// eggs. The panel stores source_path and never resolves it (S-12, D16);
// every daemon re-validates it against its own --mount-root allowlist at
// each start and skips a failing mount (D16, D33, D34).
//
// Lock order of the mount transactions (internal/panel/doc.go): the nodes a
// mount is being restricted to (FOR SHARE, in ID order), the mount rows (FOR
// UPDATE to delete, FOR NO KEY UPDATE to change, FOR SHARE to enable, in ID
// order), the restricted eggs (FOR SHARE), the server rows (FOR UPDATE, in ID
// order), then servers.server_mounts. No mount transaction locks a transfer
// or waits for a mount row while it holds a server row. The node comes first
// because its deletion deletes the mounts restricted to it.

// Mount limits (SPEC-0011 D15, D19, D47(5); panel.yaml).
const (
	MaxMounts                = 256
	MaxServerMounts          = 32
	MaxMountRestrictions     = 256
	MountNameMaxRunes        = 64
	MountDescriptionMaxRunes = 512
	MountPathMaxBytes        = 4096
	MountSegmentMaxBytes     = 255
)

// ErrMountNotFound is the answer for a missing mount.
var ErrMountNotFound = problem.New(apierrors.NotFound, "The mount does not exist.")

// Mount is an admin-defined mount (Mount).
type Mount struct {
	ID            string
	Name          string
	Description   string
	SourcePath    string
	TargetPath    string
	ReadOnly      bool
	UserMountable bool
	NodeIDs       []string // sorted; empty = every node
	EggIDs        []string // sorted; empty = every egg
	CreatedAt     time.Time
}

// Fits reports whether m is allowed on a server of nodeID and eggID (D15:
// an empty restriction allows every node or egg).
func (m Mount) Fits(nodeID, eggID string) bool {
	return (len(m.NodeIDs) == 0 || slices.Contains(m.NodeIDs, nodeID)) &&
		(len(m.EggIDs) == 0 || slices.Contains(m.EggIDs, eggID))
}

// MountInput is a parsed MountCreate or MountUpdate: a nil member keeps
// its value (update) or takes the default (create).
type MountInput struct {
	Name          *string
	Description   *string
	SourcePath    *string
	TargetPath    *string
	ReadOnly      *bool
	UserMountable *bool
	NodeIDs       *[]string
	EggIDs        *[]string
}

// MountHooks are the servers module's steps inside a mount transaction
// (the servers rows are the servers module's; infra never imports it).
type MountHooks interface {
	// MountChanged runs after the mount's rows changed from before to after:
	// it applies the change to the servers the mount is enabled on.
	MountChanged(ctx context.Context, tx pgx.Tx, before, after Mount) error
	// MountDeleting runs before the mount is deleted: it refuses while a
	// server it is enabled on transfers and marks the servers for restart.
	MountDeleting(ctx context.Context, tx pgx.Tx, m Mount) error
}

// ValidMountSourcePath reports whether p is an absolute, normalized UTF-8
// path under the D47(5) rules: every segment non-empty, not . or .., at
// most 255 bytes and without a control character (C0, DEL, C1); no
// trailing slash; at most 4096 bytes in total.
func ValidMountSourcePath(p string) bool {
	if len(p) < 2 || len(p) > MountPathMaxBytes || p[0] != '/' || !utf8.ValidString(p) {
		return false
	}
	for seg := range strings.SplitSeq(p[1:], "/") {
		if seg == "" || seg == "." || seg == ".." || len(seg) > MountSegmentMaxBytes {
			return false
		}
		for _, r := range seg {
			if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
				return false
			}
		}
	}
	return true
}

// MountDataDir is the data directory of a server in its container. A target
// below it needs the consent of the node's operator (NodeConsent).
const MountDataDir = "/home/container"

// Forbidden mount targets (SPEC-0017 D6): deniedMountTrees with everything
// below them, deniedMountTargets themselves. The files in /etc are the
// daemon's own mounts; the directories that contain a path of the daemon are
// in deniedMountTargets, / is no valid path at all.
var (
	deniedMountTrees = []string{"/proc", "/sys", "/dev", "/tmp",
		"/etc/passwd", "/etc/group", "/etc/machine-id", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf"}
	deniedMountTargets = []string{"/etc", "/home", MountDataDir}
)

// ValidMountTargetPath reports whether p follows the source rules and is no
// forbidden target. The source rules refuse a path with an empty, . or ..
// segment or a trailing slash, so no other spelling of a forbidden path passes.
func ValidMountTargetPath(p string) bool {
	return ValidMountSourcePath(p) && !slices.Contains(deniedMountTargets, p) &&
		!slices.ContainsFunc(deniedMountTrees, func(d string) bool { return p == d || strings.HasPrefix(p, d+"/") })
}

// TargetsOverlap reports whether a equals, contains or lies inside b
// (D17: no target is a prefix or child of another mount of the server).
func TargetsOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func validMountName(s string) bool {
	if n := utf8.RuneCountInString(s); n < 1 || n > MountNameMaxRunes {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

func validMountDescription(s string) bool {
	return utf8.RuneCountInString(s) <= MountDescriptionMaxRunes && !strings.ContainsRune(s, 0)
}

// validateMount checks the members of in (problem.Validation for a
// malformed member, mount_invalid for a path rule of D32/D47(5)).
func validateMount(in MountInput) error {
	var fields, paths []problem.FieldError
	if in.Name != nil && !validMountName(*in.Name) {
		fields = append(fields, problem.Field("/name", apierrors.ValidationFailed))
	}
	if in.Description != nil && !validMountDescription(*in.Description) {
		fields = append(fields, problem.Field("/description", apierrors.ValidationFailed))
	}
	if in.SourcePath != nil && !ValidMountSourcePath(*in.SourcePath) {
		paths = append(paths, problem.Field("/source_path", apierrors.MountInvalid))
	}
	if in.TargetPath != nil && !ValidMountTargetPath(*in.TargetPath) {
		paths = append(paths, problem.Field("/target_path", apierrors.MountInvalid))
	}
	for _, list := range []struct {
		ptr    string
		ids    *[]string
		prefix ids.Prefix
	}{{"/node_ids", in.NodeIDs, ids.Node}, {"/egg_ids", in.EggIDs, ids.Egg}} {
		if list.ids == nil {
			continue
		}
		if len(*list.ids) > MaxMountRestrictions {
			fields = append(fields, problem.Field(list.ptr, apierrors.ValidationFailed))
			continue
		}
		seen := map[string]bool{}
		for i, id := range *list.ids {
			if !ids.Valid(list.prefix, id) || seen[id] {
				fields = append(fields, problem.Field(list.ptr+"/"+itoa(i), apierrors.ValidationFailed))
			}
			seen[id] = true
		}
	}
	switch {
	case len(fields) > 0:
		return problem.Validation(append(fields, paths...)...)
	case len(paths) > 0:
		// mount_invalid carries no errors[] (problem.Write); the detail names
		// the members.
		names := make([]string, 0, len(paths))
		for _, f := range paths {
			names = append(names, strings.TrimPrefix(f.Pointer, "/"))
		}
		return problem.New(apierrors.MountInvalid, strings.Join(names, " and ")+" breaks the path rules: absolute, normalized UTF-8, "+
			"every segment at most 255 bytes, at most 4096 bytes, no control character; a target is neither a system path of the container nor "+MountDataDir+" itself.")
	}
	return nil
}

func itoa(i int) string { return strconv.Itoa(i) }

const mountColumns = `m.id, m.name, m.description, m.source_path, m.target_path, m.read_only, m.user_mountable, m.created_at,
 coalesce((SELECT array_agg(n.node_id ORDER BY n.node_id) FROM infra.mount_nodes n WHERE n.mount_id = m.id), '{}'),
 coalesce((SELECT array_agg(e.egg_id ORDER BY e.egg_id) FROM infra.mount_eggs e WHERE e.mount_id = m.id), '{}')`

func scanMount(row pgx.Row) (Mount, error) {
	var m Mount
	err := row.Scan(&m.ID, &m.Name, &m.Description, &m.SourcePath, &m.TargetPath, &m.ReadOnly, &m.UserMountable, &m.CreatedAt, &m.NodeIDs, &m.EggIDs)
	return m, err
}

func collectMounts(rows pgx.Rows) ([]Mount, error) {
	defer rows.Close()
	out := []Mount{}
	for rows.Next() {
		m, err := scanMount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListMounts returns at most limit mounts sorted by name after the mount
// after (the cursor; an unknown cursor is 422).
func (s *Service) ListMounts(ctx context.Context, after string, limit int) ([]Mount, error) {
	if after != "" {
		var ok bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM infra.mounts WHERE id = $1)`, after).Scan(&ok); err != nil {
			return nil, mountErr("cursor", err)
		}
		if !ok {
			return nil, problem.Validation(problem.Field("/cursor", apierrors.ValidationFailed))
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT `+mountColumns+` FROM infra.mounts m
 WHERE $1 = '' OR (m.name, m.id) > (SELECT a.name, a.id FROM infra.mounts a WHERE a.id = $1)
 ORDER BY m.name, m.id LIMIT $2`, after, limit)
	if err != nil {
		return nil, mountErr("list", err)
	}
	list, err := collectMounts(rows)
	return list, mountErr("list", err)
}

// AllMounts returns every mount sorted by name (at most MaxMounts).
func (s *Service) AllMounts(ctx context.Context, dbtx db.DBTX) ([]Mount, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	rows, err := dbtx.Query(ctx, `SELECT `+mountColumns+` FROM infra.mounts m ORDER BY m.name, m.id`)
	if err != nil {
		return nil, mountErr("list", err)
	}
	list, err := collectMounts(rows)
	return list, mountErr("list", err)
}

// GetMount reads a mount; lock is "" or a row lock clause (FOR SHARE, …).
func (s *Service) GetMount(ctx context.Context, dbtx db.DBTX, id, lock string) (Mount, error) {
	if !ids.Valid(ids.Mount, id) {
		return Mount{}, ErrMountNotFound
	}
	if dbtx == nil {
		dbtx = s.pool
	}
	if lock != "" {
		// The lock first: the restriction lists are read after it.
		var got string
		if err := dbtx.QueryRow(ctx, `SELECT id FROM infra.mounts WHERE id = $1 `+lock, id).Scan(&got); err != nil {
			if db.IsNoRows(err) {
				return Mount{}, ErrMountNotFound
			}
			return Mount{}, mountErr("lock", err)
		}
	}
	m, err := scanMount(dbtx.QueryRow(ctx, `SELECT `+mountColumns+` FROM infra.mounts m WHERE m.id = $1`, id))
	if db.IsNoRows(err) {
		return Mount{}, ErrMountNotFound
	}
	return m, mountErr("get", err)
}

// MountsByID reads the given mounts, each locked FOR SHARE in ID order (an
// enable: the mount cannot change or disappear before commit). Missing IDs
// are absent from the result.
func (s *Service) MountsByID(ctx context.Context, tx pgx.Tx, idList []string) (map[string]Mount, error) {
	sorted := slices.Clone(idList)
	slices.Sort(sorted)
	if _, err := tx.Exec(ctx, `SELECT id FROM infra.mounts WHERE id = ANY($1) ORDER BY id FOR SHARE`, sorted); err != nil {
		return nil, mountErr("lock", err)
	}
	rows, err := tx.Query(ctx, `SELECT `+mountColumns+` FROM infra.mounts m WHERE m.id = ANY($1)`, sorted)
	if err != nil {
		return nil, mountErr("read", err)
	}
	list, err := collectMounts(rows)
	if err != nil {
		return nil, mountErr("read", err)
	}
	out := make(map[string]Mount, len(list))
	for _, m := range list {
		out[m.ID] = m
	}
	return out, nil
}

// CreateMount stores a new mount (admin.mounts.manage, decided by the
// caller) and records admin:mount.create. Names are unique and an instance
// has at most MaxMounts mounts (409 conflict).
func (s *Service) CreateMount(ctx context.Context, subj authz.Subject, in MountInput) (Mount, error) {
	if in.Name == nil || in.SourcePath == nil || in.TargetPath == nil {
		var fields []problem.FieldError
		for name, v := range map[string]*string{"/name": in.Name, "/source_path": in.SourcePath, "/target_path": in.TargetPath} {
			if v == nil {
				fields = append(fields, problem.Field(name, apierrors.ValidationFailed))
			}
		}
		slices.SortFunc(fields, func(a, b problem.FieldError) int { return strings.Compare(a.Pointer, b.Pointer) })
		return Mount{}, problem.Validation(fields...)
	}
	if err := validateMount(in); err != nil {
		return Mount{}, err
	}
	m := Mount{ID: ids.New(ids.Mount), Name: *in.Name, SourcePath: *in.SourcePath, TargetPath: *in.TargetPath, ReadOnly: true,
		NodeIDs: []string{}, EggIDs: []string{}, CreatedAt: s.clock.Now().UTC().Truncate(time.Microsecond)}
	if in.Description != nil {
		m.Description = *in.Description
	}
	if in.ReadOnly != nil {
		m.ReadOnly = *in.ReadOnly
	}
	if in.UserMountable != nil {
		m.UserMountable = *in.UserMountable
	}
	if in.NodeIDs != nil {
		m.NodeIDs = sortedIDs(*in.NodeIDs)
	}
	if in.EggIDs != nil {
		m.EggIDs = sortedIDs(*in.EggIDs)
	}
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockMountNodes(ctx, tx, m.NodeIDs); err != nil {
			return err
		}
		// S-11: the count and the insert under one lock.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('infra.mounts.create', 0))`); err != nil {
			return mountErr("lock", err)
		}
		var n int
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT count(*), coalesce(bool_or(name = $1), false) FROM infra.mounts`, m.Name).Scan(&n, &taken); err != nil {
			return mountErr("count", err)
		}
		switch {
		case taken:
			return problem.New(apierrors.Conflict, "A mount with this name exists.")
		case n >= MaxMounts:
			return problem.New(apierrors.Conflict, "The instance has the maximum of 256 mounts.")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO infra.mounts (id, name, description, source_path, target_path, read_only, user_mountable, created_at)
 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, m.ID, m.Name, m.Description, m.SourcePath, m.TargetPath, m.ReadOnly, m.UserMountable, m.CreatedAt); err != nil {
			if db.IsUniqueViolation(err) {
				return problem.New(apierrors.Conflict, "A mount with this name exists.")
			}
			return mountErr("insert", err)
		}
		if err := writeRestrictions(ctx, tx, m.ID, m.NodeIDs, m.EggIDs, nil, true, true); err != nil {
			return err
		}
		p, err := activity.Properties(genactivity.AdminMountCreateProperties{Name: m.Name, ReadOnly: m.ReadOnly, UserMountable: m.UserMountable})
		if err != nil {
			return err
		}
		return s.record(ctx, tx, activity.With(activity.Origin(ctx, subj), genactivity.AdminMountCreate, p, genactivity.Subject{Type: "mount", ID: m.ID}))
	})
	if err != nil {
		return Mount{}, err
	}
	return m, nil
}

// UpdateMount changes a mount (admin.mounts.manage, decided by the caller):
// hooks apply the change to the servers it is enabled on in the same
// transaction (D15: config_pending_restart, removal where it no longer
// fits). An unchanged mount records nothing.
func (s *Service) UpdateMount(ctx context.Context, subj authz.Subject, id string, in MountInput, hooks MountHooks) (Mount, error) {
	if err := validateMount(in); err != nil {
		return Mount{}, err
	}
	var out Mount
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if in.NodeIDs != nil {
			if err := lockMountNodes(ctx, tx, *in.NodeIDs); err != nil {
				return err
			}
		}
		cur, err := s.GetMount(ctx, tx, id, "FOR NO KEY UPDATE")
		if err != nil {
			return err
		}
		out, err = s.changeMount(ctx, tx, subj, cur, in, hooks)
		return err
	})
	if err != nil {
		return Mount{}, err
	}
	return out, nil
}

// changeMount is UpdateMount on the locked mount cur.
func (s *Service) changeMount(ctx context.Context, tx pgx.Tx, subj authz.Subject, cur Mount, in MountInput, hooks MountHooks) (Mount, error) {
	next := cur
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&next.Name, in.Name)
	set(&next.Description, in.Description)
	set(&next.SourcePath, in.SourcePath)
	set(&next.TargetPath, in.TargetPath)
	if in.ReadOnly != nil {
		next.ReadOnly = *in.ReadOnly
	}
	if in.UserMountable != nil {
		next.UserMountable = *in.UserMountable
	}
	if in.NodeIDs != nil {
		next.NodeIDs = sortedIDs(*in.NodeIDs)
	}
	if in.EggIDs != nil {
		next.EggIDs = sortedIDs(*in.EggIDs)
	}
	nodesChanged, eggsChanged := !slices.Equal(next.NodeIDs, cur.NodeIDs), !slices.Equal(next.EggIDs, cur.EggIDs)
	changed := activity.Changed(activity.Field("name", next.Name != cur.Name), activity.Field("description", next.Description != cur.Description),
		activity.Field("source_path", next.SourcePath != cur.SourcePath), activity.Field("target_path", next.TargetPath != cur.TargetPath),
		activity.Field("read_only", next.ReadOnly != cur.ReadOnly), activity.Field("user_mountable", next.UserMountable != cur.UserMountable),
		activity.Field("node_ids", nodesChanged), activity.Field("egg_ids", eggsChanged))
	if len(changed) == 0 {
		return next, nil
	}
	if next.Name != cur.Name {
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM infra.mounts WHERE name = $1 AND id <> $2)`, next.Name, cur.ID).Scan(&taken); err != nil {
			return Mount{}, mountErr("name", err)
		}
		if taken {
			return Mount{}, problem.New(apierrors.Conflict, "A mount with this name exists.")
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE infra.mounts SET name = $2, description = $3, source_path = $4, target_path = $5, read_only = $6,
 user_mountable = $7 WHERE id = $1`, cur.ID, next.Name, next.Description, next.SourcePath, next.TargetPath, next.ReadOnly, next.UserMountable); err != nil {
		if db.IsUniqueViolation(err) {
			return Mount{}, problem.New(apierrors.Conflict, "A mount with this name exists.")
		}
		return Mount{}, mountErr("update", err)
	}
	// Review F4: an egg ID the mount already holds may name a deleted egg
	// (decision 2); keeping it must not force the admin to widen.
	if err := writeRestrictions(ctx, tx, cur.ID, next.NodeIDs, next.EggIDs, cur.EggIDs, nodesChanged, eggsChanged); err != nil {
		return Mount{}, err
	}
	if hooks != nil {
		if err := hooks.MountChanged(ctx, tx, cur, next); err != nil {
			return Mount{}, err
		}
	}
	p, err := activity.Properties(genactivity.AdminMountUpdateProperties{Changed: changed})
	if err != nil {
		return Mount{}, err
	}
	return next, s.record(ctx, tx, activity.With(activity.Origin(ctx, subj), genactivity.AdminMountUpdate, p, genactivity.Subject{Type: "mount", ID: cur.ID}))
}

// MountLinks adds and removes single nodes and eggs of a mount's restrictions.
type MountLinks struct {
	AddNodes, RemoveNodes, AddEggs, RemoveEggs []string
}

// normalized returns l with sorted lists without duplicates, each of at most
// MaxMountRestrictions IDs.
func (l MountLinks) normalized() (MountLinks, error) {
	var fields []problem.FieldError
	for _, f := range []struct {
		ptr  string
		list *[]string
	}{{"/node_ids", &l.AddNodes}, {"/node_ids", &l.RemoveNodes}, {"/egg_ids", &l.AddEggs}, {"/egg_ids", &l.RemoveEggs}} {
		if *f.list = sortedIDs(*f.list); len(*f.list) > MaxMountRestrictions {
			fields = append(fields, problem.Field(f.ptr, apierrors.ValidationFailed))
		}
	}
	if len(fields) > 0 {
		return MountLinks{}, problem.Validation(fields...)
	}
	return l, nil
}

// errLastLink: an empty restriction allows every node or egg, so taking the
// last entry away would open the mount to all of them.
var errLastLink = problem.New(apierrors.Conflict, "The last node or egg of a mount cannot be removed, because the mount would then be allowed on every one.")

// ChangeMountLinks changes the restrictions of a mount entry by entry
// (admin.mounts.manage, decided by the caller; TASK-0529). Unlike UpdateMount
// it reads the lists under the lock of the mount, so two changes at the same
// time both count. The first entry of an empty list restricts the mount to it.
func (s *Service) ChangeMountLinks(ctx context.Context, subj authz.Subject, id string, links MountLinks, hooks MountHooks) (Mount, error) {
	links, err := links.normalized()
	if err != nil {
		return Mount{}, err
	}
	var out Mount
	err = db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockMountNodes(ctx, tx, links.AddNodes); err != nil {
			return err
		}
		cur, err := s.GetMount(ctx, tx, id, "FOR NO KEY UPDATE")
		if err != nil {
			return err
		}
		nodes, nodesOK := linked(cur.NodeIDs, links.AddNodes, links.RemoveNodes)
		eggs, eggsOK := linked(cur.EggIDs, links.AddEggs, links.RemoveEggs)
		if !nodesOK || !eggsOK {
			return errLastLink
		}
		in := MountInput{NodeIDs: &nodes, EggIDs: &eggs}
		if err := validateMount(in); err != nil {
			return err
		}
		out, err = s.changeMount(ctx, tx, subj, cur, in, hooks)
		return err
	})
	if err != nil {
		return Mount{}, err
	}
	return out, nil
}

// linked returns cur with the added and without the removed IDs; ok is false
// if a restriction would become empty.
func linked(cur, add, remove []string) (out []string, ok bool) {
	out = slices.DeleteFunc(slices.Clone(cur), func(id string) bool { return slices.Contains(remove, id) })
	for _, id := range add {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, len(out) > 0 || len(cur) == 0
}

// DeleteMount removes a mount from every server and deletes it
// (admin.mounts.manage, decided by the caller); hooks refuse while a server
// it is enabled on transfers (D47(4)).
func (s *Service) DeleteMount(ctx context.Context, subj authz.Subject, id string, hooks MountHooks) error {
	return db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		m, err := s.GetMount(ctx, tx, id, "FOR UPDATE")
		if err != nil {
			return err
		}
		if hooks != nil {
			if err := hooks.MountDeleting(ctx, tx, m); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM infra.mounts WHERE id = $1`, m.ID); err != nil {
			return mountErr("delete", err)
		}
		p, err := activity.Properties(genactivity.AdminMountDeleteProperties{Name: m.Name})
		if err != nil {
			return err
		}
		return s.record(ctx, tx, activity.With(activity.Origin(ctx, subj), genactivity.AdminMountDelete, p, genactivity.Subject{Type: "mount", ID: m.ID}))
	})
}

// lockMountNodes locks the nodes of a restriction, which must exist, else 422
// on the list. FOR SHARE, not the FOR KEY SHARE of the foreign key: the end of
// a transfer reads the restrictions while it holds the node with LockNode.
func lockMountNodes(ctx context.Context, tx pgx.Tx, nodeIDs []string) error {
	return known(ctx, tx, `SELECT id FROM infra.nodes WHERE id = ANY($1) ORDER BY id FOR SHARE`, "/node_ids", nodeIDs)
}

// writeRestrictions replaces the node and egg restrictions of a mount. The
// caller holds the nodes (lockMountNodes); the eggs must exist (FOR SHARE),
// else 422 on the list. keptEggs are the egg IDs the mount already holds:
// they may name deleted eggs and stay allowed.
func writeRestrictions(ctx context.Context, tx pgx.Tx, mountID string, nodeIDs, eggIDs, keptEggs []string, nodes, eggs bool) error {
	if eggs {
		fresh := slices.DeleteFunc(slices.Clone(eggIDs), func(id string) bool { return slices.Contains(keptEggs, id) })
		if err := known(ctx, tx, `SELECT id FROM eggs.eggs WHERE id = ANY($1) ORDER BY id FOR SHARE`, "/egg_ids", fresh); err != nil {
			return err
		}
	}
	if nodes {
		if _, err := tx.Exec(ctx, `DELETE FROM infra.mount_nodes WHERE mount_id = $1 AND NOT (node_id = ANY($2))`, mountID, nodeIDs); err != nil {
			return mountErr("restrict nodes", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO infra.mount_nodes (mount_id, node_id) SELECT $1, unnest($2::text[]) ON CONFLICT DO NOTHING`, mountID, nodeIDs); err != nil {
			return mountErr("restrict nodes", err)
		}
	}
	if eggs {
		if _, err := tx.Exec(ctx, `DELETE FROM infra.mount_eggs WHERE mount_id = $1 AND NOT (egg_id = ANY($2))`, mountID, eggIDs); err != nil {
			return mountErr("restrict eggs", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO infra.mount_eggs (mount_id, egg_id) SELECT $1, unnest($2::text[]) ON CONFLICT DO NOTHING`, mountID, eggIDs); err != nil {
			return mountErr("restrict eggs", err)
		}
	}
	return nil
}

func known(ctx context.Context, tx pgx.Tx, sql, ptr string, want []string) error {
	if len(want) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, sql, want)
	if err != nil {
		return mountErr("restrictions", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return mountErr("restrictions", err)
	}
	for _, id := range want {
		if !slices.Contains(got, id) {
			return problem.Validation(problem.Field(ptr, apierrors.ValidationFailed))
		}
	}
	return nil
}

func sortedIDs(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

func mountErr(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("infra: mount %s: %w", op, err)
}
