package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"time"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/shared/atomicfile"
)

// The store belongs to one enrollment of the node. The panel numbers the events
// it confirms and the revocations it sends per enrollment, so with a new one the
// queues, the cursors and the revocations start again. The number of the
// enrollment alone does not tell a new one: the panel counts from its database,
// and after a restore from an older dump it gives a number again, or a lower one
// (TASK-0715).

// Enrollment is an enrollment of the node with its panel.
type Enrollment struct {
	// Epoch is the number that the panel gave it.
	Epoch uint64
	// Key is the public key of the node. halvod enroll makes a new one every
	// time, so it identifies the enrollment.
	Key []byte
}

// ErrEarlierEnrollment: the store has been that of another enrollment since.
// That can be an even older one that EnrollmentFile does not name, so the files
// may be the current ones all the same.
var ErrEarlierEnrollment = errors.New("store: node.json and node.key are from an earlier enrollment of this node; put the current files back, or, if these are the current ones, enroll the node again (halvod enroll --force)")

// ErrInUse: another halvod runs with this state directory.
var ErrInUse = errors.New("store: another halvod runs with this state directory")

// EnrollmentFile is beside the store and says whose it is. An older halvod does
// not know it.
const EnrollmentFile = "store-enrollment.json"

const (
	maxEnrollmentFile = 16 << 10
	// maxEarlier is how many earlier enrollments the file names.
	maxEarlier = 100
)

// owner is the content of EnrollmentFile. The keys are fingerprints (SHA-256).
type owner struct {
	Key string `json:"key"`
	// Epoch is the number in the store when this was written. With another one
	// in the store, an older halvod has enrolled it since.
	Epoch uint64 `json:"epoch"`
	// Earlier are the enrollments the store belonged to before, oldest first.
	// Those from before the first start of a halvod that writes this file are
	// never in it: to this halvod they look like new ones.
	Earlier []string `json:"earlier,omitempty"`
}

// Fingerprint identifies the enrollment, "" without a key.
func (e Enrollment) Fingerprint() string {
	if len(e.Key) == 0 {
		return ""
	}
	sum := sha256.Sum256(e.Key)
	return hex.EncodeToString(sum[:])
}

// is reports whether a store with the number stored is that of e. If the file
// does not speak of this store, only the number tells.
func (o owner) is(e Enrollment, stored uint64) bool {
	known := o.Key != "" && o.Epoch == stored
	return e.Epoch == stored && (!known || o.Key == e.Fingerprint())
}

// next is the owner after e has taken the store.
func (o owner) next(e Enrollment) owner {
	key := e.Fingerprint()
	if o.Key != "" && o.Key != key {
		o.Earlier = append(slices.Clone(o.Earlier), o.Key)
		o.Earlier = o.Earlier[max(0, len(o.Earlier)-maxEarlier):]
	}
	o.Key, o.Epoch = key, e.Epoch
	return o
}

// OpenEnrolled opens the store for the daemon of enrollment e, and nobody else:
// if the store is new or belonged to another enrollment, its queues, cursors and
// revocations start again. Until Close no other halvod can do the same.
func OpenEnrolled(ctx context.Context, dir string, e Enrollment, logger *slog.Logger) (_ *Store, err error) {
	if e.Epoch == 0 || len(e.Key) == 0 {
		return nil, errors.New("store: no enrollment")
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	lock, err := lockDir(root)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = unlockDir(lock)
		}
	}()
	o, err := readOwner(root)
	if err != nil {
		return nil, err
	}
	if slices.Contains(o.Earlier, e.Fingerprint()) {
		return nil, ErrEarlierEnrollment
	}
	s, err := open(ctx, dir, 0) // with 0 a new store starts again below, too: the old one can be lost, and the versions with it
	if err != nil {
		return nil, err
	}
	s.epoch = e.Epoch
	defer func() {
		if err != nil {
			_ = s.db.Close()
		}
	}()
	stored, err := s.epochs(ctx)
	if err != nil {
		return nil, err
	}
	if !o.is(e, stored[0]) || !allEqual(stored, e.Epoch) {
		if err = s.startAgain(ctx); err != nil {
			return nil, err
		}
		if stored[0] != 0 {
			logger.Info("the store belonged to another enrollment of the node; events, cursors and revocations start again", "enrollment_epoch", e.Epoch, "previous_enrollment_epoch", stored[0])
		}
	}
	// After the store: if halvod ends in between, it has sent nothing yet, and the
	// next start may do the same again.
	if next := o.next(e); next.Key != o.Key || next.Epoch != o.Epoch {
		if err = writeOwner(root, next); err != nil {
			return nil, err
		}
	}
	if err = s.pruneClock(ctx); err != nil {
		return nil, err
	}
	s.lock = lock
	return s, nil
}

// OpenBeside opens the store for a command that can run beside the daemon. It
// takes the store as it is, whatever node.json says: a new enrollment is the
// matter of the next start of the daemon.
func OpenBeside(ctx context.Context, dir string) (*Store, error) {
	s, err := open(ctx, dir, 0) // a new store is that of no enrollment yet
	if err != nil {
		return nil, err
	}
	stored, err := s.epochs(ctx)
	if err != nil {
		_ = s.db.Close()
		return nil, err
	}
	s.epoch = stored[0]
	return s, nil
}

// Open opens the store of the enrollment with this number, for tests and tools
// without an identity of the node. A higher number starts it again, a lower one
// is refused.
func Open(ctx context.Context, dir string, epoch uint64) (*Store, error) {
	if epoch == 0 {
		return nil, errors.New("store: zero enrollment epoch")
	}
	s, err := open(ctx, dir, epoch)
	if err != nil {
		return nil, err
	}
	stored, err := s.epochs(ctx)
	switch {
	case err != nil:
	case slices.Max(stored) > epoch:
		err = errors.New("store: enrollment epoch moved backwards")
	case !allEqual(stored, epoch):
		err = s.startAgain(ctx)
	}
	if err == nil {
		err = s.pruneClock(ctx)
	}
	if err != nil {
		_ = s.db.Close()
		return nil, err
	}
	return s, nil
}

// epochs are the numbers in the store, that of the events first. They differ if
// an older halvod ended while it reset them one by one.
func (s *Store) epochs(ctx context.Context) ([]uint64, error) {
	e := make([]uint64, 4)
	err := s.db.QueryRowContext(ctx, "SELECT (SELECT epoch FROM meta),(SELECT epoch FROM operation_meta),(SELECT epoch FROM activity_state),(SELECT epoch FROM revocation_meta)").Scan(&e[0], &e[1], &e[2], &e[3])
	return e, err
}

func allEqual(stored []uint64, epoch uint64) bool {
	return !slices.ContainsFunc(stored, func(e uint64) bool { return e != epoch })
}

// startAgain makes the store that of a new enrollment. The panel starts with the
// events, the operations and the activity at 0. Its revocation log may be another
// one, or go on from an older dump: until its versions are applied, nobody gets
// in (RestartRevocations), every server asks for its spec once, and the next
// settings of the node count, whatever their revision is. What the node
// has stays: servers, commands, and the used tokens, which must not be used again.
func (s *Store) startAgain(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{"DELETE FROM events", "DELETE FROM operation_events", "DELETE FROM activity_buffer", "DELETE FROM activity_servers", "DELETE FROM activity_aggregates", "DELETE FROM backup_exports"} {
		if _, err = tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	for _, q := range []string{"UPDATE meta SET epoch=?,seq=0,ack=0", "UPDATE operation_meta SET epoch=?,seq=0,ack=0", "UPDATE activity_state SET epoch=?,seq=0,ack=0,dropped=0,unreported=0,count=0,bytes=0"} {
		if _, err = tx.ExecContext(ctx, q, s.epoch); err != nil {
			return err
		}
	}
	if err = restartRevocations(ctx, tx, s.epoch); err != nil {
		return err
	}
	// The panel may have been restored before it enrolled the node again.
	if err = s.markSpecs(ctx, tx); err != nil {
		return err
	}
	if err = forgetSettingsRevision(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// pruneClock forgets the servers that had no activity for clockRetention.
func (s *Store) pruneClock(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM activity_clock WHERE last<?", time.Now().Add(-clockRetention).UnixMicro())
	return err
}

// lockDir takes the lock of the daemon. It ends with the process.
func lockDir(root *os.Root) (*os.File, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	err = unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		return dir, nil
	}
	_ = dir.Close()
	if errors.Is(err, unix.EWOULDBLOCK) {
		return nil, ErrInUse
	}
	return nil, fmt.Errorf("store: lock the state directory: %w", err)
}

// unlockDir gives the lock back at once. Closing the directory alone is not
// enough: a child process that is just being started has a copy of it for a
// moment, and the lock with it.
func unlockDir(dir *os.File) error {
	return errors.Join(unix.Flock(int(dir.Fd()), unix.LOCK_UN), dir.Close())
}

// readOwner reads EnrollmentFile. There is none before the first start and after
// one of an older halvod.
func readOwner(root *os.Root) (o owner, err error) {
	f, err := root.Open(EnrollmentFile)
	if errors.Is(err, os.ErrNotExist) {
		return owner{}, nil
	}
	if err != nil {
		return owner{}, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxEnrollmentFile))
	if err != nil {
		return owner{}, err
	}
	if err = json.Unmarshal(b, &o); err != nil || o.Key == "" || o.Epoch == 0 {
		return owner{}, fmt.Errorf("store: %s is damaged; remove it, and halvod goes by the number of the enrollment once", EnrollmentFile)
	}
	return o, nil
}

func writeOwner(root *os.Root, o owner) error {
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	return atomicfile.Write(root, EnrollmentFile, b, 0600)
}
