// Package restic is Halvo's sole bounded, secret-safe restic subprocess wrapper.
package restic

import (
	"errors"
	"math"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/shared/secret"
)

type Repo struct {
	Location             string
	User, Pass, Password secret.Secret
	CACert               []byte
	Proxy                string
	// S3 credentials are never inherited from the parent's environment.
	S3AccessKey, S3SecretKey, S3SessionToken secret.Secret
	// S3Region is optional, lowercase ASCII letters/digits/hyphens, at most 32
	// bytes. S3BucketLookup is auto, dns or path; empty selects auto.
	S3Region, S3BucketLookup string
}

type Key struct {
	ID      string `json:"id"`
	Host    string `json:"hostName"`
	User    string `json:"userName"`
	Current bool   `json:"current"`
}
type Snapshot struct {
	ID    string    `json:"id"`
	Tree  string    `json:"tree"`
	Time  time.Time `json:"time"`
	Tags  []string  `json:"tags"`
	Paths []string  `json:"paths"`
}
type BackupOptions struct {
	Paths, Tags                   []string
	Host, ExcludeFile, AttemptTag string
	UploadLimitKiB                uint64
}
type Progress struct {
	MessageType string  `json:"message_type"`
	PercentDone float64 `json:"percent_done"`
	FilesDone   uint64  `json:"files_done"`
	BytesDone   uint64  `json:"bytes_done"`
	ErrorCount  uint64  `json:"error_count"`
}
type Summary struct {
	MessageType     string  `json:"message_type"`
	SnapshotID      string  `json:"snapshot_id"`
	BytesAdded      uint64  `json:"data_added"`
	TotalBytes      uint64  `json:"total_bytes_processed"`
	Files           uint64  `json:"total_files_processed"`
	DirsNew         uint64  `json:"dirs_new"`
	DirsChanged     uint64  `json:"dirs_changed"`
	DirsUnmodified  uint64  `json:"dirs_unmodified"`
	DurationSeconds float64 `json:"total_duration"`
	ExitCode        int     `json:"-"`
	Incomplete      bool    `json:"-"`
	UnreadableFiles uint64  `json:"-"`
	// Tree is the root tree ID of the new snapshot as restic stored it.
	Tree string `json:"-"`
}

// Entries is the snapshot's files plus directories (SPEC-0006 D111), the
// count a restore stages. It saturates instead of wrapping.
func (s Summary) Entries() uint64 {
	n := s.Files
	for _, d := range []uint64{s.DirsNew, s.DirsChanged, s.DirsUnmodified} {
		if n > math.MaxUint64-d {
			return math.MaxUint64
		}
		n += d
	}
	return n
}

type StatsMode string

const (
	StatsRawData     StatsMode = "raw-data"
	StatsRestoreSize StatsMode = "restore-size"
)

type Stats struct {
	TotalBytes    uint64 `json:"total_size"`
	FileCount     uint64 `json:"total_file_count"`
	SnapshotCount uint64 `json:"snapshots_count"`
}
type Tree struct {
	Nodes []Node `json:"nodes"`
}
type Node struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Size    uint64   `json:"size"`
	Content []string `json:"content"`
	Subtree string   `json:"subtree"`
}
type SampleSelection struct {
	MaxFiles int
	MaxBytes uint64
}
type SampleReport struct {
	Files int
	Bytes uint64
}

// Error deliberately retains no child output, argv or environment.
type Error struct {
	Code     apierrors.Code
	ExitCode int
	// crashed: restic ended in a Go panic, not with an error of its own.
	crashed bool
}

func (e *Error) Error() string        { return "restic: " + string(e.Code) }
func (e *Error) Is(target error) bool { t, ok := target.(*Error); return ok && e.Code == t.Code }

var ErrInput = errors.New("invalid restic options")

// ErrSnapshot is CatSnapshot's error for a snapshot that restic cannot
// describe: its file is damaged or gone (restic exits with 1), restic crashes on
// it, or its content is no snapshot. A failure of the backend itself can end with 1 as well, so
// the caller has to see the repository answer before it blames the snapshot.
// A wrong password, a missing repository, a lock and a timeout are never this
// error.
var ErrSnapshot = errors.New("restic snapshot not readable")
