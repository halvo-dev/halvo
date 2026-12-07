package restic

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
)

// SnapshotPage is persisted by the caller before its next bounded batch.
type SnapshotPage struct {
	Snapshots   []Snapshot
	NextCursor  string
	CursorReset bool
	Truncated   bool
}
type snapshotCursor struct {
	Last string `json:"last"`
	Hash string `json:"hash"`
}

// EnumerateUnknown fetches metadata only for unknown IDs, at most 1000 per
// invocation. A changed set restarts enumeration; known IDs cost no cat calls.
func (r *Runner) EnumerateUnknown(ctx context.Context, repo Repo, known map[string]bool, cursor string, limit int) (page SnapshotPage, err error) {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	return enumerateUnknown(ctx, known, cursor, limit, func(fn func(string) error) error { return r.ListSnapshotIDs(ctx, repo, fn) }, func(id string) (Snapshot, error) { return r.CatSnapshot(ctx, repo, id) })
}

func enumerateUnknown(ctx context.Context, known map[string]bool, cursor string, limit int, list func(func(string) error) error, cat func(string) (Snapshot, error)) (page SnapshotPage, err error) {
	if limit <= 0 || limit > 1000 || len(cursor) > 512 {
		return page, ErrInput
	}
	ids := make([]string, 0)
	if err = list(func(id string) error {
		if len(ids) >= MaxLines || len(id) != 64 || !validID(id) {
			return ErrBounds
		}
		ids = append(ids, id)
		return ctx.Err()
	}); err != nil {
		return page, err
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	hash := sha256.Sum256([]byte(strings.Join(ids, "\n")))
	setHash := hex.EncodeToString(hash[:])
	start := 0
	if cursor != "" {
		b, e := base64.RawURLEncoding.DecodeString(cursor)
		var c snapshotCursor
		if e != nil || safeJSON(b, &c) != nil || !validID(c.Last) || len(c.Hash) != 64 {
			return page, ErrInput
		}
		i, ok := slices.BinarySearch(ids, c.Last)
		if !ok || c.Hash != setHash {
			page.CursorReset = true
		} else {
			start = i + 1
		}
	}
	last := ""
	for i := start; i < len(ids); i++ {
		id := ids[i]
		last = id
		if known[id] {
			continue
		}
		if e := ctx.Err(); e != nil {
			return page, e
		}
		s, e := cat(id)
		if e != nil {
			return page, e
		}
		page.Snapshots = append(page.Snapshots, s)
		if len(page.Snapshots) == limit {
			page.Truncated = i+1 < len(ids)
			break
		}
	}
	if page.Truncated {
		b, _ := json.Marshal(snapshotCursor{last, setHash})
		page.NextCursor = base64.RawURLEncoding.EncodeToString(b)
	}
	return page, nil
}
