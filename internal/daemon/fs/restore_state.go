//go:build linux || darwin

package fs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

var (
	ErrRestoreSealed     = errors.New("restore staging is sealed")
	ErrRestoreUnverified = errors.New("restore staging is not verified")
	ErrPublishStarted    = errors.New("restore publication has started")
)

// These internal manifest kinds use the existing opaque kind column. No store
// schema change is needed. Recovery leaves them to DiscardRestoreStaging.
const tempRestoreSeal TempKind = "restore-seal-v1"
const tempRestorePublishing TempKind = "restore-publishing-v1:"
const restoreSealHeader = 2048
const restoreSealEntry = 64

type restoreInode struct {
	seen, links uint64
	size        int64
}
type restoreSealHeaderData struct {
	Version             int
	Root, Stage, Parent Identity
	RootID, Name        string
	Count               int
	Stats               TreeStats
}
type restoreSeal struct {
	file   *os.File
	header restoreSealHeaderData
}

func restoreSealName(rec TempRecord) string    { return rec.Name + ".restore-seal" }
func restoreStartedName(rec TempRecord) string { return rec.Name + ".publish-started" }

func (r *Root) restoreStreamsActive() bool {
	r.accounting.Lock()
	defer r.accounting.Unlock()
	return len(r.usageState.temps) != 0
}

func (r *Root) restoreWritable(rec TempRecord) error {
	var st unix.Stat_t
	err := unix.Fstatat(int(r.tmp.Fd()), restoreSealName(rec), &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	return ErrRestoreSealed
}

func (r *Root) restoreRecords(ctx context.Context) ([]TempRecord, error) {
	if r.tmp == nil || r.cfg.TempManifest == nil {
		return nil, ErrNoRecovery
	}
	return r.cfg.TempManifest.List(ctx, r.cfg.RootID)
}

func (r *Root) readRestoreSeal(ctx context.Context, rec TempRecord) (*restoreSeal, error) {
	records, err := r.restoreRecords(ctx)
	if err != nil {
		return nil, err
	}
	var held TempRecord
	for _, item := range records {
		if item.Name == restoreSealName(rec) {
			held = item
			break
		}
	}
	if held.Kind != tempRestoreSeal || !held.Confirmed() {
		return nil, ErrRestoreUnverified
	}
	if err = r.proveParent(held); err != nil {
		return nil, err
	}
	f, err := openAt(int(r.tmp.Fd()), held.Name, unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	refuse := func(err error) (*restoreSeal, error) { _ = f.Close(); return nil, err }
	var st unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &st); err != nil {
		return refuse(err)
	}
	if identityOf(st) != held.ID || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || int(st.Uid) != unix.Geteuid() || st.Mode&07777 != 0600 {
		return refuse(ErrIdentityUnproven)
	}
	buf := make([]byte, restoreSealHeader)
	if _, err = io.ReadFull(f, buf); err != nil {
		return refuse(err)
	}
	sum := sha256.Sum256(buf[:restoreSealHeader-32])
	if !bytes.Equal(sum[:], buf[restoreSealHeader-32:]) {
		return refuse(ErrIdentityUnproven)
	}
	var header restoreSealHeaderData
	if err = json.Unmarshal(bytes.TrimRight(buf[:restoreSealHeader-32], "\x00"), &header); err != nil {
		return refuse(ErrIdentityUnproven)
	}
	if header.Version != 1 || header.Root != Identity(r.key) || header.Stage != rec.ID || header.Parent != rec.ParentID || header.RootID != rec.RootID || header.Name != rec.Name || header.Count < 0 || int64(header.Count) > restoreMaxEntries/2 || st.Size != restoreSealHeader+int64(header.Count)*restoreSealEntry {
		return refuse(ErrIdentityUnproven)
	}
	return &restoreSeal{file: f, header: header}, nil
}

// The fixed-width sorted index permits O(log linked-inodes) pread lookups;
// neither source nor tenant live names are scanned during publication.
func (s *restoreSeal) checkLinks(st unix.Stat_t) error {
	if st.Nlink <= 1 {
		return nil
	}
	key := sha256.Sum256([]byte(identityOf(st)))
	lo, hi := 0, s.header.Count
	buf := make([]byte, restoreSealEntry)
	for lo < hi {
		mid := lo + (hi-lo)/2
		if _, err := s.file.ReadAt(buf, restoreSealHeader+int64(mid)*restoreSealEntry); err != nil {
			return err
		}
		digest := sha256.Sum256(buf[:48])
		if !bytes.Equal(digest[:16], buf[48:]) {
			return ErrIdentityUnproven
		}
		switch bytes.Compare(buf[:32], key[:]) {
		case -1:
			lo = mid + 1
		case 1:
			hi = mid
		default:
			if restoreLinkCount(st.Nlink) > binary.BigEndian.Uint64(buf[32:40]) || st.Size < 0 || uint64(st.Size) != binary.BigEndian.Uint64(buf[40:48]) {
				return ErrHardlinkRefused
			}
			return nil
		}
	}
	return ErrHardlinkRefused
}

func (r *Root) sealRestore(ctx context.Context, owner *FenceOwner, rec TempRecord, stats TreeStats, links map[Identity]restoreInode) error {
	if seal, err := r.readRestoreSeal(ctx, rec); err == nil {
		defer func() { _ = seal.file.Close() }()
		if seal.header.Stats != stats {
			return ErrIdentityUnproven
		}
		return nil
	} else if !errors.Is(err, ErrRestoreUnverified) {
		return err
	}
	type indexedInode struct {
		key   [32]byte
		inode restoreInode
	}
	keys := make([]indexedInode, 0, len(links))
	for id, inode := range links {
		keys = append(keys, indexedInode{sha256.Sum256([]byte(id)), inode})
	}
	clear(links)
	sort.Slice(keys, func(i, j int) bool { return bytes.Compare(keys[i].key[:], keys[j].key[:]) < 0 })
	header := restoreSealHeaderData{Version: 1, Root: Identity(r.key), Stage: rec.ID, Parent: rec.ParentID, RootID: rec.RootID, Name: rec.Name, Count: len(keys), Stats: stats}
	encoded, err := json.Marshal(header)
	if err != nil || len(encoded) > restoreSealHeader-32 {
		return ErrLimitExceeded
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return err
	}
	size := int64(restoreSealHeader) + int64(len(keys))*restoreSealEntry
	charge := (size+block-1)/block*block + 2*block
	token, err := r.reserveRestore(ctx, owner, charge, charge)
	if err != nil {
		return err
	}
	defer token.release()
	name, f, st, err := r.createRecorded(ctx, tempRestoreSeal, func(int) string { return restoreSealName(rec) }, func(name string) (*os.File, error) {
		return openAt(int(r.tmp.Fd()), name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0600)
	})
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	complete := false
	defer func() {
		if !complete {
			r.discardTemp(r.tmp, name, st)
		}
	}()
	buf := make([]byte, restoreSealHeader)
	copy(buf, encoded)
	sum := sha256.Sum256(buf[:restoreSealHeader-32])
	copy(buf[restoreSealHeader-32:], sum[:])
	if err = unix.Fchmod(int(f.Fd()), 0600); err != nil {
		return err
	}
	if _, err = f.Write(buf); err != nil {
		return err
	}
	entry := make([]byte, restoreSealEntry)
	for _, key := range keys {
		if err = ctx.Err(); err != nil {
			return err
		}
		copy(entry, key.key[:])
		inode := key.inode
		if inode.size < 0 {
			return ErrNotRegular
		}
		binary.BigEndian.PutUint64(entry[32:40], inode.links)
		binary.BigEndian.PutUint64(entry[40:48], uint64(inode.size))
		digest := sha256.Sum256(entry[:48])
		copy(entry[48:], digest[:16])
		if _, err = f.Write(entry); err != nil {
			return err
		}
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = r.tmp.Sync(); err != nil {
		return err
	}
	if err = unix.Fstat(int(f.Fd()), &st); err != nil {
		return err
	}
	if err = token.coverAllocated(allocated(st, block)); err != nil {
		return err
	}
	r.remember(st, block, true)
	r.rememberDirectory(int(r.tmp.Fd()), block)
	complete = true
	return owner.restoreMaterialized(0, charge)
}

func (r *Root) publicationRecord(ctx context.Context, owner *FenceOwner, rec TempRecord, mode PublishMode) (bool, error) {
	records, err := r.restoreRecords(ctx)
	if err != nil {
		return false, err
	}
	want := TempKind(string(tempRestorePublishing) + string(mode) + ":" + owner.id)
	for _, item := range records {
		if item.Name == restoreStartedName(rec) && !strings.HasPrefix(string(item.Kind), string(tempRestorePublishing)) {
			return false, ErrIdentityUnproven
		}
		if !strings.HasPrefix(string(item.Kind), string(tempRestorePublishing)) {
			continue
		}
		if item.Name != restoreStartedName(rec) {
			return false, ErrPublishStarted
		}
		if item.Kind != want || item.ID != "" && item.ID != rec.ID || item.ParentID != "" && item.ParentID != Identity(r.key) {
			return false, ErrPublishCursor
		}
		if !item.Confirmed() {
			return false, nil
		}
		return true, nil
	}
	return false, nil
}

func (r *Root) markPublication(ctx context.Context, owner *FenceOwner, rec TempRecord, mode PublishMode) error {
	name := restoreStartedName(rec)
	if err := r.cfg.TempManifest.Reserve(ctx, r.cfg.RootID, name, TempKind(string(tempRestorePublishing)+string(mode)+":"+owner.id)); err != nil && !errors.Is(err, ErrExists) {
		return err
	}
	return r.cfg.TempManifest.Confirm(ctx, r.cfg.RootID, name, rec.ID, Identity(r.key), time.Now())
}

func (r *Root) refuseStartedPurge(ctx context.Context) error {
	records, err := r.restoreRecords(ctx)
	if err != nil {
		return err
	}
	for _, item := range records {
		if strings.HasPrefix(string(item.Kind), string(tempRestorePublishing)) {
			return ErrPublishStarted
		}
	}
	return nil
}

func (r *Root) discardRestoreState(ctx context.Context, rec TempRecord) error {
	records, err := r.restoreRecords(ctx)
	if err != nil {
		return err
	}
	_, block, err := space(int(r.dir.Fd()))
	if err != nil {
		return err
	}
	for _, item := range records {
		if item.Name == restoreSealName(rec) {
			if item.Kind != tempRestoreSeal {
				return ErrIdentityUnproven
			}
			if !item.Confirmed() {
				// Seal creation can crash before Confirm. Only this fixed seal
				// name has this exception: it lives in the daemon's private
				// 0700 area, and must still be an owner-only, single-link file.
				var st, parent unix.Stat_t
				err = unix.Fstatat(int(r.tmp.Fd()), item.Name, &st, unix.AT_SYMLINK_NOFOLLOW)
				if err != nil && !errors.Is(err, unix.ENOENT) {
					return err
				}
				if err == nil {
					if err = unix.Fstat(int(r.tmp.Fd()), &parent); err != nil {
						return err
					}
					if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || int(st.Uid) != unix.Geteuid() || st.Mode&07777 != 0600 || int(parent.Uid) != unix.Geteuid() || parent.Mode&07777 != 0700 {
						return ErrIdentityUnproven
					}
					// Use the ordinary identity-checked unlink path, without
					// promoting incomplete verification to a confirmed seal.
					item.ID, item.ParentID = identityOf(st), identityOf(parent)
				}
			}
			if _, err = r.removeRecordedFile(ctx, item, block); err != nil {
				return err
			}
		}
	}
	if err = r.tmp.Sync(); err != nil {
		return err
	}
	return r.cfg.TempManifest.Forget(ctx, r.cfg.RootID, restoreStartedName(rec))
}
