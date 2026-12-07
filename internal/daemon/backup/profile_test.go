package backup

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/recovery"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type profileFixture struct {
	s    *Service
	dir  string
	name string
	file []byte
}

func newProfileFixture(t *testing.T) *profileFixture {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(t.Context(), filepath.Join(dir, "state"), 1)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), Options{Store: db, BackupsDir: filepath.Join(dir, "backups"), Ledger: fs.NewLedger(), Groups: &fakeGroups{dir: dir},
		Factory: func(Mounts, *os.File) (Runner, func(), error) { return &fakeRunner{}, func() {}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(); _ = db.Close() })
	// A real D116 envelope of about 2 MiB, so it takes three chunks.
	_, pub, err := mustSecret(t).KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	plain := make([]byte, 2<<20)
	_, _ = rand.Read(plain)
	f, err := recovery.SealProfile(pub, "ins_01m834d12we2e8b2v8d8353hcz", time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC), "v1.0.0", plain)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	name, _ := f.Name()
	return &profileFixture{s: s, dir: filepath.Join(dir, "backups"), name: name, file: b}
}

func mustSecret(t *testing.T) recovery.Secret {
	t.Helper()
	s, err := recovery.NewSecret(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func profileCommand(action any) *daemonv1.Command {
	c := &daemonv1.Command{CommandId: ids.New(ids.Command), ExpiresAt: timestamppb.New(time.Now().Add(2 * time.Minute))}
	switch x := action.(type) {
	case *daemonv1.WriteProfileChunk:
		c.Action = &daemonv1.Command_WriteProfileChunk{WriteProfileChunk: x}
	case *daemonv1.RemoveProfileFile:
		c.Action = &daemonv1.Command_RemoveProfileFile{RemoveProfileFile: x}
	}
	return c
}

func (f *profileFixture) chunk(offset, end int) *daemonv1.WriteProfileChunk {
	sum := sha256.Sum256(f.file)
	return &daemonv1.WriteProfileChunk{Name: f.name, Offset: uint64(len(f.file[:offset])), Data: f.file[offset:end], TotalSize: uint64(len(f.file)), Sha256: sum[:]}
}

func (f *profileFixture) submit(t *testing.T, action any) error {
	t.Helper()
	c := profileCommand(action)
	id, act, _, err := Validate(c)
	if err != nil {
		return err
	}
	if id != profileSlot || act != "backup-management" {
		t.Fatalf("dispatch %q %q", id, act)
	}
	res, err := f.s.Submit(t.Context(), c)
	if err != nil {
		return err
	}
	r := res.GetCommandResult()
	if r == nil || r.GetCommandId() != c.GetCommandId() || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED {
		t.Fatalf("result %v", res)
	}
	return nil
}

func (f *profileFixture) send(t *testing.T) {
	t.Helper()
	for off := 0; off < len(f.file); off += ProfileChunkMax {
		if err := f.submit(t, f.chunk(off, min(off+ProfileChunkMax, len(f.file)))); err != nil {
			t.Fatalf("chunk at %d: %v", off, err)
		}
	}
}

// sendAs sends data under name in chunks and returns the last chunk's error.
func (f *profileFixture) sendAs(t *testing.T, name string, data []byte) error {
	t.Helper()
	sum := sha256.Sum256(data)
	for off := 0; off < len(data); off += ProfileChunkMax {
		end := min(off+ProfileChunkMax, len(data))
		err := f.submit(t, &daemonv1.WriteProfileChunk{Name: name, Offset: uint64(len(data[:off])), Data: data[off:end], TotalSize: uint64(len(data)), Sha256: sum[:]})
		if end == len(data) {
			return err
		}
		if err != nil {
			t.Fatalf("chunk at %d: %v", off, err)
		}
	}
	return nil
}

func (f *profileFixture) entries(t *testing.T) []string {
	t.Helper()
	list, err := os.ReadDir(filepath.Join(f.dir, recovery.ProfileDir))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Name())
	}
	return out
}

func refused(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil || runtime.Code(err) != code {
		t.Fatalf("got %v, want %s", err, code)
	}
}

// AC: SPEC-0006 AC-67
// Task: TASK-0415 AC-03
func TestProfileChunksPublishAtomically(t *testing.T) {
	f := newProfileFixture(t)
	if len(f.file) <= 2*ProfileChunkMax {
		t.Fatal("fixture too small for three chunks")
	}
	if err := f.submit(t, f.chunk(0, ProfileChunkMax)); err != nil {
		t.Fatal(err)
	}
	if got := f.entries(t); len(got) != 1 || !strings.HasPrefix(got[0], ".partial-"+f.name+".") {
		t.Fatalf("staged %v", got)
	}
	if _, err := os.Stat(filepath.Join(f.dir, recovery.ProfileDir, f.name)); !os.IsNotExist(err) {
		t.Fatal("published before the last chunk")
	}
	f.send(t)
	got, err := os.ReadFile(filepath.Join(f.dir, recovery.ProfileDir, f.name))
	if err != nil || string(got) != string(f.file) {
		t.Fatal("published bytes differ")
	}
	if e := f.entries(t); len(e) != 1 || e[0] != f.name {
		t.Fatalf("leftovers %v", e)
	}
	st, _ := os.Stat(filepath.Join(f.dir, recovery.ProfileDir))
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode %v", st.Mode())
	}
	// A resend after a lost result is idempotent, also mid-file.
	if err := f.submit(t, f.chunk(len(f.file)-10, len(f.file))); err != nil {
		t.Fatal(err)
	}
	if err := f.submit(t, f.chunk(0, ProfileChunkMax)); err != nil {
		t.Fatal(err)
	}
	// Removal is explicit, idempotent and addresses exactly one file.
	if err := f.submit(t, &daemonv1.RemoveProfileFile{Name: f.name}); err != nil {
		t.Fatal(err)
	}
	if err := f.submit(t, &daemonv1.RemoveProfileFile{Name: f.name}); err != nil {
		t.Fatal(err)
	}
	if e := f.entries(t); len(e) != 0 {
		t.Fatalf("left %v", e)
	}
}

// AC: SPEC-0006 AC-67
// Task: TASK-0415 AC-03
func TestProfileChunkRulesRefuse(t *testing.T) {
	f := newProfileFixture(t)
	sum := sha256.Sum256(f.file)
	total := uint64(len(f.file))
	for name, x := range map[string]*daemonv1.WriteProfileChunk{
		"empty data":           {Name: f.name, Data: nil, TotalSize: total, Sha256: sum[:]},
		"chunk over 768 KiB":   {Name: f.name, Data: make([]byte, ProfileChunkMax+1), TotalSize: total, Sha256: sum[:]},
		"total over 12 MiB":    {Name: f.name, Data: []byte("x"), TotalSize: recovery.MaxProfileFileBytes + 1, Sha256: sum[:]},
		"past total":           {Name: f.name, Offset: total - 1, Data: []byte("xy"), TotalSize: total, Sha256: sum[:]},
		"offset overflow":      {Name: f.name, Offset: ^uint64(0), Data: []byte("x"), TotalSize: total, Sha256: sum[:]},
		"short digest":         {Name: f.name, Data: []byte("x"), TotalSize: total, Sha256: sum[:31]},
		"separator in name":    {Name: "a/" + f.name, Data: []byte("x"), TotalSize: total, Sha256: sum[:]},
		"dot segment in name":  {Name: "../" + f.name, Data: []byte("x"), TotalSize: total, Sha256: sum[:]},
		"dot dot only":         {Name: "..", Data: []byte("x"), TotalSize: total, Sha256: sum[:]},
		"partial name":         {Name: ".partial-" + f.name, Data: []byte("x"), TotalSize: total, Sha256: sum[:]},
		"recovery sidecar":     {Name: "brp_01m834d12we2e8b2v8d8353hcz.0123456789abcdef0123456789abcdef.json", Data: []byte("x"), TotalSize: total, Sha256: sum[:]},
		"backslash separator":  {Name: `ins_01m834d12we2e8b2v8d8353hcz\.20261202T100000Z.json`, Data: []byte("x"), TotalSize: total, Sha256: sum[:]},
		"non-canonical time":   {Name: "ins_01m834d12we2e8b2v8d8353hcz.20261302T100000Z.json", Data: []byte("x"), TotalSize: total, Sha256: sum[:]},
		"trailing name suffix": {Name: f.name + ".tmp", Data: []byte("x"), TotalSize: total, Sha256: sum[:]},
	} {
		if err := f.submit(t, x); runtime.Code(err) != "validation_failed" {
			t.Fatalf("%s: got %v", name, err)
		}
	}
	if err := f.submit(t, &daemonv1.RemoveProfileFile{Name: "../" + f.name}); err == nil {
		t.Fatal("removal outside the grammar")
	}
	// Expiry window.
	c := profileCommand(f.chunk(0, 10))
	c.ExpiresAt = timestamppb.New(time.Now().Add(time.Hour))
	if _, err := f.s.Submit(t.Context(), c); err == nil {
		t.Fatal("expires_at beyond the window")
	}
	c.ExpiresAt = timestamppb.New(time.Now().Add(-time.Second))
	if _, err := f.s.Submit(t.Context(), c); err == nil {
		t.Fatal("expired command")
	}
	if _, err := os.Stat(filepath.Join(f.dir, recovery.ProfileDir)); err == nil && len(f.entries(t)) != 0 {
		t.Fatalf("refusals wrote %v", f.entries(t))
	}
}

// AC: SPEC-0006 AC-67
// Task: TASK-0415 AC-03
func TestProfileChunksContiguousAndPartialsDiscarded(t *testing.T) {
	f := newProfileFixture(t)
	// A first chunk at a later offset has no partial.
	refused(t, f.submit(t, f.chunk(ProfileChunkMax, 2*ProfileChunkMax)), "validation_failed")
	if err := f.submit(t, f.chunk(0, 100)); err != nil {
		t.Fatal(err)
	}
	// A gap or an overlap is refused.
	refused(t, f.submit(t, f.chunk(101, 200)), "validation_failed")
	refused(t, f.submit(t, f.chunk(50, 200)), "validation_failed")
	// Another total_size or sha256 for the same name discards the partial.
	other := f.chunk(100, 200)
	other.TotalSize++
	refused(t, f.submit(t, other), "validation_failed")
	if e := f.entries(t); len(e) != 0 {
		t.Fatalf("mismatched partial kept: %v", e)
	}
	refused(t, f.submit(t, f.chunk(100, 200)), "validation_failed")
	// A partial idle for more than an hour is discarded.
	if err := f.submit(t, f.chunk(0, 100)); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(f.dir, recovery.ProfileDir, f.entries(t)[0])
	old := time.Now().Add(-ProfilePartialMaxAge - time.Minute)
	if err := os.Chtimes(staged, old, old); err != nil {
		t.Fatal(err)
	}
	refused(t, f.submit(t, f.chunk(100, 200)), "validation_failed")
	if e := f.entries(t); len(e) != 0 {
		t.Fatalf("stale partial kept: %v", e)
	}
	// Restarting from offset 0 succeeds.
	f.send(t)
	if e := f.entries(t); len(e) != 1 || e[0] != f.name {
		t.Fatalf("entries %v", e)
	}
	// Sweeping never touches a published profile, however old.
	pub := filepath.Join(f.dir, recovery.ProfileDir, f.name)
	if err := os.Chtimes(pub, old, old); err != nil {
		t.Fatal(err)
	}
	next := "ins_01m834d12we2e8b2v8d8353hcz.20261203T100000Z.json"
	sum := sha256.Sum256(f.file)
	if err := f.submit(t, &daemonv1.WriteProfileChunk{Name: next, Data: f.file[:100], TotalSize: uint64(len(f.file)), Sha256: sum[:]}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pub); err != nil {
		t.Fatalf("published profile swept: %v", err)
	}
}

// AC: SPEC-0006 AC-67
// Task: TASK-0415 NEG-01
func TestProfileFinalChunkVerifiesDigestAndEnvelope(t *testing.T) {
	f := newProfileFixture(t)
	// Wrong digest: every chunk carries the same wrong sha256.
	bad := sha256.Sum256([]byte("other"))
	for off := 0; off < len(f.file); off += ProfileChunkMax {
		x := f.chunk(off, min(off+ProfileChunkMax, len(f.file)))
		x.Sha256 = bad[:]
		err := f.submit(t, x)
		if off+ProfileChunkMax >= len(f.file) {
			refused(t, err, "validation_failed")
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if e := f.entries(t); len(e) != 0 {
		t.Fatalf("published or kept %v", e)
	}
	// A correct digest over bytes that are no profile, or a profile under
	// another name, is refused on the last chunk and nothing is published.
	refused(t, f.sendAs(t, f.name, []byte(strings.Repeat("x", 100))), "validation_failed")
	refused(t, f.sendAs(t, "ins_01m834d12we2e8b2v8d8353hcz.20261202T100001Z.json", f.file), "validation_failed")
	if e := f.entries(t); len(e) != 0 {
		t.Fatalf("published %v", e)
	}
	// An existing published file with other bytes is never overwritten.
	f.send(t)
	other := []byte(strings.Replace(string(f.file), `"halvo_version":"v1.0.0"`, `"halvo_version":"v1.0.1"`, 1))
	sum := sha256.Sum256(other)
	refused(t, f.submit(t, &daemonv1.WriteProfileChunk{Name: f.name, Data: other[:ProfileChunkMax], TotalSize: uint64(len(other)), Sha256: sum[:]}), "backup_failed")
	got, _ := os.ReadFile(filepath.Join(f.dir, recovery.ProfileDir, f.name))
	if string(got) != string(f.file) {
		t.Fatal("published profile overwritten")
	}
}
