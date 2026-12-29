package platform

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/revocation"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// enrollNode writes the files of a new enrollment, as halvod enroll --force
// does.
func enrollNode(t *testing.T, stateDir string, epoch uint64) enroll.State {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	state := enroll.State{NodeID: ids.New(ids.Node), Epoch: epoch, Panel: "https://panel.example.com", PanelOrigin: "https://panel.example.com", NodePublicKey: pub, SigningKeys: tokens.KeySet{"current": pub}}
	identity, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"node.json": identity, "node.key": key} {
		if err := os.WriteFile(filepath.Join(stateDir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return state
}

// storeRows are the rows of every table of the store, read beside it.
func storeRows(t *testing.T, stateDir string) map[string]string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(stateDir, "daemon.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	out := map[string]string{}
	for _, table := range column(t, db, "SELECT name FROM sqlite_master WHERE type='table'") {
		out[table] = tableRows(t, db, table)
	}
	return out
}

func tableRows(t *testing.T, db *sql.DB, table string) string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), "SELECT * FROM "+table) //nolint:gosec // a table of the store
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	names, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	values := make([]any, len(names))
	for i := range values {
		values[i] = new(any)
	}
	var b strings.Builder
	for rows.Next() {
		if err := rows.Scan(values...); err != nil {
			t.Fatal(err)
		}
		for _, v := range values {
			_, _ = fmt.Fprintf(&b, "%v|", *v.(*any))
		}
		b.WriteString("\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func column(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// halvod doctor and halvod maintenance run beside the daemon, also after halvod
// enroll --force and before the restart, when node.json is newer than the store.
// They leave alone what the daemon and its panel count on: the number of the
// enrollment, the events that are left, the cursors and the revocations.
//
// Task: TASK-0715 AC-02
func TestCommandsLeaveTheStoreOfTheDaemonAlone(t *testing.T) {
	saved := openDoctorRuntime
	t.Cleanup(func() { openDoctorRuntime = saved })
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return &fakeDoctorRuntime{}, nil }
	t.Setenv("DOCKER_HOST", "tcp://"+emptyDocker(t, "/var/lib/docker").Listener.Addr().String())
	root := t.TempDir()
	stateDir, serversDir := filepath.Join(root, "state"), filepath.Join(root, "servers")
	for _, dir := range []string{stateDir, serversDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const epoch = 2
	state := enrollNode(t, stateDir, epoch)
	db, err := openStore(t.Context(), stateDir, state)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx, now := t.Context(), time.Now()
	user, server := ids.New(ids.User), ids.New(ids.Server)
	for i := range 3 {
		event, err := activity.Cleanup(now.Add(time.Duration(i-30)*24*time.Hour), 1, 1, 1) // the clock of the activity is old enough for the cleanup
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(
			db.Commit(ctx, nil, nil, &daemonv1.ServerStateChanged{ServerId: server}),
			db.CommitOperation(ctx, nil, &daemonv1.OperationEvent{Event: &daemonv1.OperationEvent_Lease{Lease: &daemonv1.LeaseEvent{AttemptId: "a"}}}),
			db.AppendActivity(ctx, event)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := db.ActivityBatch(ctx); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(db.Ack(ctx, epoch, 1), db.AckOperation(ctx, epoch, 1), db.AckActivity(ctx, epoch, 1, 0),
		db.AddBackupExport(ctx, store.BackupExport{ID: "e", ServerID: server, CreatedAt: now})); err != nil {
		t.Fatal(err)
	}
	authority, err := revocation.New(ctx, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(authority.Apply(ctx, []store.RevocationEntry{{Seq: 1, UserID: user, AuthVersion: 5}, {Seq: 3, ServerID: server, GrantGeneration: 4}}, 0, nil), authority.CaughtUp(ctx)); err != nil {
		t.Fatal(err)
	}

	before := storeRows(t, stateDir)
	for _, tc := range []struct {
		name   string
		enroll uint64 // the number of a newer node.json
	}{{name: "the same enrollment"}, {"enrolled again", epoch + 1}, {"enrolled again after a restore", epoch - 1}, {"the same number", epoch}} {
		if tc.enroll != 0 {
			enrollNode(t, stateDir, tc.enroll)
		}
		changed := func(command string, but ...string) {
			t.Helper()
			after := storeRows(t, stateDir)
			for _, table := range slices.Sorted(maps.Keys(before)) {
				if !slices.Contains(but, table) && after[table] != before[table] {
					t.Errorf("%s, %s: %s was\n%sand is\n%s", tc.name, command, table, before[table], after[table])
				}
			}
			before = after
		}
		c, err := config.Parse([]string{"doctor", "--probe", "--json", "--state-dir", stateDir, "--servers-dir", serversDir})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		Doctor(ctx, c, &out)
		var parsed struct{ Checks []doctor.Check }
		if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
			t.Fatal(err, out.String())
		}
		for _, check := range parsed.Checks {
			if check.ID == "disk_quota" && strings.Contains(check.Detail, "store") {
				t.Errorf("%s: the probe did not run: %s", tc.name, check.Detail)
			}
		}
		changed("doctor --probe", "quota_projects") // it reserves the project of the probe
		for _, args := range [][]string{{"cleanup"}, {"image-prune", "--dry-run"}} {
			c, err := config.Parse(slices.Concat([]string{"maintenance"}, args, []string{"--dev", "--listen=127.0.0.1:1", "--state-dir", stateDir, "--servers-dir", serversDir}))
			if err != nil {
				t.Fatal(err)
			}
			out.Reset()
			activityBefore, err := db.ActivityCursor(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if code := Maintenance(ctx, c, &out); code != 0 {
				t.Errorf("%s: maintenance %s ended with %d: %s", tc.name, args[0], code, &out)
			}
			// It adds its own event to the activity, and nothing else.
			changed("maintenance "+args[0], "activity_state", "activity_buffer", "activity_servers", "activity_clock", "sqlite_sequence")
			after, err := db.ActivityCursor(ctx)
			if err != nil {
				t.Fatal(err)
			}
			after.Bytes = activityBefore.Bytes
			if activityBefore.Buffered++; after != activityBefore {
				t.Errorf("%s, maintenance %s: the activity is %+v, want %+v", tc.name, args[0], after, activityBefore)
			}
		}
	}

	// The daemon goes on where it was.
	event := &daemonv1.ServerStateChanged{ServerId: server, OccurredAt: timestamppb.New(now)}
	if err := db.Commit(ctx, nil, nil, event); err != nil || event.GetEpoch() != epoch || event.GetSeq() != 4 {
		t.Errorf("the next event: %v, %v", event, err)
	}
	if err := db.Ack(ctx, epoch, 4); err != nil {
		t.Error(err)
	}
	if w, err := db.Watermark(ctx); err != nil || w.Cursor != 1 || w.MaxSeen != 3 || w.Users[user] != 5 || w.Servers[server] != 4 || w.Restarted {
		t.Errorf("revocations %+v, %v", w, err)
	}
}

// The store of the node is lost, and with it the version that revoked a console
// session. The session does not get in before the panel has sent its versions.
//
// Task: TASK-0715 AC-01
func TestARevokedConsoleAfterALostStore(t *testing.T) {
	t.Parallel()
	user := ids.New(ids.User)
	revoked := revocation.Session{UserID: user, ServerID: ids.New(ids.Server), AuthVersion: 2, GrantGeneration: 1, IgnoreStale: true}
	for name, again := range map[string]uint64{"the same enrollment": 0, "enrolled again": 8} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stateDir := t.TempDir()
			state := enrollNode(t, stateDir, 7)
			start := func() (*store.Store, *revocation.Authority) {
				t.Helper()
				db, err := openStore(t.Context(), stateDir, state)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Close() })
				authority, err := revocation.New(t.Context(), db, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(authority.Close)
				return db, authority
			}
			db, authority := start()
			if err := authority.Apply(t.Context(), []store.RevocationEntry{{Seq: 1, UserID: user, AuthVersion: 3}}, 1, nil); err != nil {
				t.Fatal(err)
			}
			if err := authority.Check(revoked); err == nil {
				t.Fatal("the session is not revoked")
			}
			authority.Close()
			if err := errors.Join(db.Close(), os.Remove(filepath.Join(stateDir, "daemon.db"))); err != nil {
				t.Fatal(err)
			}
			if again != 0 {
				state = enrollNode(t, stateDir, again)
			}
			if _, authority = start(); authority.Check(revoked) == nil {
				t.Error("a revoked console session gets in before the first connection to the panel")
			}
		})
	}
}

// A second halvod with the state directory of a running one ends, and leaves
// there what the first one has written: its process ID, by which the doctor
// finds it, and the account files of the containers.
//
// Task: TASK-0715 AC-02
func TestASecondHalvodLeavesTheStateDirectoryAlone(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stateDir, serversDir := filepath.Join(root, "state"), filepath.Join(root, "servers")
	for _, dir := range []string{stateDir, serversDir, filepath.Join(stateDir, "etc")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	db, err := openStore(t.Context(), stateDir, enrollNode(t, stateDir, 2))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	of := map[string]string{limitsState: "1", "etc/passwd": "of the first"}
	for name, content := range of {
		if err := os.WriteFile(filepath.Join(stateDir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := config.Parse([]string{"run", "--dev", "--listen=127.0.0.1:1", "--state-dir", stateDir, "--servers-dir", serversDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(t.Context(), c); !errors.Is(err, store.ErrInUse) {
		t.Fatal("the second halvod ends with", err)
	}
	for name, content := range of {
		if b, err := os.ReadFile(filepath.Join(stateDir, name)); err != nil || string(b) != content { //nolint:gosec // a file of this test
			t.Errorf("%s is now %q, %v", name, b, err)
		}
	}
}
