//go:build linux || darwin

package fs

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// memManifest is an in-memory TempManifest with fault and pause hooks.
type memManifest struct {
	mu          sync.Mutex
	rows        map[string]TempRecord // key rootID + "/" + name
	failReserve error
	failConfirm error
	failList    error
	onReserve   func(name string) // runs after a successful Reserve, unlocked
	reserves    int
	forgets     int
}

func newManifest() *memManifest { return &memManifest{rows: make(map[string]TempRecord)} }

func (m *memManifest) Reserve(_ context.Context, rootID, name string, kind TempKind) error {
	m.mu.Lock()
	if m.failReserve != nil {
		m.mu.Unlock()
		return m.failReserve
	}
	k := rootID + "/" + name
	if _, ok := m.rows[k]; ok {
		m.mu.Unlock()
		return ErrExists
	}
	m.rows[k] = TempRecord{RootID: rootID, Name: name, Kind: kind}
	m.reserves++
	hook := m.onReserve
	m.mu.Unlock()
	if hook != nil {
		hook(name)
	}
	return nil
}

func (m *memManifest) Confirm(_ context.Context, rootID, name string, id, parentID Identity, created time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failConfirm != nil {
		return m.failConfirm
	}
	k := rootID + "/" + name
	rec, ok := m.rows[k]
	if !ok {
		return errors.New("confirm without reserve")
	}
	rec.ID, rec.ParentID, rec.Created = id, parentID, created
	m.rows[k] = rec
	return nil
}

func (m *memManifest) Forget(_ context.Context, rootID, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, rootID+"/"+name)
	m.forgets++
	return nil
}

func (m *memManifest) List(_ context.Context, rootID string) ([]TempRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failList != nil {
		return nil, m.failList
	}
	var out []TempRecord
	for _, r := range m.rows {
		if r.RootID == rootID {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *memManifest) put(rec TempRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[rec.RootID+"/"+rec.Name] = rec
}

func (m *memManifest) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.rows)
}

func (m *memManifest) get(rootID, name string) (TempRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[rootID+"/"+name]
	return r, ok
}

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

const testRootID = "srv_01m834d12we2e8b2v8d8353hcz"

// recoveryFixture opens a root with a manifest and a captured logger.
func recoveryFixture(t testing.TB, dir string, m *memManifest, cfg Config) (*Root, *syncBuffer) {
	t.Helper()
	if cfg.QuotaBytes == 0 {
		cfg.QuotaBytes = 8 << 20
	}
	if cfg.Options.MinFreeBytes == 0 {
		cfg.Options.MinFreeBytes = 1
	}
	if cfg.Options.Owner == (Owner{}) {
		cfg.Options.Owner = testOwner()
	}
	logs := &syncBuffer{}
	area := recoveryPath(dir)
	if _, err := os.Lstat(area); os.IsNotExist(err) {
		must(t, os.Mkdir(area, 0700))
	}
	cfg.TempManifest, cfg.RootID, cfg.RecoveryDir = m, testRootID, area
	cfg.Logger = slog.New(slog.NewTextHandler(logs, nil))
	r, err := New(context.Background(), dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return r, logs
}

func statIdentity(t testing.TB, p string) Identity {
	t.Helper()
	var st unix.Stat_t
	must(t, unix.Lstat(p, &st))
	return identityOf(st)
}

func names(t testing.TB, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// recoveryPath is the private recovery area of the root dir (D50: next to
// the root, never inside it), or an entry in it.
func recoveryPath(dir string, name ...string) string {
	return filepath.Join(append([]string{dir + ".recovery"}, name...)...)
}
