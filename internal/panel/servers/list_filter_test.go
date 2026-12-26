package servers_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// TASK-0534 AC-01: listServers narrows by ownership and search for an
// admin, an owner and a subuser. The ID and the address match only the
// caller's own servers, the cursor pages through the matches only, and a
// filter never adds a server the caller cannot see.
func TestServerListOwnershipAndSearch(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.mustAllocs("192.0.2.10", "25565-25567")
	member, memberSession := w.user("member")
	onIP := func(ip string, port int) map[string]any {
		return explicit(w.alloc(ip, port))
	}
	lobby := w.mustCreateWith(onIP("192.0.2.10", 25565), map[string]any{"owner_id": w.owner.ID, "name": "Lobby 100%"})
	survival := w.mustCreateWith(onIP("192.0.2.10", 25567), map[string]any{"owner_id": w.owner.ID, "name": "Survival"})
	mine := w.mustCreateWith(onIP("192.0.2.10", 25566), map[string]any{"owner_id": member.ID, "name": "my lobby"})
	adminOwn := w.mustCreateWith(nil, map[string]any{"name": "Admin lobby"})
	w.member(lobby, member, "control.console")
	// The test node has no IPv6; the search reads the stored address only.
	w.exec(`UPDATE infra.allocations SET ip = '2001:db8::7', port = 25565 WHERE id = $1`, w.alloc("192.0.2.10", 25567))
	w.exec(`UPDATE infra.allocations SET alias = 'play.example.test' WHERE id = $1`, w.alloc("192.0.2.10", 25565))

	type page struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		NextCursor *string `json:"next_cursor"`
	}
	get := func(session string, q url.Values) page {
		t.Helper()
		res := w.do(session, http.MethodGet, "/api/client/servers?"+q.Encode(), nil)
		okStatus(t, q.Encode(), res, http.StatusOK)
		var p page
		res.JSON(t, &p)
		return p
	}
	// all follows the cursor one server at a time.
	all := func(session string, q url.Values) []string {
		t.Helper()
		out := []string{}
		q.Set("limit", "1")
		for {
			p := get(session, q)
			for _, s := range p.Data {
				out = append(out, s.ID)
			}
			if p.NextCursor == nil {
				return out
			}
			if len(out) > 10 {
				t.Fatalf("%s: the cursor does not end", q.Encode())
			}
			q.Set("cursor", *p.NextCursor)
		}
	}
	for _, c := range []struct {
		name, session, ownership, search string
		want                             []string
	}{
		{"owner default", w.ownerSession, "", "", []string{lobby, survival}},
		{"owner all", w.ownerSession, "all", "", []string{lobby, survival}},
		{"owner owner", w.ownerSession, "owner", "", []string{lobby, survival}},
		{"owner others", w.ownerSession, "others", "", nil},
		{"owner name", w.ownerSession, "", "LOBBY", []string{lobby}},
		{"owner blank search", w.ownerSession, "", "  ", []string{lobby, survival}},
		{"owner wildcard is literal", w.ownerSession, "", "%", []string{lobby}},
		{"owner underscore is literal", w.ownerSession, "", "Surviva_", nil},
		{"owner ID", w.ownerSession, "", survival, []string{survival}},
		{"owner address", w.ownerSession, "", "192.0.2.10:25565", []string{lobby}},
		{"owner IP", w.ownerSession, "", "192.0.2.10", []string{lobby}},
		{"owner IPv6 in brackets", w.ownerSession, "", "[2001:DB8::7]:25565", []string{survival}},
		{"owner alias", w.ownerSession, "", "play.example", []string{lobby}},
		{"owner search in others", w.ownerSession, "others", "lobby", nil},
		{"foreign server by name", w.ownerSession, "", "admin", nil},
		{"foreign server by ID", w.ownerSession, "", adminOwn, nil},
		{"foreign server by address", w.ownerSession, "", "192.0.2.10:25566", nil},

		{"member all", memberSession, "all", "", []string{lobby, mine}},
		{"member owner", memberSession, "owner", "", []string{mine}},
		{"member others", memberSession, "others", "", []string{lobby}},
		{"member name", memberSession, "", "lobby", []string{lobby, mine}},
		{"member name in others", memberSession, "others", "lobby", []string{lobby}},
		{"member shared ID", memberSession, "", lobby, nil},
		{"member shared address", memberSession, "", "192.0.2.10:25565", nil},
		{"member shared alias", memberSession, "", "play.example", nil},
		{"member own address", memberSession, "", "192.0.2.10", []string{mine}},

		{"admin all", w.admin, "", "", []string{adminOwn}},
		{"admin owner", w.admin, "owner", "", []string{adminOwn}},
		{"admin others", w.admin, "others", "", nil},
		{"admin name", w.admin, "all", "lobby", []string{adminOwn}},
	} {
		q := url.Values{}
		if c.ownership != "" {
			q.Set("ownership", c.ownership)
		}
		if c.search != "" {
			q.Set("search", c.search)
		}
		want := slices.Sorted(slices.Values(c.want))
		if got := all(c.session, q); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", c.name, got, want)
		}
	}
	for name, query := range map[string]string{
		"unknown ownership": "ownership=mine",
		"empty search":      "search=",
		"long search":       "search=" + strings.Repeat("x", 129),
		"NUL":               "search=%00",
	} {
		if res := w.do(w.ownerSession, http.MethodGet, "/api/client/servers?"+query, nil); res.Status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", name, res.Status, res.Body)
		}
	}
	if got := get(w.ownerSession, url.Values{"search": {strings.Repeat("ü", 128)}}); len(got.Data) != 0 {
		t.Errorf("128 characters: %v", got.Data)
	}
}

// TASK-0534 AC-01: a filtered page costs the same number of queries for 2
// and for 12 matching servers, and no more than the unfiltered
// list.
func TestFilteredListQueryCount(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	small, _ := w.user("small")
	large, _ := w.user("large")
	w.mustCreateWith(nil, map[string]any{"owner_id": small.ID, "name": "match"})
	for i := range 12 {
		id := w.mustCreateWith(nil, map[string]any{"owner_id": map[bool]string{true: large.ID, false: small.ID}[i%2 == 0], "name": "match"})
		if i%2 != 0 {
			w.member(id, large)
		}
	}
	var queries atomic.Int64
	deps := w.p.App.Servers.Deps
	deps.Pool = w.p.TracedPool(func(string) { queries.Add(1) })
	svc, err := servers.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	cost := func(user string, f servers.ListFilter, want int) int64 {
		t.Helper()
		queries.Store(0)
		out, _, err := svc.List(authz.WithGrantCache(context.Background()), authz.Subject{UserID: user}, f)
		if err != nil || len(out) != want {
			t.Fatalf("%+v: %d servers, want %d (%v)", f, len(out), want, err)
		}
		return queries.Load()
	}
	// One owned and one shared server, as the shared ones also need their
	// memberships.
	two := cost(large.ID, servers.ListFilter{Search: "match", Limit: 2}, 2)
	many := cost(large.ID, servers.ListFilter{Search: "match", Limit: 100}, 12)
	others := cost(large.ID, servers.ListFilter{Ownership: servers.OwnershipOthers, Limit: 100}, 6)
	plain := cost(large.ID, servers.ListFilter{Limit: 100}, 12)
	if two != many || others != many || many > plain {
		t.Fatalf("queries: 2 matches %d, 12 matches %d, 6 shared %d, unfiltered %d", two, many, others, plain)
	}
}

// TASK-0534: a key without server.details.read learns nothing from a search,
// neither from the page nor from its cursor.
func TestServerListSearchHidesUnreadableMatches(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	for _, name := range []string{"lobby a", "lobby b", "lobby c"} {
		w.mustCreateWith(nil, map[string]any{"owner_id": w.owner.ID, "name": name})
	}
	ctx := context.Background()
	f := servers.ListFilter{Search: "lobby", Limit: 1}
	blind := authz.NewKeySubject(w.owner.ID, ids.New(ids.Key), authz.AccountKey, []string{"server.files.read"}, false)
	if list, next, err := w.p.App.Servers.List(ctx, blind, f); err != nil || len(list) != 0 || next != "" {
		t.Fatalf("key without server.details.read: %d servers, cursor %q, %v", len(list), next, err)
	}
	key := authz.NewKeySubject(w.owner.ID, ids.New(ids.Key), authz.AccountKey, []string{"server.details.read"}, false)
	if list, next, err := w.p.App.Servers.List(ctx, key, f); err != nil || len(list) != 1 || next != list[0].ID {
		t.Fatalf("key with server.details.read: %d servers, cursor %q, %v", len(list), next, err)
	}
}
