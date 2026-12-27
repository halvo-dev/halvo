package backups

import (
	"context"
	"time"

	"github.com/halvo/halvo/internal/shared/secret"
)

// Repo is the secret-bearing runtime access, populated only inside a worker.
// The TASK-0076 adapter converts it to the normative shared/restic.Repo.
type Repo struct {
	Location                 string
	User, Pass, Password     secret.Secret
	CACert                   []byte
	Proxy                    secret.Secret
	S3AccessKey, S3SecretKey secret.Secret
	S3Region, S3BucketLookup string
	close                    func()
}

// Close releases a per-operation CONNECT proxy after the process has ended.
func (r Repo) Close() {
	if r.close != nil {
		r.close()
	}
}

// Key is the restic key identity used to resume D88 key adds by marker.
type Key struct {
	ID, Host, User string
	Current        bool
}

// Snapshot is bounded metadata for one unknown content-addressed snapshot.
type Snapshot struct {
	ID   string
	Tree string // ID of the root tree (SPEC-0006 D125)
	Time time.Time
	Tags []string
}

// Runner is the narrow management surface of shared/restic, supplied by the
// TASK-0076 adapter. No implementation in this package may start restic itself.
type Runner interface {
	Init(context.Context, Repo) error
	KeyAdd(context.Context, Repo, secret.Secret, string) (string, error)
	KeyList(context.Context, Repo) ([]Key, error)
	KeyRemove(context.Context, Repo, string) error
	Forget(context.Context, Repo, []string) error
	Prune(context.Context, Repo) error
	Unlock(context.Context, Repo) error
	Check(context.Context, Repo, string) error
	DuplicateBlobs(context.Context, Repo) (bool, error)
	ListSnapshotIDs(context.Context, Repo, func(string) error) error
	CatSnapshot(context.Context, Repo, string) (Snapshot, error)
	// DamagedSnapshots names listed snapshots that restic cannot read.
	DamagedSnapshots(context.Context, Repo) ([]string, error)
	VerifySample(context.Context, Repo, string) error
}

// RecoveryCrypto wraps only to a public key. The panel never holds the words
// during repository work; TASK-0053 supplies this adapter.
type RecoveryCrypto interface {
	Wrap(public []byte, repository string, password secret.Secret, origin string, created time.Time) ([]byte, error)
}
