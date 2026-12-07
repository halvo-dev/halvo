package migrations_test

import (
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0013 D19, D25(19), D31(1), D32(2) (TASK-0123): 00094 is expand-only:
// every server reads as bridge and every allocation as port; a macvlan
// address is unique per node and IPv4; a pool is all three columns or
// none. Down keeps every server (the macvlan primary is cleared, the
// addresses removed). 00095 adds the notifications schema; a server's and
// a user's notifications go with them; down drops the schema.
func TestNetworkModesAndNotificationsMigrationUpDown(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 93); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	must := func(sql string, args ...any) {
		t.Helper()
		if err := exec(sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	must(`INSERT INTO auth.users(id,username,email,password_hash,root_admin,created_at)
 VALUES('usr_0000000000000000000000net1','net','net@example.test','$argon2id$v=19$m=65536,t=3,p=4$x$y',false,now());
 INSERT INTO infra.nodes(id,name,public_url,enrollment_epoch,hello_session,created_at)
 VALUES('node_0000000000000000000000net1','net','http://127.0.0.1:18103',0,0,now());
 INSERT INTO servers.servers(id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,provisioning,runtime_state,observed_generation,created_at)
 VALUES('srv_0000000000000000000000net1','a','node_0000000000000000000000net1','usr_0000000000000000000000net1','halvo-test-server',512,50,1024,1,'ready','offline',1,now());
 INSERT INTO infra.allocations(id,node_id,ip,port,created_at) VALUES('alloc_000000000000000000000net1','node_0000000000000000000000net1','192.0.2.1',25565,now())`)
	if _, err := provider.UpTo(ctx, 94); err != nil {
		t.Fatal(err)
	}
	var mode, kind string
	if err := pool.QueryRow(ctx, `SELECT s.network_mode, a.kind FROM servers.servers s, infra.allocations a`).Scan(&mode, &kind); err != nil || mode != "bridge" || kind != "port" {
		t.Fatalf("defaults %q %q %v", mode, kind, err)
	}
	must(`INSERT INTO infra.allocations(id,node_id,ip,port,kind,server_id,created_at) VALUES('alloc_000000000000000000000net2','node_0000000000000000000000net1','10.77.1.0',25565,'macvlan','srv_0000000000000000000000net1',now());
 UPDATE servers.servers SET network_mode='macvlan', primary_allocation_id='alloc_000000000000000000000net2';
 UPDATE infra.nodes SET macvlan_subnet='10.77.0.0/16', macvlan_gateway='10.77.0.1', macvlan_ip_range='10.77.1.0/29'`)
	for name, bad := range map[string]string{
		"duplicate address":  `INSERT INTO infra.allocations(id,node_id,ip,port,kind,created_at) VALUES('alloc_000000000000000000000net3','node_0000000000000000000000net1','10.77.1.0',30000,'macvlan',now())`,
		"IPv6 address":       `INSERT INTO infra.allocations(id,node_id,ip,port,kind,created_at) VALUES('alloc_000000000000000000000net4','node_0000000000000000000000net1','fd00::5',25565,'macvlan',now())`,
		"unknown kind":       `INSERT INTO infra.allocations(id,node_id,ip,port,kind,created_at) VALUES('alloc_000000000000000000000net5','node_0000000000000000000000net1','10.77.1.9',25565,'ipvlan',now())`,
		"partial pool":       `UPDATE infra.nodes SET macvlan_gateway=NULL`,
		"unknown mode":       `UPDATE servers.servers SET network_mode='host'`,
		"notifications yet?": `SELECT 1 FROM notifications.notifications`,
	} {
		if err := exec(bad); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := provider.UpTo(ctx, 95); err != nil {
		t.Fatal(err)
	}
	must(`INSERT INTO notifications.notifications(id,user_id,kind,params,link,server_id,created_at)
 VALUES('ntf_0000000000000000000000net1','usr_0000000000000000000000net1','backup_failed','{"server_name":"a"}','/servers/srv_0000000000000000000000net1/backups','srv_0000000000000000000000net1',now())`)
	for name, bad := range map[string]string{
		"unknown kind":   `INSERT INTO notifications.notifications(id,user_id,kind,params,created_at) VALUES('ntf_0000000000000000000000net2','usr_0000000000000000000000net1','text','{}',now())`,
		"absolute link":  `INSERT INTO notifications.notifications(id,user_id,kind,params,link,created_at) VALUES('ntf_0000000000000000000000net3','usr_0000000000000000000000net1','node_offline','{}','https://x',now())`,
		"params > 2 KiB": `INSERT INTO notifications.notifications(id,user_id,kind,params,created_at) VALUES('ntf_0000000000000000000000net4','usr_0000000000000000000000net1','node_offline',jsonb_build_object('a',repeat('x',3000)),now())`,
		"banner window":  `INSERT INTO notifications.banners(id,position,text_en,text_de,severity,audience,starts_at,ends_at,updated_at) VALUES('bnr_0000000000000000000000net1',0,'a','b','info','all',now(),now()-interval '1 hour',now())`,
	} {
		if err := exec(bad); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// A deleted server takes its notifications along.
	must(`UPDATE servers.servers SET primary_allocation_id=NULL; DELETE FROM infra.allocations; DELETE FROM servers.servers`)
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notifications.notifications`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d notifications of a deleted server %v", n, err)
	}
	must(`INSERT INTO servers.servers(id,name,node_id,owner_id,egg,memory_mib,cpu_percent,disk_mib,generation,provisioning,runtime_state,observed_generation,created_at,network_mode)
 VALUES('srv_0000000000000000000000net2','b','node_0000000000000000000000net1','usr_0000000000000000000000net1','halvo-test-server',512,50,1024,1,'ready','offline',1,now(),'macvlan');
 INSERT INTO infra.allocations(id,node_id,ip,port,kind,server_id,created_at) VALUES('alloc_000000000000000000000net6','node_0000000000000000000000net1','10.77.1.1',25565,'macvlan','srv_0000000000000000000000net2',now());
 UPDATE servers.servers SET primary_allocation_id='alloc_000000000000000000000net6'`)
	if _, err := provider.DownTo(ctx, 93); err != nil {
		t.Fatal(err)
	}
	var servers, allocs int
	var primary *string
	if err := pool.QueryRow(ctx, `SELECT count(*), max(primary_allocation_id) FROM servers.servers`).Scan(&servers, &primary); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM infra.allocations`).Scan(&allocs); err != nil {
		t.Fatal(err)
	}
	if servers != 1 || primary != nil || allocs != 0 {
		t.Fatalf("down: %d servers primary %v, %d allocations", servers, primary, allocs)
	}
	if err := exec(`SELECT 1 FROM notifications.notifications`); err == nil {
		t.Fatal("the notifications schema survived down")
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
}

// TASK-0123 review F6 (coordinator msg_7e6b8119d23f): 00099 renumbers hand
// made duplicate banner positions deterministically (position, updated_at,
// id) before it adds UNIQUE (position); afterwards a duplicate is refused;
// Down drops the constraint again.
func TestBannerPositionMigrationUpDown(t *testing.T) {
	ctx := t.Context()
	pool := paneltest.PoolFor(t, paneltest.EmptyDatabaseURL(t))
	sqlDB := stdlib.OpenDBFromPool(pool)
	t.Cleanup(func() { _ = sqlDB.Close() })
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, migrations.FS(),
		goose.WithTableName("platform_goose_version"), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 98); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO notifications.banners (id, position, text_en, text_de, severity, audience, updated_at) VALUES ($1, $2, 'x', 'y', 'info', 'all', $3)`
	rows := []struct {
		id  string
		pos int
		at  string
	}{
		{"bnr_0000000000000000000000000c", 0, "2026-01-03T00:00:00Z"},
		{"bnr_0000000000000000000000000a", 0, "2026-01-01T00:00:00Z"},
		{"bnr_0000000000000000000000000b", 0, "2026-01-01T00:00:00Z"},
		{"bnr_0000000000000000000000000d", 4, "2026-01-01T00:00:00Z"},
	}
	for _, r := range rows {
		if _, err := pool.Exec(ctx, insert, r.id, r.pos, r.at); err != nil {
			t.Fatalf("duplicates before 00099: %v", err)
		}
	}
	if _, err := provider.UpTo(ctx, 99); err != nil {
		t.Fatalf("00099 on duplicates: %v", err)
	}
	want := map[string]int{"bnr_0000000000000000000000000a": 0, "bnr_0000000000000000000000000b": 1, "bnr_0000000000000000000000000c": 2, "bnr_0000000000000000000000000d": 3}
	for id, pos := range want {
		var got int
		if err := pool.QueryRow(ctx, `SELECT position FROM notifications.banners WHERE id=$1`, id).Scan(&got); err != nil || got != pos {
			t.Fatalf("%s: position %d %v, want %d", id, got, err, pos)
		}
	}
	if _, err := pool.Exec(ctx, insert, "bnr_0000000000000000000000000e", 3, "2026-01-01T00:00:00Z"); err == nil {
		t.Fatal("a duplicate position after 00099 was accepted")
	}
	if _, err := provider.DownTo(ctx, 98); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, insert, "bnr_0000000000000000000000000e", 3, "2026-01-01T00:00:00Z"); err != nil {
		t.Fatalf("Down kept the constraint: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM notifications.banners WHERE id='bnr_0000000000000000000000000e'`); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
}
