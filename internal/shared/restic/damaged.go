package restic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"slices"
)

// ErrNotForgotten reports a snapshot that restic forget left in the repository
// although its file is not proven to be damaged. It is not deleted.
var ErrNotForgotten = errors.New("restic forget left an intact snapshot")

// SnapshotDigest is the name that restic gives a snapshot file with this
// content: the SHA-256 of the stored bytes.
func SnapshotDigest(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// RemoveDamaged removes the file of a snapshot that restic forget left behind.
// Runner.Forget skips a snapshot that restic cannot read, and prune fails as long
// as the file is there. The file is only removed when two reads agree on
// its content, since one bad read may be a fault of the backend, and when that
// content is not the one its name stands for or, for a file whose content does
// match its name, when undescribed (Undescribed) says that restic cannot make a
// snapshot of it. Otherwise it stays, and the snapshot counts as not deleted.
// The caller was asked to delete this snapshot and holds the repository.
func RemoveDamaged(id string, digest func() (string, error), undescribed func() (bool, error), remove func() error) error {
	first, err := digest()
	if err != nil {
		return err
	}
	second, err := digest()
	if err != nil {
		return err
	}
	if second != first {
		return ErrNotForgotten
	}
	if first == id {
		if damaged, err := undescribed(); err != nil {
			return err
		} else if !damaged {
			return ErrNotForgotten
		}
	}
	return remove()
}

// Undescribed reports whether restic cannot describe a snapshot although the
// repository and its key work: cat fails for this snapshot alone, and a listing
// after it opens the repository with the same key and still has the snapshot.
func (r *Runner) Undescribed(ctx context.Context, repo Repo, id string) (bool, error) {
	return Undescribed(id, func() error { _, err := r.CatSnapshot(ctx, repo, id); return err },
		func(fn func(string) error) error { return r.ListSnapshotIDs(ctx, repo, fn) })
}

// Undescribed is Runner.Undescribed for a caller with its own runner.
func Undescribed(id string, cat func() error, list func(func(string) error) error) (bool, error) {
	if err := cat(); err == nil {
		return false, nil
	} else if !errors.Is(err, ErrSnapshot) {
		return false, err
	}
	listed := false
	err := list(func(got string) error { listed = listed || got == id; return nil })
	return listed && err == nil, err
}

// maxDamaged bounds the snapshots that DamagedSnapshots reads one by one.
const maxDamaged = 10

// DamagedSnapshots names snapshots that restic lists but cannot describe, at
// most maxDamaged of them. The caller holds the repository exclusively.
func (r *Runner) DamagedSnapshots(ctx context.Context, repo Repo) ([]string, error) {
	return damagedSnapshots(func(fn func(string) error) error { return r.ListSnapshotIDs(ctx, repo, fn) },
		func() ([]Snapshot, error) { return r.Snapshots(ctx, repo, "") },
		func(id string) (Snapshot, error) { return r.CatSnapshot(ctx, repo, id) })
}

func damagedSnapshots(list func(func(string) error) error, readable func() ([]Snapshot, error), cat func(string) (Snapshot, error)) (damaged []string, err error) {
	unread := map[string]bool{}
	if err := list(func(id string) error { unread[id] = true; return nil }); err != nil {
		return nil, err
	}
	snapshots, err := readable()
	if err != nil && !crashed(err) { // after a crash cat tells which one it was
		return nil, err
	}
	for _, s := range snapshots {
		delete(unread, s.ID)
	}
	for _, id := range slices.Sorted(maps.Keys(unread)) {
		if len(damaged) == maxDamaged {
			break
		}
		if _, err := cat(id); errors.Is(err, ErrSnapshot) {
			damaged = append(damaged, id)
		} else if err != nil {
			return nil, err
		}
	}
	return damaged, nil
}
