package cli

import (
	"bytes"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/shared/ids"
)

func TestSchedulesRunDueCLIIsIdempotent(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	node := p.EnrollNode("due")
	node.MustHello(t)
	server, _ := p.CreateServer(p.Login(root), node.NodeID, root.ID)
	schedule := ids.New(ids.Schedule)
	now := p.Clock.Now()
	if _, err := p.Pool.Exec(t.Context(), `INSERT INTO schedules.schedules(id,server_id,name,cron,timezone,active,only_when_online,authority_user_id,next_run_at,created_at,updated_at)
		VALUES($1,$2,'test','* * * * *','UTC',true,false,$3,$4,$4,$4)`, schedule, server, root.ID, now); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		runMaintenanceCLI(t, p, "schedules", "run-due")
		var runs, jobs int
		err := p.Pool.QueryRow(t.Context(), `SELECT count(*),
			(SELECT count(*) FROM river_job j JOIN schedules.runs r ON j.args->>'run_id'=r.id WHERE j.kind='schedules.run' AND r.schedule_ref=$1)
			FROM schedules.runs WHERE schedule_ref=$1 AND kind='due' AND state='queued'`, schedule).Scan(&runs, &jobs)
		if err != nil || runs != 1 || jobs != 1 {
			t.Fatalf("run-due wrote %d runs and %d jobs: %v", runs, jobs, err)
		}
	}
}

func runMaintenanceCLI(t *testing.T, p *paneltest.Panel, args ...string) {
	t.Helper()
	var out, logs bytes.Buffer
	env := map[string]string{config.EnvDatabaseURL: p.DBURL.Reveal(), config.EnvMasterKeyFile: p.KeyPath}
	code := Main(t.Context(), args, IO{Stdout: &out, Stderr: &logs, Clock: p.Clock, Env: func(key string) string { return env[key] }})
	if code != 0 {
		t.Fatalf("%v: exit %d: %s", args, code, logs.String())
	}
}
