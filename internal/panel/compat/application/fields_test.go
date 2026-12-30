package application_test

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/internal/shared/ids"
)

func (o object) has(t testing.TB, what string, want map[string]string) {
	t.Helper()
	for name, value := range want {
		if got := o.text(name); got != value {
			t.Errorf("%s: %s is %q, want %q", what, name, got, value)
		}
	}
}

// The recordings compare a date and a generated name only by their form. Here
// they are the ones of the database.
//
// AC: SPEC-0016 AC-06
func TestDatesAndNamesOfTheDatabase(t *testing.T) {
	const utc = ` AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"+00:00"')`
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newWorld(t, d).seed()
		w.databaseHost()
		w.jobs(w.succeed)
		answer(t, w.call("A40", http.MethodPost, "/servers/1/databases", map[string]any{"database": "world", "remote": "192.0.2.5", "host": 1}), http.StatusCreated)
		w.exec(`UPDATE databases.databases SET created_at = '2025-02-03T04:05:06Z'`)
		w.exec(`UPDATE databases.hosts SET created_at = '2025-03-04T05:06:07Z'`)
		w.exec(`UPDATE eggs.eggs SET created_at = '2025-04-05T06:07:08Z', updated_at = '2025-05-06T07:08:09Z'`)

		row := w.row(4, `SELECT schema, username, remote, to_char(created_at`+utc+` FROM databases.databases`)
		want := map[string]string{"database": row[0], "username": row[1], "remote": "192.0.2.5", "created_at": row[3], "updated_at": row[3]}
		if row[2] != "192.0.2.5" || row[3] != "2025-02-03T04:05:06+00:00" {
			t.Fatalf("the row %v", row)
		}
		answer(t, w.call("A39", http.MethodGet, "/servers/1/databases/1", nil), http.StatusOK).attributes().has(t, "a database", want)
		answer(t, w.call("A38", http.MethodGet, "/servers/1/databases", nil), http.StatusOK).list()[0].has(t, "the databases", want)

		id, err := ids.Parse(ids.Node, w.nodes[0])
		w.must(err)
		created := id.Time().UTC().Format("2006-01-02T15:04:05+00:00")
		if id.Time().Before(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)) {
			t.Fatalf("the node is from %s", created)
		}
		answer(t, w.call("A11", http.MethodGet, "/nodes/1", nil), http.StatusOK).attributes().has(t, "a node", map[string]string{"created_at": created, "updated_at": created})

		dates := map[string]string{"created_at": "2025-04-05T06:07:08+00:00", "updated_at": "2025-05-06T07:08:09+00:00"}
		if d == compat.Pterodactyl {
			for _, nest := range w.nests() {
				for _, egg := range answer(t, w.call("A45", http.MethodGet, "/nests/"+strconv.FormatInt(nest, 10)+"/eggs", nil), http.StatusOK).list() {
					egg.has(t, "an egg", dates)
				}
			}
			return
		}
		for _, egg := range answer(t, w.call("A47", http.MethodGet, "/eggs", nil), http.StatusOK).list() {
			egg.has(t, "an egg", dates)
		}
		answer(t, w.call("A54", http.MethodGet, "/database-hosts/1", nil), http.StatusOK).attributes().has(t, "a host",
			map[string]string{"created_at": "2025-03-04T05:06:07+00:00", "updated_at": "2025-03-04T05:06:07+00:00"})
	})
}

// The address that players see is a field of Halvo only: a new name of the
// host keeps it, unless it was the same as the host.
func TestDisplayAddressOfAHost(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	w.seedNodes()
	w.databaseHost()
	update := func(host string) string {
		t.Helper()
		answer(t, w.call("A56", http.MethodPatch, "/database-hosts/1", map[string]any{"name": "Main", "host": host, "port": 3306, "username": "dbhost", "password": "HostPassword1"}), http.StatusOK)
		return w.row(1, `SELECT display_address FROM databases.hosts`)[0]
	}
	if got := update("moved.example.com"); got != "moved.example.com" {
		t.Errorf("the display address %q did not follow its host", got)
	}
	w.exec(`UPDATE databases.hosts SET display_address = 'play.example.com'`)
	if got := update("again.example.com"); got != "play.example.com" {
		t.Errorf("the display address is %q", got)
	}
}
