package migrations_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Migration 00121 is expand only: existing rows stay as they are, the
// statements of the published v1.0.0-beta.1 panel (schema 00119) keep working
// on the new schema, and down (also with rows of the new action) and up again
// are safe.
//
// Task: TASK-0622 AC-03
func TestScheduleDeleteFilesMigration(t *testing.T) {
	ctx := context.Background()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(), goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	refused := func(code, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != code {
			t.Errorf("%s: got %v, want SQLSTATE %s", sql, err, code)
		}
	}
	text := func(sql string) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, sql).Scan(&s); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return s
	}
	// The statements of beta.1 (schedules/service.go, schedules/run.go and
	// servers/store/queries.sql, InsertCommand): they name their columns.
	const (
		insertTask = `INSERT INTO schedules.tasks(id,schedule_id,sequence,action,payload,offset_seconds,continue_on_failure) VALUES($1,$2,$3,$4,$5,0,false)`
		insertRun  = `INSERT INTO schedules.runs(id,schedule_id,schedule_ref,server_id,authority_user_id,schedule_version,only_when_online,kind,state,scheduled_for,created_at,deadline,finished_at) VALUES($1,$2,$2,'srv_1','usr_1',1,false,'manual',$3,NULL,now(),now(),NULL)`
		insertStep = `INSERT INTO schedules.run_steps(run_id,sequence,action,payload,offset_seconds,continue_on_failure,state,effect_id,ready_at,deadline) VALUES($1,$2,$3,$4,0,false,$5,$1||'/'||$2::int,now(),now())`
		insertCmd  = `INSERT INTO servers.commands (id, server_id, node_id, action, generation, status, expires_at, created_at) VALUES ($1, 'srv_1', 'node_1', $2, 1, 'pending', now(), now())`
		insertSch  = `INSERT INTO schedules.schedules(id,server_id,name,cron,timezone,active,only_when_online,authority_user_id,version,created_at,updated_at) VALUES($1,'srv_1','s','0 4 * * *','UTC',true,false,'usr_1',1,now(),now())`
		power      = `{"power":"stop"}`
		payload    = `{"delete_files":["logs/latest.log"]}`
	)
	if _, err := p.UpTo(ctx, 120); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO auth.users(id,username,email,password_hash,root_admin,created_at)
 VALUES('usr_1','owner','owner@example.test','$argon2id$v=19$m=65536,t=3,p=4$x$y',false,now())`)
	exec(`INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at) VALUES('node_1','n','http://127.0.0.1:18102',0,0,now())`)
	exec(`INSERT INTO servers.servers(id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,provisioning,runtime_state,observed_generation,created_at)
 VALUES('srv_1','s','node_1','usr_1','halvo-test-server',512,50,1024,1,'ready','offline',1,now())`)
	old := func(suffix string) {
		t.Helper()
		exec(insertSch, "sch_"+suffix)
		exec(insertRun, "run_"+suffix, "sch_"+suffix, "running")
		for i, a := range []string{"power", "command", "backup"} {
			exec(insertTask, "tsk_"+suffix+a, "sch_"+suffix, i+1, a, power)
			exec(insertStep, "run_"+suffix, i+1, a, power, "waiting")
		}
		for _, a := range []string{"create", "start", "stop", "install", "reinstall", "update_resources", "restart", "kill", "delete", "console",
			"transfer_prepare", "transfer_out", "transfer_commit", "transfer_cancel", "transfer_cleanup"} {
			exec(insertCmd, "cmd_"+suffix+a, a)
		}
		// beta.1 completes a command and reads the console columns.
		exec(`UPDATE servers.commands SET console_line='say hi' WHERE id=$1`, "cmd_"+suffix+"console")
		exec(`UPDATE servers.commands SET status='succeeded', completed_at=now() WHERE id=$1`, "cmd_"+suffix+"console")
	}
	all := func() string {
		t.Helper()
		return text(`SELECT jsonb_build_array(
 (SELECT jsonb_agg(to_jsonb(x) ORDER BY id) FROM schedules.schedules x), (SELECT jsonb_agg(to_jsonb(x) ORDER BY id) FROM schedules.tasks x),
 (SELECT jsonb_agg(to_jsonb(x) ORDER BY id) FROM schedules.runs x), (SELECT jsonb_agg(to_jsonb(x) ORDER BY run_id,sequence) FROM schedules.run_steps x),
 (SELECT jsonb_agg(to_jsonb(x) - 'delete_paths' - 'delete_results' ORDER BY id) FROM servers.commands x))::text`)
	}
	old("before")
	refused("23514", insertCmd, "cmd_early", "delete_files")
	before := all()

	if _, err := p.UpTo(ctx, 121); err != nil {
		t.Fatal(err)
	}
	if got := all(); got != before {
		t.Errorf("up changed existing rows:\n%s\n%s", before, got)
	}
	if n := text(`SELECT count(*)::text FROM servers.commands WHERE delete_paths IS NOT NULL OR delete_results IS NOT NULL`); n != "0" {
		t.Errorf("%s existing commands got a value", n)
	}
	old("after")
	for _, unknown := range []string{"pause", "delete_file", ""} {
		refused("23514", insertCmd, "cmd_x", unknown)
		refused("23514", insertTask, "tsk_x", "sch_after", 9, unknown, power)
		refused("23514", insertStep, "run_after", 9, unknown, power, "waiting")
	}

	// The columns: 1 to 20 paths, one result per path, only on the action.
	exec(insertCmd, "cmd_new", "delete_files")
	set := `UPDATE servers.commands SET delete_paths=$2, delete_results=$3::jsonb WHERE id=$1`
	exec(set, "cmd_new", strings.Split(strings.Repeat("a,", 19)+"a", ","), nil)
	exec(set, "cmd_new", []string{"a", "b"}, `[{}, {"error_code": "not_found"}]`)
	for _, bad := range []struct {
		id      string
		paths   []string
		results any
	}{
		{"cmd_afterstop", []string{"a"}, nil},
		{"cmd_new", []string{}, nil},
		{"cmd_new", strings.Split(strings.Repeat("a,", 20)+"a", ","), nil},
		{"cmd_new", nil, `[{}]`},
		{"cmd_new", []string{"a", "b"}, `[{}]`},
		{"cmd_new", []string{"a"}, `{}`},
	} {
		refused("23514", set, bad.id, bad.paths, bad.results)
	}
	refused("23514", `UPDATE servers.commands SET delete_paths=ARRAY['a',NULL] WHERE id='cmd_new'`)

	// Rows of the new action in every place, then down: a schedule with the
	// new task first and between others, an open run and a finished run.
	exec(`UPDATE servers.servers SET last_command_id='cmd_new'`)
	exec(insertSch, "sch_new")
	for i, a := range []string{"delete_files", "power", "delete_files", "command"} {
		exec(insertTask, "tsk_new"+string(rune('1'+i)), "sch_new", 2*i+1, a, payload)
	}
	exec(insertRun, "run_newopen", "sch_new", "running")
	exec(insertStep, "run_newopen", 1, "power", power, "succeeded")
	exec(insertStep, "run_newopen", 2, "delete_files", payload, "running")
	exec(insertStep, "run_newopen", 3, "power", power, "waiting")
	exec(insertRun, "run_newdone", "sch_new", "succeeded")
	exec(insertStep, "run_newdone", 1, "delete_files", payload, "succeeded")
	exec(insertStep, "run_newdone", 2, "power", power, "succeeded")
	const oldRows = `SELECT jsonb_build_array((SELECT jsonb_agg(to_jsonb(x) ORDER BY id) FROM schedules.schedules x WHERE id<>'sch_new'),
 (SELECT jsonb_agg(to_jsonb(x) ORDER BY id) FROM schedules.tasks x WHERE schedule_id<>'sch_new'),
 (SELECT jsonb_agg(to_jsonb(x) ORDER BY run_id,sequence) FROM schedules.run_steps x WHERE run_id NOT LIKE 'run_new%'))::text`
	kept := text(oldRows)
	if _, err := p.DownTo(ctx, 120); err != nil {
		t.Fatal(err)
	}
	if got := text(oldRows); got != kept {
		t.Errorf("down changed other rows:\n%s\n%s", kept, got)
	}
	for sql, want := range map[string]string{
		`SELECT string_agg(id||':'||sequence, ',' ORDER BY sequence) FROM schedules.tasks WHERE schedule_id='sch_new'`:                             "tsk_new2:1,tsk_new4:2",
		`SELECT string_agg(run_id||':'||sequence||':'||state, ',' ORDER BY run_id,sequence) FROM schedules.run_steps WHERE run_id LIKE 'run_new%'`: "run_newdone:2:succeeded,run_newopen:1:succeeded,run_newopen:3:skipped",
		`SELECT string_agg(id||':'||state, ',' ORDER BY id) FROM schedules.runs WHERE id LIKE 'run_new%'`:                                          "run_newdone:succeeded,run_newopen:failed",
		`SELECT last_run_state FROM schedules.schedules WHERE id='sch_new'`:                                                                        "failed",
		`SELECT count(*)::text FROM servers.commands WHERE action='delete_files'`:                                                                  "0",
		`SELECT coalesce(last_command_id,'none') FROM servers.servers`:                                                                             "none",
	} {
		if got := text(sql); got != want {
			t.Errorf("after down: %s\n got %s\nwant %s", sql, got, want)
		}
	}
	refused("42703", "SELECT delete_paths FROM servers.commands")
	refused("23514", insertCmd, "cmd_late", "delete_files")
	refused("23514", insertTask, "tsk_late", "sch_after", 9, "delete_files", payload)
	refused("23514", insertStep, "run_after", 9, "delete_files", payload, "waiting")
	if _, err := p.UpTo(ctx, 121); err != nil {
		t.Fatal(err)
	}
	exec(insertCmd, "cmd_again", "delete_files")
	exec(insertTask, "tsk_again", "sch_after", 9, "delete_files", payload)
}
