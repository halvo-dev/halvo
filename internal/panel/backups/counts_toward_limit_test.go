package backups_test

import (
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The server has one slot and one backup. In every state of this backup each
// answer says that it takes the slot exactly when the next backup is refused.
//
// Task: TASK-0680 AC-01
func TestCountsTowardLimitIsTheRuleOfCreate(t *testing.T) {
	w := opsWorld(t, 1)
	id := w.createBackup(t, false).Id
	settle := func() {
		w.exec(t, `UPDATE backups.operation_commands SET state='succeeded'`)
		w.endLeases(t)
	}
	settle()
	// answers are the values of the field in every answer that has a backup.
	answers := func(client bool) map[string]*bool {
		out := map[string]*bool{}
		if client {
			one, err := w.s.Get(t.Context(), w.subj, w.server, id)
			if err != nil {
				t.Fatal(err)
			}
			out["get"] = one.CountsTowardLimit
			list, err := w.s.List(t.Context(), w.subj, w.server)
			if err != nil {
				t.Fatal(err)
			}
			for _, b := range list.Data {
				if b.Id == id {
					out["list"] = b.CountsTowardLimit
				}
			}
		}
		one, err := w.s.AdminBackup(t.Context(), w.subj, id)
		if err != nil {
			t.Fatal(err)
		}
		out["admin get"] = one.CountsTowardLimit
		list, err := w.s.ListAdminBackups(t.Context(), w.subj, openapi.ListAdminBackupsParams{})
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range list.Data {
			if b.Id == id {
				out["admin list"] = b.CountsTowardLimit
			}
		}
		return out
	}
	check := func(name string, client, want bool) {
		t.Helper()
		got := answers(client)
		if n := map[bool]int{true: 4, false: 2}[client]; len(got) != n {
			t.Fatalf("%s: %d answers, want %d", name, len(got), n)
		}
		for answer, v := range got {
			if v == nil || *v != want {
				t.Errorf("%s: %s says %v, want %v", name, answer, v, want)
			}
		}
	}

	type deletion struct{ state, reason string }
	for _, state := range []string{"pending", "running", "uncertain", "succeeded", "failed"} {
		for _, d := range []deletion{{}, {"cancel_requested", "user"}, {"pending", "user"}, {"pending", "admin"}, {"pending", "rotation"}, {"failed", "user"}, {"failed", "admin"}, {"failed", "rotation"}} {
			name := state + " " + d.state + " " + d.reason
			w.exec(t, `UPDATE backups.backups SET state=$2,deletion_state=nullif($3,''),deletion_reason=nullif($4,'') WHERE id=$1`, id, state, d.state, d.reason)
			want := state != "failed" && d != deletion{"failed", "rotation"}
			check(name, true, want)
			next, err := w.s.Create(t.Context(), w.subj, w.server, backups.CreateInput{}, backups.CreateOptions{})
			switch {
			case err == nil:
				if want {
					t.Errorf("%s: another backup was accepted", name)
				}
				w.exec(t, `UPDATE backups.backups SET state='failed' WHERE id=$1`, next.Id)
				settle()
			case problem.CodeOf(err) != apierrors.BackupLimitReached:
				t.Fatalf("%s: %v", name, err)
			case !want:
				t.Errorf("%s: another backup was refused", name)
			}
		}
	}

	// The backup of a server that is gone has no limit to count toward.
	w.exec(t, `UPDATE backups.backups SET state='succeeded',deletion_state=NULL,deletion_reason=NULL,server_id=NULL WHERE id=$1`, id)
	check("without a server", false, false)
}
