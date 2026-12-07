//go:build linux || darwin

package fs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

type VerifyLimits = RestoreLimits

type TreeStats struct {
	Entries, Files, Directories, Symlinks, Bytes int64
}

// VerifyTree checks the complete private tree, then durably seals it and stores
// hardlink provenance in an identity-bound recovery file. Staging writes are
// refused after sealing. The live root is never read or changed here.
// The caller must hold the restore fence and finish all extraction streams.
// Admission must include the seal allowance in quota and funding: 2048 bytes
// plus 64 bytes per multiply-linked inode, rounded up to filesystem blocks,
// plus two filesystem blocks for metadata. This call allocates that allowance
// and checkpoints funding; it is not a read-only validation operation.
func (r *Root) VerifyTree(ctx context.Context, rec TempRecord, lim VerifyLimits) (stats TreeStats, err error) {
	lim, err = lim.normalized(r.QuotaBytes())
	if err != nil {
		return stats, err
	}
	ctx, cancel := context.WithTimeout(ctx, lim.MaxDuration)
	defer cancel()
	// Refuse before joining callback serialization when a private stream is
	// parked outside the metadata gate. Its payload must not outlive sealing.
	if r.restoreStreamsActive() {
		return stats, ErrBusy
	}
	r.usageState.repair.mu.Lock()
	owner := r.usageState.repair.fence
	r.usageState.repair.mu.Unlock()
	ctx, finish, err := r.restoreOperationDuration(ctx, owner, lim.MaxDuration)
	if err != nil {
		return stats, failure("verify", ".", err)
	}
	defer finish(&err)
	// Recheck under the gate: a writer may have entered after the fast check.
	if r.restoreStreamsActive() {
		return stats, ErrBusy
	}
	if err = r.refuseStartedPurge(ctx); err != nil {
		return stats, err
	}
	dir, err := r.openStaging(rec)
	if err != nil {
		return stats, failure("verify", ".", err)
	}
	defer func() { _ = dir.Close() }()
	stats, links, err := r.verifyRestoreTree(ctx, dir, lim)
	if err == nil {
		err = r.sealRestore(ctx, owner, rec, stats, links)
	}
	return stats, failure("verify", ".", err)
}

// restoreVerifyVisit is a work-count seam for the bounded-publication tests.
var restoreVerifyVisit = func() {}

// Complete verification happens once before publication; subsequent steps only
// inspect names they consume and consult the sealed hardlink index by pread.
func (r *Root) verifyRestoreTree(ctx context.Context, dir *os.File, lim VerifyLimits) (TreeStats, map[Identity]restoreInode, error) {
	stats := TreeStats{}
	links := make(map[Identity]restoreInode)
	var memory int64
	roots := []*os.File{dir}
	err := restoreWalk(ctx, dir, "", lim, func(parent *os.File, name, rel string, st unix.Stat_t) error {
		restoreVerifyVisit()
		stats.Entries++
		if stats.Entries > lim.MaxEntries {
			return ErrLimitExceeded
		}
		if int(st.Uid) != r.cfg.Options.Owner.UID || int(st.Gid) != r.cfg.Options.Owner.GID {
			return ErrPermission
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFREG:
			if st.Mode&07000 != 0 || st.Size < 0 {
				return ErrNotRegular
			}
			id := identityOf(st)
			old := links[id]
			if old.seen == 0 {
				if st.Size > lim.MaxTotalBytes-stats.Bytes {
					return ErrLimitExceeded
				}
				stats.Bytes += st.Size
				old.links, old.size = restoreLinkCount(st.Nlink), st.Size
			} else if old.links != restoreLinkCount(st.Nlink) || old.size != st.Size {
				return ErrIdentityUnproven
			}
			if st.Nlink > 1 {
				if old.seen == 0 {
					if restoreLinkMemory > lim.MaxMemoryBytes-memory {
						return &RestoreMemoryError{LimitBytes: lim.MaxMemoryBytes}
					}
					memory += restoreLinkMemory
				}
				old.seen++
				links[id] = old
			}
			stats.Files++
		case unix.S_IFDIR:
			if st.Mode&07000 != 0 {
				return ErrNotRegular
			}
			stats.Directories++
		case unix.S_IFLNK:
			buf := make([]byte, lim.MaxLinkBytes+1)
			n, e := unix.Readlinkat(int(parent.Fd()), name, buf)
			if e != nil {
				return e
			}
			if n > lim.MaxLinkBytes {
				return ErrLimitExceeded
			}
			if e = restoreResolve(ctx, roots, string(buf[:n]), rel, lim); e != nil {
				return e
			}
			stats.Symlinks++
		default:
			return ErrNotRegular
		}
		return nil
	})
	if err == nil {
		for _, v := range links {
			if v.seen != v.links {
				err = ErrHardlinkRefused
				break
			}
		}
	}
	return stats, links, err
}

func restoreLinkCount[T ~uint16 | ~uint32 | ~uint64](n T) uint64 { return uint64(n) }

// restoreWalk holds at most 257 directory descriptors, checks identities and
// never opens a symlink or special file. Only the trusted restore uses D35's
// larger structural limits; tenant-facing validation stays at depth 64.
func restoreWalk(ctx context.Context, dir *os.File, relative string, lim RestoreLimits, visit func(*os.File, string, string, unix.Stat_t) error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, e := dir.Readdirnames(256)
		if e != nil && !errors.Is(e, io.EOF) {
			return e
		}
		for _, name := range entries {
			rel := name
			if relative != "" {
				rel = relative + "/" + name
			}
			if err := restorePath(rel, lim); err != nil {
				return err
			}
			var st unix.Stat_t
			if err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return err
			}
			if err := visit(dir, name, rel, st); err != nil {
				return err
			}
			if st.Mode&unix.S_IFMT == unix.S_IFDIR {
				child, err := openTreeFile(dir, name, st)
				if err != nil {
					return err
				}
				err = restoreWalk(ctx, child, rel, lim, visit)
				_ = child.Close()
				if err != nil {
					return err
				}
			}
		}
		if errors.Is(e, io.EOF) {
			return nil
		}
	}
}

// Budget bounds one destructive step, with the existing purge ceilings.
type Budget = PurgeBudget
type PublishMode string

const (
	PublishReplace   PublishMode = "replace"
	PublishOverwrite PublishMode = "overwrite"
)

var ErrPublishCursor = errors.New("restore publish cursor refused")

// PublishCursor binds a resumable publish to its owner, both directory
// identities and mode. There is no volatile traversal offset: consumed source
// names are the durable progress, so replay after any rename is idempotent.
type PublishCursor struct{ state publishState }
type publishState struct {
	Version             int
	Root, Stage, Parent Identity
	RootID, Name, Fence string
	Mode                PublishMode
	Steps               uint64
	Done                bool
}

func (c PublishCursor) IsZero() bool    { return c.state == publishState{} }
func (c PublishCursor) Visited() uint64 { return c.state.Steps }
func (c PublishCursor) MarshalBinary() ([]byte, error) {
	if c.IsZero() {
		return []byte{}, nil
	}
	if !validPublishState(c.state) {
		return nil, ErrPublishCursor
	}
	b, err := json.Marshal(c.state)
	if err != nil {
		return nil, ErrPublishCursor
	}
	sum := sha256.Sum256(b)
	return append(b, sum[:16]...), nil
}
func (c *PublishCursor) UnmarshalBinary(b []byte) error {
	if len(b) == 0 {
		*c = PublishCursor{}
		return nil
	}
	if len(b) > 4096 || len(b) < 17 {
		return ErrPublishCursor
	}
	body, checksum := b[:len(b)-16], b[len(b)-16:]
	sum := sha256.Sum256(body)
	if !bytes.Equal(checksum, sum[:16]) {
		return ErrPublishCursor
	}
	var s publishState
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if d.Decode(&s) != nil || d.Decode(new(json.RawMessage)) != io.EOF || !validPublishState(s) {
		return ErrPublishCursor
	}
	*c = PublishCursor{state: s}
	return nil
}
func validPublishState(s publishState) bool {
	return s.Version == 1 && s.Root != "" && s.Stage != "" && s.Parent != "" && len(s.Root) <= 128 && len(s.Stage) <= 128 && len(s.Parent) <= 128 && len(s.RootID) <= 128 && validRecoveryName(s.Name) && validPurgeName(s.Fence) && len(s.Fence) <= 200 && (s.Mode == PublishReplace || s.Mode == PublishOverwrite)
}

func stepBudget(b Budget) (Budget, error) {
	if b.Entries < 0 || b.Entries > purgeMaxEntries || b.Duration < 0 || b.Duration > purgeMaxDuration {
		return b, ErrInvalidArgument
	}
	if b.Entries == 0 {
		b.Entries = purgeDefaultEntries
	}
	if b.Duration == 0 {
		b.Duration = purgeDefaultDuration
	}
	return b, nil
}

// PurgeFenced empties the pinned live root without reopening its host path.
// It reuses the same bounded, no-follow purge walker as server deletion.
func (r *Root) PurgeFenced(ctx context.Context, owner *FenceOwner, cursor PurgeCursor, budget Budget) (PurgeCursor, bool, error) {
	ctx, done, err := r.ownerEnter(ctx, owner)
	if err != nil {
		return cursor, false, failure("purge-fenced", ".", err)
	}
	defer done()
	if err = r.refuseStartedPurge(ctx); err != nil {
		return cursor, false, err
	}
	budget, err = stepBudget(budget)
	if err != nil {
		return cursor, false, err
	}
	dir, err := openAt(int(r.dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return cursor, false, failure("purge-fenced", ".", err)
	}
	defer func() { _ = dir.Close() }()
	var st unix.Stat_t
	if err = unix.Fstat(int(dir.Fd()), &st); err != nil {
		return cursor, false, failure("purge-fenced", ".", err)
	}
	c := cursor
	name := "fenced-" + owner.id
	if c.IsZero() {
		c = PurgeCursor{bound: true, keepRoot: true, rootBound: true, parentDev: idBits(st.Dev), parentIno: idBits(st.Ino), rootDev: idBits(st.Dev), rootIno: idBits(st.Ino), name: name}
	}
	if !c.bound || !c.keepRoot || !c.rootBound || c.rootRemoved || c.name != name || c.parentDev != idBits(st.Dev) || c.rootDev != idBits(st.Dev) || c.parentIno != idBits(st.Ino) || c.rootIno != idBits(st.Ino) {
		return cursor, false, ErrPurgeCursor
	}
	w := purgeWalk{ctx: ctx, c: &c, budget: budget, opts: PurgeOptions{now: time.Now, hook: func(string) error { return nil }}, start: time.Now(), root: dir}
	finished, err := w.empty()
	if err == nil {
		err = dir.Sync()
	}
	if finished && err == nil {
		c.contentsDone = true
	}
	if w.visits > 0 {
		// Keep the old cached charge as a conservative bound until final
		// cleanup. Scanning both live and staging trees here could exceed
		// ScanBudget for two individually valid maximum-size trees. Quota-
		// consuming writes fail closed; publication only moves existing data.
		r.invalidate(ErrUsageUnknown)
	}
	return c, finished && err == nil, r.writeFailure("purge-fenced", ".", err)
}

// restorePublishEffect is a crash seam, called after each durable mutation.
// Tests return an error once, then replay the last persisted cursor.
var restorePublishEffect = func(string) error { return nil }

// PublishTree requires a sealed record. Before the first effect it durably
// records publication in TempManifest, bound to this stage, root, mode and fence.
// Replace requires an empty root only before that marker exists; zero-cursor
// replay thereafter resumes without re-purge. Directory contents move in bounded
// steps, with every entry checked immediately before its effect.
func (r *Root) PublishTree(ctx context.Context, owner *FenceOwner, rec TempRecord, mode PublishMode, cursor PublishCursor, budget Budget) (out PublishCursor, finished bool, err error) {
	ctx, finish, err := r.restoreOperation(ctx, owner)
	if err != nil {
		return cursor, false, failure("publish-tree", ".", err)
	}
	defer finish(&err)
	budget, err = stepBudget(budget)
	if err != nil {
		return cursor, false, err
	}
	if mode != PublishReplace && mode != PublishOverwrite {
		return cursor, false, ErrInvalidArgument
	}
	if rec.RootID != r.cfg.RootID || rec.Kind != TempStaging || !rec.Confirmed() || !validRecoveryName(rec.Name) {
		return cursor, false, ErrIdentityUnproven
	}
	if err = r.proveParent(rec); err != nil {
		return cursor, false, failure("publish-tree", ".", err)
	}
	c := cursor
	bound := publishState{Version: 1, Root: Identity(r.key), Stage: rec.ID, Parent: rec.ParentID, RootID: rec.RootID, Name: rec.Name, Fence: owner.id, Mode: mode}
	started, err := r.publicationRecord(ctx, owner, rec, mode)
	if err != nil {
		return cursor, false, err
	}
	if c.IsZero() {
		if mode == PublishReplace && !started {
			root, e := openAt(int(r.dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
			if e != nil {
				return cursor, false, e
			}
			names, e := root.Readdirnames(1)
			_ = root.Close()
			if len(names) > 0 {
				return cursor, false, ErrNotEmpty
			}
			if !errors.Is(e, io.EOF) {
				return cursor, false, e
			}
		}
		c.state = bound
	} else {
		test := c.state
		test.Steps = 0
		test.Done = false
		if test != bound {
			return cursor, false, ErrPublishCursor
		}
	}
	stage, err := r.openStaging(rec)
	if err != nil {
		return cursor, false, failure("publish-tree", ".", err)
	}
	defer func() { _ = stage.Close() }()
	if c.state.Done {
		names, e := stage.Readdirnames(1)
		if len(names) != 0 {
			return cursor, false, ErrPublishCursor
		}
		if !errors.Is(e, io.EOF) {
			return cursor, false, failure("publish-tree", ".", e)
		}
		return c, true, nil
	}
	seal, err := r.readRestoreSeal(ctx, rec)
	if err != nil {
		return c, false, failure("publish-tree", ".", err)
	}
	defer func() { _ = seal.file.Close() }()
	lim, _ := (VerifyLimits{MaxTotalBytes: 1}).normalized(1)
	if !started {
		if !cursor.IsZero() {
			return cursor, false, ErrPublishCursor
		}
		if err = r.markPublication(ctx, owner, rec, mode); err != nil {
			return c, false, failure("publish-tree", ".", err)
		}
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return c, false, failure("publish-tree", ".", err)
	}
	token, err := r.reserve(ctx, 0, false)
	if err != nil {
		return c, false, r.writeFailure("publish-tree", ".", err)
	}
	defer token.release()
	if err = token.checkPolicy(); err != nil {
		return c, false, r.writeFailure("publish-tree", ".", err)
	}
	w := publishWalk{root: r, owner: owner, ctx: ctx, budget: budget, start: time.Now(), block: block, stage: stage, lim: lim, seal: seal}
	finished, err = w.move(stage, r.dir, "", 0, nil)
	c.state.Steps += w.steps
	if err == nil && finished {
		// Keep the empty, identity-proven anchor and manifest row until
		// Discard. Their existence makes completion replayable even if the
		// caller crashed before persisting its very first cursor. A missing
		// staging record can therefore never be mistaken for successful
		// publication of a tree that was discarded before publishing.
		c.state.Done = true
	}
	return c, c.state.Done, r.writeFailure("publish-tree", ".", err)
}

type publishWalk struct {
	root   *Root
	owner  *FenceOwner
	ctx    context.Context
	budget Budget
	start  time.Time
	block  int64
	visits int
	steps  uint64
	stage  *os.File
	lim    VerifyLimits
	seal   *restoreSeal
}

func (w *publishWalk) spent() bool {
	return w.visits >= w.budget.Entries || (w.visits > 0 && time.Since(w.start) >= w.budget.Duration)
}

func (w *publishWalk) metadata(fn func() error) error {
	token, err := w.root.reserveRestore(w.ctx, w.owner, 2*w.block, 0)
	if err != nil {
		return err
	}
	defer token.release()
	if err = token.checkPolicy(); err != nil {
		return err
	}
	if err = fn(); err != nil {
		return err
	}
	return nil
}

// The fenced container cannot observe this intermediate owner assignment.
// Create the final name directly: a crash leaves a mergeable snapshot path,
// never an unjournaled .halvo-mkdir-* name in the live tree.
func (w *publishWalk) mkdir(dst *os.File, name string, st *unix.Stat_t) error {
	if err := unix.Mkdirat(int(dst.Fd()), name, 0700); err != nil {
		return err
	}
	if err := dst.Sync(); err != nil {
		return err
	}
	if err := restorePublishEffect("directory-allocated"); err != nil {
		return err
	}
	dir, err := openAt(int(dst.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if err = fchown(int(dir.Fd()), w.root.cfg.Options.Owner); err != nil {
		return err
	}
	if err = unix.Fchmod(int(dir.Fd()), 0700); err != nil {
		return err
	}
	if err = unix.Fstat(int(dir.Fd()), st); err != nil {
		return err
	}
	return dir.Sync()
}

// keepTime restores a staging directory's modification time after one of
// its entries left it (SPEC-0011 D44), so a resumed step reads the original
// time again; keep is nil for the staging anchor, whose time is not
// published. A crash between the move and this call only loses that
// directory's time.
func keepTime(src *os.File, keep *unix.Stat_t) error {
	if keep == nil {
		return nil
	}
	return unix.UtimesNanoAt(int(src.Fd()), ".", copyTimes(*keep), 0)
}

// move publishes the entries of the staging directory src into dst. keep is
// src's own metadata (nil for the anchor). Directory modification times are
// applied when a directory is finished, after its last child.
func (w *publishWalk) move(src, dst *os.File, relative string, depth int, keep *unix.Stat_t) (bool, error) {
	if depth > 256 {
		return false, ErrLimitExceeded
	}
	for {
		if err := w.ctx.Err(); err != nil {
			return false, err
		}
		if w.spent() {
			return false, nil
		}
		names, e := src.Readdirnames(1)
		if errors.Is(e, io.EOF) {
			return true, nil
		}
		if e != nil {
			return false, e
		}
		name := names[0]
		rel := name
		if relative != "" {
			rel = relative + "/" + name
		}
		lim, _ := (RestoreLimits{MaxTotalBytes: 1}).normalized(1)
		if e = restorePath(rel, lim); e != nil {
			return false, e
		}
		var source, target unix.Stat_t
		if e = unix.Fstatat(int(src.Fd()), name, &source, unix.AT_SYMLINK_NOFOLLOW); e != nil {
			return false, e
		}
		if int(source.Uid) != w.root.cfg.Options.Owner.UID || int(source.Gid) != w.root.cfg.Options.Owner.GID {
			return false, ErrPermission
		}
		if source.Mode&unix.S_IFMT != unix.S_IFLNK && source.Mode&07000 != 0 {
			return false, ErrNotRegular
		}
		if source.Mode&unix.S_IFMT == unix.S_IFLNK {
			buf := make([]byte, w.lim.MaxLinkBytes+1)
			n, err := unix.Readlinkat(int(src.Fd()), name, buf)
			if err != nil {
				return false, err
			}
			if n > w.lim.MaxLinkBytes {
				return false, ErrLimitExceeded
			}
			if err = restoreResolve(w.ctx, []*os.File{w.stage, w.root.dir}, string(buf[:n]), rel, w.lim); err != nil {
				return false, err
			}
		}
		switch source.Mode & unix.S_IFMT {
		case unix.S_IFREG, unix.S_IFDIR, unix.S_IFLNK:
		default:
			return false, ErrNotRegular
		}
		e = unix.Fstatat(int(dst.Fd()), name, &target, unix.AT_SYMLINK_NOFOLLOW)
		exists := e == nil
		if e != nil && !errors.Is(e, unix.ENOENT) {
			return false, e
		}
		if source.Mode&unix.S_IFMT == unix.S_IFREG {
			if e = w.seal.checkLinks(source); e != nil {
				return false, e
			}
		}
		if source.Mode&unix.S_IFMT == unix.S_IFDIR && (!exists || target.Mode&unix.S_IFMT != unix.S_IFDIR) {
			e = w.metadata(func() error {
				if exists {
					if err := unix.Unlinkat(int(dst.Fd()), name, 0); err != nil {
						return err
					}
					w.root.forget(target)
				}
				if err := w.mkdir(dst, name, &target); err != nil {
					return err
				}
				w.root.remember(target, w.block, true)
				w.root.rememberDirectory(int(dst.Fd()), w.block)
				return dst.Sync()
			})
			if e != nil {
				return false, e
			}
			w.visits++
			w.steps++
			if e = w.owner.restoreMaterialized(0, 2*w.block); e != nil {
				return false, e
			}
			if e = restorePublishEffect("directory-created"); e != nil {
				return false, e
			}
			exists = true
		}
		if exists && source.Mode&unix.S_IFMT == unix.S_IFDIR && target.Mode&unix.S_IFMT == unix.S_IFDIR {
			a, err := openTreeFile(src, name, source)
			if err != nil {
				return false, err
			}
			b, err := openTreeFile(dst, name, target)
			if err != nil {
				_ = a.Close()
				return false, err
			}
			sourceDir := source
			finished, err := w.move(a, b, rel, depth+1, &sourceDir)
			if finished && err == nil && w.spent() {
				_ = b.Close()
				_ = a.Close()
				return false, nil
			}
			if finished && err == nil {
				// Source metadata is applied before its source name disappears.
				err = w.metadata(func() error {
					if e := fchown(int(b.Fd()), w.root.cfg.Options.Owner); e != nil {
						return e
					}
					if e := unix.Fchmod(int(b.Fd()), rawMode(source)&0777); e != nil {
						return e
					}
					if e := unix.UtimesNanoAt(int(b.Fd()), ".", copyTimes(source), 0); e != nil {
						return e
					}
					return b.Sync()
				})
				if err == nil {
					err = proveEntry(src, name, identityOf(source))
				}
				if err == nil {
					err = unix.Unlinkat(int(src.Fd()), name, unix.AT_REMOVEDIR)
				}
				if err == nil {
					err = keepTime(src, keep)
				}
				if err == nil {
					w.root.forget(source)
					w.visits++
					w.steps++
					err = src.Sync()
				}
				if err == nil {
					err = w.owner.restoreMaterialized(0, 2*w.block)
				}
				if err == nil {
					err = restorePublishEffect("directory-merged")
				}
			}
			_ = b.Close()
			_ = a.Close()
			if err != nil || !finished {
				return false, err
			}
			continue
		}
		if exists && target.Mode&unix.S_IFMT == unix.S_IFDIR {
			// Collision cleanup is bounded and replayable from its source
			// name; the purge cursor need not survive because it restarts by
			// discovering already removed/flattened names in this directory.
			pc, finished, err := purge(w.ctx, dst, name, PurgeCursor{}, Budget{Entries: max(1, w.budget.Entries-w.visits), Duration: w.budget.Duration}, PurgeOptions{})
			for range pc.Visited() {
				w.visits++
				w.steps++
			}
			w.root.invalidate(ErrUsageUnknown)
			if err != nil {
				return false, err
			}
			if !finished {
				return false, nil
			}
			// Reconciliation is deferred to Discard after the final staged
			// anchor is removed; no new content allocation occurs here.
			exists = false
			if w.spent() {
				return false, nil
			}
		}
		if e = proveEntry(src, name, identityOf(source)); e != nil {
			return false, e
		}
		if source.Mode&unix.S_IFMT == unix.S_IFDIR && exists {
			// A live symlink or special file is unlinked, never followed.
			if e = unix.Unlinkat(int(dst.Fd()), name, 0); e != nil {
				return false, e
			}
			w.root.forget(target)
			if e = dst.Sync(); e != nil {
				return false, e
			}
			if e = restorePublishEffect("collision-unlinked"); e != nil {
				return false, e
			}
			exists = false
		}
		e = w.metadata(func() error {
			if exists {
				return unix.Renameat(int(src.Fd()), name, int(dst.Fd()), name)
			}
			return renameExclusive(int(src.Fd()), name, int(dst.Fd()), name)
		})
		if e != nil {
			return false, e
		}
		if e = keepTime(src, keep); e != nil {
			return false, e
		}
		if exists {
			w.root.forget(target)
		}
		w.root.rememberDirectory(int(src.Fd()), w.block)
		w.root.rememberDirectory(int(dst.Fd()), w.block)
		w.visits++
		w.steps++
		if e = dst.Sync(); e == nil {
			e = src.Sync()
		}
		if e == nil {
			e = w.owner.restoreMaterialized(0, 2*w.block)
		}
		if e == nil {
			e = restorePublishEffect("entry-moved")
		}
		if e != nil {
			return false, e
		}
	}
}

func proveEntry(parent *os.File, name string, id Identity) error {
	var st unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if identityOf(st) != id {
		return ErrIdentityUnproven
	}
	return nil
}
