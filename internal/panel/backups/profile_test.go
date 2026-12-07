package backups_test

import (
	"bytes"
	"context"
	"crypto/hpke"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/recovery"
)

// profileKey configures a fresh recovery key and returns its private half.
func profileKey(t *testing.T, w *world) hpke.PrivateKey {
	t.Helper()
	s, err := recovery.NewSecret(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	priv, pub, err := s.KeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.p.Pool.Exec(t.Context(), `INSERT INTO backups.recovery_config(public_key,fingerprint,created_at) VALUES($1,$2,now())`, []byte(pub), pub.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	return priv
}

func profileFiles(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, recovery.ProfileDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func openProfile(t *testing.T, priv hpke.PrivateKey, data []byte) []byte {
	t.Helper()
	var f recovery.ProfileFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	plain, err := recovery.OpenProfileContent(priv, f)
	if err != nil {
		t.Fatal(err)
	}
	return plain
}

func writeProfiles(t *testing.T, w *world) {
	t.Helper()
	if err := w.s.WriteProfiles(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// AC: SPEC-0006 AC-65
// Task: TASK-0415 AC-03
// Task: TASK-0415 AC-04
func TestProfileGatewayWritesDebouncedAndDaily(t *testing.T) {
	w := setup(t)
	// No recovery key: nothing is written and nothing fails (D120).
	writeProfiles(t, w)
	if got := profileFiles(t, w.root); got != nil {
		t.Fatalf("written without a recovery key: %v", got)
	}
	priv := profileKey(t, w)
	writeProfiles(t, w)
	files := profileFiles(t, w.root)
	if len(files) != 1 {
		t.Fatalf("files %v", files)
	}
	instance, created, ok := recovery.ParseProfileName(files[0])
	if !ok || created != recovery.ProfileTime(w.p.Clock.Now()) {
		t.Fatalf("name %s", files[0])
	}
	if again, err := w.s.InstanceID(t.Context()); err != nil || again != instance {
		t.Fatal("instance ID not stable")
	}
	data, err := os.ReadFile(filepath.Join(w.root, recovery.ProfileDir, files[0]))
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(filepath.Join(w.root, recovery.ProfileDir, files[0])); st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("mode %v", st.Mode())
	}
	if !bytes.Contains(openProfile(t, priv, data), []byte(`"username":"backupadmin"`)) {
		t.Fatal("profile misses the users section")
	}
	// No change: no write within a day.
	w.p.Clock.Advance(time.Hour)
	writeProfiles(t, w)
	if n := len(profileFiles(t, w.root)); n != 1 {
		t.Fatalf("unchanged profile rewritten: %d", n)
	}
	// A change waits for the 10-minute debounce since the last write.
	w.p.CreateUser("newcomer", false)
	writeProfiles(t, w)
	if n := len(profileFiles(t, w.root)); n != 2 {
		t.Fatalf("change after the debounce not written: %d", n)
	}
	w.p.CreateUser("another", false)
	w.p.Clock.Advance(9 * time.Minute)
	writeProfiles(t, w)
	if n := len(profileFiles(t, w.root)); n != 2 {
		t.Fatalf("debounce ignored: %d", n)
	}
	w.p.Clock.Advance(time.Minute)
	writeProfiles(t, w)
	if n := len(profileFiles(t, w.root)); n != 3 {
		t.Fatalf("debounced change lost: %d", n)
	}
	// At least daily without a change.
	w.p.Clock.Advance(backups.ProfileMaxAge)
	writeProfiles(t, w)
	if n := len(profileFiles(t, w.root)); n != 4 {
		t.Fatalf("daily write missing: %d", n)
	}
}

// AC: SPEC-0006 AC-65
// Task: TASK-0415 AC-04
func TestProfileRetentionKeepsNewestAndOldestOfThisInstance(t *testing.T) {
	w := setup(t)
	profileKey(t, w)
	// A profile of another panel instance in the same directory is never
	// touched: only files this panel recorded are deleted.
	foreign := "ins_00000000000000000000000000.20200101T000000Z.json"
	if err := os.MkdirAll(filepath.Join(w.root, recovery.ProfileDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.root, recovery.ProfileDir, foreign), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	var first string
	for i := range backups.ProfileKeep + 5 {
		writeProfiles(t, w)
		if i == 0 {
			first = slices.DeleteFunc(profileFiles(t, w.root), func(n string) bool { return n == foreign })[0]
		}
		w.p.Clock.Advance(backups.ProfileMaxAge)
	}
	files := profileFiles(t, w.root)
	if len(files) != backups.ProfileKeep+2 || !slices.Contains(files, foreign) || !slices.Contains(files, first) {
		t.Fatalf("retention kept %d files: %v", len(files), files)
	}
	var recorded int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT count(*) FROM backups.profile_files`).Scan(&recorded); err != nil || recorded != backups.ProfileKeep+1 {
		t.Fatalf("recorded %d %v", recorded, err)
	}
}

type failingProfiles struct {
	backups.DiskBackend
	calls int
	fail  bool
}

func (f *failingProfiles) WriteProfile(ctx context.Context, t backups.Target, name string, data []byte) error {
	f.calls++
	if f.fail {
		return errors.New("gateway down")
	}
	return f.DiskBackend.WriteProfile(ctx, t, name, data)
}

// AC: SPEC-0006 AC-66
// Task: TASK-0415 AC-05
func TestProfileFailureBacksOffWithoutBlockingOrLeaking(t *testing.T) {
	w := setup(t)
	priv := profileKey(t, w)
	var logs bytes.Buffer
	w.s.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	backend := &failingProfiles{fail: true}
	w.s.Backend = backend
	state := func() (failures int, code *string, next *time.Time) {
		t.Helper()
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT failures,error_code,next_attempt_at FROM backups.profile_locations WHERE location=$1`, w.target).Scan(&failures, &code, &next); err != nil {
			t.Fatal(err)
		}
		return
	}
	// The job never fails: the change that caused the write is never
	// blocked and River does not retry on top of the D120 backoff.
	writeProfiles(t, w)
	failures, code, next := state()
	if failures != 1 || code == nil || *code != "target_unavailable" || next == nil || !next.Equal(w.p.Clock.Now().Add(time.Minute).Truncate(time.Microsecond)) {
		t.Fatalf("failure state %d %v %v", failures, code, next)
	}
	// A change during the backoff still succeeds and does not retry early.
	w.p.CreateUser("during-outage", false)
	w.p.Clock.Advance(30 * time.Second)
	writeProfiles(t, w)
	if backend.calls != 1 {
		t.Fatalf("retried during backoff: %d", backend.calls)
	}
	w.p.Clock.Advance(30 * time.Second)
	writeProfiles(t, w)
	if failures, _, next = state(); failures != 2 || !next.Equal(w.p.Clock.Now().Add(2*time.Minute).Truncate(time.Microsecond)) {
		t.Fatalf("second backoff %d %v", failures, next)
	}
	backend.fail = false
	w.p.Clock.Advance(2 * time.Minute)
	writeProfiles(t, w)
	if failures, code, next = state(); failures != 0 || code != nil || next != nil {
		t.Fatalf("not recovered %d %v %v", failures, code, next)
	}
	// The recovered write publishes the pending file unchanged (its
	// identity was stored before the first attempt); the change made during
	// the outage follows with the next due write (D119 debounce).
	if files := profileFiles(t, w.root); len(files) != 1 {
		t.Fatalf("after recovery: %v", files)
	}
	w.p.Clock.Advance(backups.ProfileDebounce)
	writeProfiles(t, w)
	files := profileFiles(t, w.root)
	if len(files) != 2 {
		t.Fatalf("after the debounce: %v", files)
	}
	data, _ := os.ReadFile(filepath.Join(w.root, recovery.ProfileDir, files[len(files)-1]))
	plain := openProfile(t, priv, data)
	if !bytes.Contains(plain, []byte("during-outage")) {
		t.Fatal("change made during the outage missing")
	}
	// Logs carry location IDs and codes only, never plaintext.
	if logs.Len() == 0 || bytes.Contains(logs.Bytes(), []byte("backupadmin")) || bytes.Contains(logs.Bytes(), []byte("during-outage")) || bytes.Contains(logs.Bytes(), []byte("gateway down")) {
		t.Fatalf("logs leak profile content or raw errors: %s", logs.String())
	}
}

// AC: SPEC-0006 AC-67
// Task: TASK-0415 AC-03
func TestProfileNodeLocalChunksBoundToNodeAndEpoch(t *testing.T) {
	w := setup(t)
	priv := profileKey(t, w)
	target, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "node", Kind: openapi.NodeLocal})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.BindTarget(t.Context(), w.subj, w.node, &target.Id); err != nil {
		t.Fatal(err)
	}
	sender := &operationSender{}
	w.s.Sender = sender
	location := target.Id + "/" + w.node
	writeProfiles(t, w)
	chunk := sender.cmd.GetWriteProfileChunk()
	if chunk == nil || sender.node != w.node || chunk.GetOffset() != 0 || uint64(len(chunk.GetData())) != chunk.GetTotalSize() || len(chunk.GetData()) > backups.ProfileChunkBytes {
		t.Fatalf("chunk %v", sender.cmd)
	}
	if !strings.HasPrefix(chunk.GetName(), "ins_") || sender.cmd.GetExpiresAt().AsTime().Sub(w.p.Clock.Now()) > 2*time.Minute {
		t.Fatalf("command %v", sender.cmd)
	}
	openProfile(t, priv, chunk.GetData())
	// One command in flight: another pass sends nothing new.
	id := sender.cmd.GetCommandId()
	writeProfiles(t, w)
	if sender.cmd.GetCommandId() != id {
		t.Fatal("second command while one is in flight")
	}
	// A result from another node is dropped (S-04).
	other := w.p.EnrollNode("other")
	other.MustHello(t)
	if _, err := w.p.App.NodeLink.Process(t.Context(), other.NodeID, 1, paneltest.Result(id, "")); err != nil {
		t.Fatal(err)
	}
	var pending *string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT pending_command FROM backups.profile_locations WHERE location=$1`, location).Scan(&pending); err != nil || pending == nil || *pending != id {
		t.Fatalf("foreign result consumed: %v %v", pending, err)
	}
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, paneltest.Result(id, "")); err != nil {
		t.Fatal(err)
	}
	var written *time.Time
	var files int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT last_written_at,(SELECT count(*) FROM backups.profile_files f WHERE f.location=l.location) FROM backups.profile_locations l WHERE location=$1`, location).Scan(&written, &files); err != nil || written == nil || files != 1 {
		t.Fatalf("node write not recorded: %v %d %v", written, files, err)
	}
	// A refusal backs off with node_refused; an unanswered command expires.
	w.p.CreateUser("node-change", false)
	w.p.Clock.Advance(backups.ProfileDebounce)
	writeProfiles(t, w)
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, paneltest.Result(sender.cmd.GetCommandId(), "disk_reserve_exceeded")); err != nil {
		t.Fatal(err)
	}
	var code *string
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT error_code FROM backups.profile_locations WHERE location=$1`, location).Scan(&code); err != nil || code == nil || *code != "node_refused" {
		t.Fatalf("refusal %v %v", code, err)
	}
	w.p.Clock.Advance(time.Minute)
	writeProfiles(t, w)
	w.p.Clock.Advance(2*time.Minute + backups.ClockAllowance + time.Second)
	writeProfiles(t, w)
	var failures int
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT failures FROM backups.profile_locations WHERE location=$1`, location).Scan(&failures); err != nil || failures != 2 {
		t.Fatalf("expired command not counted: %d %v", failures, err)
	}
}

// AC: SPEC-0006 AC-67
// Task: TASK-0415 AC-04
func TestProfileNodeRetentionRemovesOnlyRecordedFiles(t *testing.T) {
	w := setup(t)
	profileKey(t, w)
	target, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "node", Kind: openapi.NodeLocal})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.BindTarget(t.Context(), w.subj, w.node, &target.Id); err != nil {
		t.Fatal(err)
	}
	sender := &operationSender{}
	w.s.Sender = sender
	var removed []string
	for range backups.ProfileKeep + 3 {
		for {
			before := sender.cmd
			writeProfiles(t, w)
			if sender.cmd == before {
				break
			}
			if r := sender.cmd.GetRemoveProfileFile(); r != nil {
				removed = append(removed, r.GetName())
			}
			if _, err := w.p.App.NodeLink.Process(t.Context(), w.node, 1, paneltest.Result(sender.cmd.GetCommandId(), "")); err != nil {
				t.Fatal(err)
			}
		}
		w.p.Clock.Advance(backups.ProfileMaxAge)
	}
	var names []string
	rows, _ := w.p.Pool.Query(t.Context(), `SELECT name FROM backups.profile_files WHERE location=$1 ORDER BY created_at`, target.Id+"/"+w.node)
	names, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(names) != backups.ProfileKeep+1 || len(removed) != 2 || slices.Contains(names, removed[0]) || slices.Contains(removed, names[0]) {
		t.Fatalf("names %d removed %v %v", len(names), removed, err)
	}
}

// SPEC-0006 D123: a daemon on an older contract gets no profile command,
// no failure and no backoff; once it reconnects on a current contract the
// next pass writes its profile.
// AC: SPEC-0006 AC-69
// Task: TASK-0415 AC-05
func TestProfileSkipsOutdatedDaemonsWithoutFailing(t *testing.T) {
	w := setup(t)
	profileKey(t, w)
	target, err := w.s.SaveTarget(t.Context(), w.subj, "", backups.TargetInput{Name: "node", Kind: openapi.NodeLocal})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.BindTarget(t.Context(), w.subj, w.node, &target.Id); err != nil {
		t.Fatal(err)
	}
	sender := &operationSender{}
	w.s.Sender = sender
	location := target.Id + "/" + w.node
	contract := func(v string) {
		t.Helper()
		if _, err := w.p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET contract_version=$2 WHERE id=$1`, w.node, v); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (outdated bool, failures int, next *time.Time, pending *string) {
		t.Helper()
		if err := w.p.Pool.QueryRow(t.Context(), `SELECT daemon_outdated,failures,next_attempt_at,pending_command FROM backups.profile_locations WHERE location=$1`, location).Scan(&outdated, &failures, &next, &pending); err != nil {
			t.Fatal(err)
		}
		return
	}
	// A transfer in flight when the node comes back on the previous minor
	// is dropped without a failure.
	writeProfiles(t, w)
	if sender.cmd == nil {
		t.Fatal("current node got no command")
	}
	contract(infra.PreviousContractVersion)
	sender.cmd = nil
	for range 3 {
		writeProfiles(t, w)
		w.p.Clock.Advance(backups.ProfileMaxAge)
	}
	if sender.cmd != nil {
		t.Fatalf("outdated daemon got %v", sender.cmd)
	}
	if outdated, failures, next, pending := state(); !outdated || failures != 0 || next != nil || pending != nil {
		t.Fatalf("outdated state %v %d %v %v", outdated, failures, next, pending)
	}
	// The node reconnects on the current contract: written on the next pass.
	contract(infra.ContractVersion)
	writeProfiles(t, w)
	if sender.cmd.GetWriteProfileChunk() == nil {
		t.Fatalf("no profile after the upgrade: %v", sender.cmd)
	}
	if outdated, failures, _, _ := state(); outdated || failures != 0 {
		t.Fatalf("after upgrade %v %d", outdated, failures)
	}
}

// D123: every current NodeLink contract can carry the profile commands; a
// contract bump must add its version to ProfileContracts.
// AC: SPEC-0006 AC-69
// Task: TASK-0415 AC-05
func TestProfileContractsIncludeTheCurrentContract(t *testing.T) {
	if !slices.Contains(backups.ProfileContracts, infra.ContractVersion) || slices.Contains(backups.ProfileContracts, infra.PreviousContractVersion) {
		t.Fatalf("ProfileContracts %v, current %s, previous %s", backups.ProfileContracts, infra.ContractVersion, infra.PreviousContractVersion)
	}
}
