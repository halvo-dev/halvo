package roots

import (
	"log/slog"
	"slices"
	"sync"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// Denylists holds the compiled egg file denylist of every server for the
// daemon's lifetime (SPEC-0014 D15, D16, D36): one fs.DenylistSource per
// server ID, never per Root, so an idle close, a generation retire or a
// re-open never loses the list. The server manager sets it whenever it
// adopts a spec (daemon start from the stored spec, every spec pull of a
// command: create, start, install, update, transfer registration), and
// the registry sets it from the spec it reads on Acquire, so the first
// operation after a restart never waits for a command. A source that was
// never set is pending: every tenant operation on the server's roots fails
// closed (fs.ErrDenylistPending, file_denied).
type Denylists struct {
	Logger *slog.Logger

	mu      sync.Mutex
	entries map[string]*denylistEntry
}

type denylistEntry struct {
	source     *fs.DenylistSource
	patterns   []string
	generation uint64
	set        bool
}

// NewDenylists returns an empty set.
func NewDenylists(logger *slog.Logger) *Denylists {
	if logger == nil {
		logger = slog.Default()
	}
	return &Denylists{Logger: logger, entries: map[string]*denylistEntry{}}
}

func (d *Denylists) entry(id string) *denylistEntry {
	if d.entries == nil {
		d.entries = map[string]*denylistEntry{}
	}
	e := d.entries[id]
	if e == nil {
		e = &denylistEntry{source: fs.NewDenylistSource()}
		d.entries[id] = e
	}
	return e
}

// Source returns serverID's source (pending until the first Set).
func (d *Denylists) Source(serverID string) *fs.DenylistSource {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.entry(serverID).source
}

// Set compiles patterns (ServerSpec.file_denylist of the spec with
// generation) and swaps serverID's list atomically; operations already
// running keep the list they started with (D16). A list of an older spec
// generation than the one set is ignored, so an acquisition that read the
// spec before a SyncServer never reverts the newer list. An unchanged list
// is not compiled again. A list fs refuses keeps the previous list (a
// pending source stays pending, so it never fails open) and is reported;
// the policy already refuses such a spec.
func (d *Denylists) Set(serverID string, generation uint64, patterns []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	e := d.entry(serverID)
	if e.set && (generation < e.generation || (generation == e.generation && slices.Equal(e.patterns, patterns))) {
		return
	}
	list, err := fs.CompileDenylist(patterns)
	if err != nil {
		d.Logger.Warn("file denylist not compiled; the previous list stays", "server_id", serverID, "patterns", len(patterns), "error", err.Error())
		return
	}
	e.source.Set(list)
	e.patterns, e.generation, e.set = slices.Clone(patterns), generation, true
}

// TakeNext lets the next list of serverID count whatever its generation is: a
// panel that was restored from a dump gives the generations from after it again
// (TASK-0717). The current list stays in force until then, and open roots keep
// their source.
func (d *Denylists) TakeNext(serverID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.entry(serverID).set = false
}

// Forget drops serverID's list after its deletion.
func (d *Denylists) Forget(serverID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.entries, serverID)
}
