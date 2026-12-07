package release

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/atomicfile"
)

// MaxStateBytes bounds the index state file.
const MaxStateBytes = 64 << 10

// IndexState is the last accepted channel index per channel. It lives in a
// file outside the database (/var/lib/halvo-update/index-state.json,
// /var/lib/halvod/update-index-state.json) so a pg_restore cannot reset it
// (SPEC-0012 D38(8)).
type IndexState struct {
	Schema   int                     `json:"schema"`
	Channels map[string]ChannelState `json:"channels"`
}

// ChannelState is the last accepted index of one channel.
type ChannelState struct {
	IssuedAt    time.Time `json:"issued_at"`
	IndexSHA256 string    `json:"index_sha256"`
}

// LastIssuedAt returns the issued_at of the last accepted index of channel,
// zero if none was accepted yet.
func (s IndexState) LastIssuedAt(channel string) time.Time {
	return s.Channels[channel].IssuedAt
}

// StateFile stores IndexState as one file inside a directory opened as an
// os.Root, which the caller opens on its root-only state directory
// (SPEC-0012 D29). Load accepts only a regular file (a symlink or other
// file type at the state path is refused, never followed); writes go to a
// new temporary file created with O_EXCL and renamed over the state file, so
// the state file is never written through. After the rename the directory
// is synced; Record fails if opening or syncing it fails (SPEC-0012 D48(4)).
// Callers treat any error from Record as "index not trusted" and stop.
// StateFile does not lock; callers serialize every writer of the file (D11
// preflight: one update run at a time).
type StateFile struct {
	dir  *os.Root
	name string
	// openDir and syncDir persist the rename; seams for the fault-injection
	// tests.
	openDir func() (*os.File, error)
	syncDir func(dir *os.File) error
}

// NewStateFile returns the state file name inside dir. name must be a plain
// file name.
func NewStateFile(dir *os.Root, name string) (*StateFile, error) {
	if dir == nil || !validFileName(name) {
		return nil, fmt.Errorf("%w: state file name %q", ErrState, name)
	}
	return &StateFile{
		dir:     dir,
		name:    name,
		openDir: func() (*os.File, error) { return dir.Open(".") },
		syncDir: (*os.File).Sync,
	}, nil
}

// Load reads the state. Only a missing file (fs.ErrNotExist) is the empty
// first-use state; any other problem (not a regular file, too large, not
// strictly the written format: missing or null channels, incomplete or null
// channel entries, unknown fields) is ErrState, so a damaged file never
// silently resets rollback protection (SPEC-0012 D48(3)).
func (s *StateFile) Load() (IndexState, error) {
	empty := IndexState{Schema: 1, Channels: map[string]ChannelState{}}
	fi, err := s.dir.Lstat(s.name)
	if errors.Is(err, fs.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return IndexState{}, fmt.Errorf("%w: %w", ErrState, err)
	}
	if !fi.Mode().IsRegular() {
		return IndexState{}, fmt.Errorf("%w: %s is not a regular file", ErrState, s.name)
	}
	f, err := s.dir.Open(s.name)
	if err != nil {
		return IndexState{}, fmt.Errorf("%w: %w", ErrState, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, MaxStateBytes+1))
	if err != nil {
		return IndexState{}, fmt.Errorf("%w: %w", ErrState, err)
	}
	st, err := decodeState(data)
	if err != nil {
		return IndexState{}, fmt.Errorf("%w: %w", ErrState, err)
	}
	return st, nil
}

// stateDoc mirrors IndexState with pointers, so a missing or null member is
// visible instead of decoding to a zero value.
type stateDoc struct {
	Schema   *int                        `json:"schema"`
	Channels *map[string]*channelDocJSON `json:"channels"`
}

type channelDocJSON struct {
	IssuedAt    *time.Time `json:"issued_at"`
	IndexSHA256 *string    `json:"index_sha256"`
}

// decodeState is the strict state decoder: the shape check of decodeStrict
// plus unknown fields refused and every member required and non-null. The
// state is written only by this package, so it needs no forward
// compatibility. An explicit empty channels object is accepted (it holds no
// high-water mark, like a missing file).
func decodeState(data []byte) (IndexState, error) {
	if len(data) > MaxStateBytes {
		return IndexState{}, tooLarge("state exceeds %d bytes", MaxStateBytes)
	}
	if !utf8.Valid(data) {
		return IndexState{}, malformed("state is not valid UTF-8")
	}
	if err := checkJSONShape(data); err != nil {
		return IndexState{}, err
	}
	var doc stateDoc
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return IndexState{}, malformed("state does not match the format: %v", err)
	}
	if doc.Schema == nil {
		return IndexState{}, malformed("state has no schema")
	}
	if *doc.Schema != 1 {
		return IndexState{}, ErrUnsupportedSchema
	}
	if doc.Channels == nil || *doc.Channels == nil {
		return IndexState{}, malformed("state has no channels object")
	}
	st := IndexState{Schema: 1, Channels: make(map[string]ChannelState, len(*doc.Channels))}
	for ch, cs := range *doc.Channels {
		if !validChannel(ch) {
			return IndexState{}, malformed("state has unknown channel %q", ch)
		}
		if cs == nil || cs.IssuedAt == nil || cs.IndexSHA256 == nil {
			return IndexState{}, malformed("state entry for channel %q is incomplete", ch)
		}
		if cs.IssuedAt.IsZero() || !validSHA256(*cs.IndexSHA256) {
			return IndexState{}, malformed("state entry for channel %q is invalid", ch)
		}
		st.Channels[ch] = ChannelState{IssuedAt: *cs.IssuedAt, IndexSHA256: *cs.IndexSHA256}
	}
	return st, nil
}

// Record stores idx as the last accepted index of its channel. It re-reads
// the state first and refuses an index older than the stored one
// (ErrIndexRollback), so the stored issued_at only moves forward. Any error
// means the index must not be trusted: the state may not be durable.
func (s *StateFile) Record(idx *VerifiedIndex) error {
	if idx == nil {
		return errors.New("release: Record needs a verified index")
	}
	st, err := s.Load()
	if err != nil {
		return err
	}
	ch := idx.idx.Channel
	if idx.idx.IssuedAt.Before(st.LastIssuedAt(ch)) {
		return fmt.Errorf("%w: issued %s, stored %s", ErrIndexRollback,
			idx.idx.IssuedAt.UTC().Format(time.RFC3339), st.LastIssuedAt(ch).UTC().Format(time.RFC3339))
	}
	st.Channels[ch] = ChannelState{IssuedAt: idx.idx.IssuedAt.UTC(), IndexSHA256: idx.digest}
	return s.write(st)
}

func (s *StateFile) write(st IndexState) error {
	data, err := marshalState(st)
	if err != nil {
		return err
	}
	err = atomicfile.WriteWith(s.dir, s.name, data, atomicfile.Options{Perm: 0o600, SyncDir: s.persistDir})
	switch {
	case errors.Is(err, atomicfile.ErrNotDurable):
		return fmt.Errorf("%w: persist the rename of the state: %w", ErrState, err)
	case err != nil:
		return fmt.Errorf("release: replace state: %w", err)
	}
	return nil
}

// persistDir syncs the state directory through the openDir and syncDir
// seams once the rename is done.
func (s *StateFile) persistDir(*os.File) error {
	d, err := s.openDir()
	if err != nil {
		return err
	}
	return errors.Join(s.syncDir(d), d.Close())
}

// marshalState writes the state as JSON (encoding/json sorts map keys).
func marshalState(st IndexState) ([]byte, error) {
	st.Schema = 1
	for ch, cs := range st.Channels {
		cs.IssuedAt = cs.IssuedAt.UTC()
		st.Channels[ch] = cs
	}
	data, err := json.Marshal(st)
	if err != nil {
		return nil, fmt.Errorf("release: encode state: %w", err)
	}
	return append(data, '\n'), nil
}
