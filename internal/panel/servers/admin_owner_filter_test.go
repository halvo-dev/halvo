package servers_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
)

// Audit J-13 (TASK-0221): offboarding needs the servers a user owns.
// listAdminServers takes owner_id, combined with the search, the node
// filter, the cursor and the caller's node scope; an unknown user lists
// nothing and a malformed ID is 422 at /owner_id.
func TestAdminServerListOwnerFilter(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	other, _ := w.user("other")
	first := w.ownedServer(map[string]any{"name": "Lobby"})
	second := w.ownedServer(map[string]any{"name": "Survival"})
	foreign := w.mustCreateWith(nil, map[string]any{"owner_id": other.ID, "name": "Lobby two"})

	list := func(query string) []string {
		t.Helper()
		res := w.do(w.admin, http.MethodGet, "/api/application/servers?"+query, nil)
		okStatus(t, query, res, http.StatusOK)
		var body struct {
			Data []struct {
				ID      string `json:"id"`
				OwnerID string `json:"owner_id"`
			} `json:"data"`
			NextCursor *string `json:"next_cursor"`
		}
		res.JSON(t, &body)
		out := make([]string, 0, len(body.Data))
		for _, it := range body.Data {
			out = append(out, it.ID)
		}
		return out
	}
	sorted := func(in ...string) []string {
		out := slices.Clone(in)
		slices.Sort(out)
		return out
	}

	if got, want := list("owner_id="+w.owner.ID), sorted(first, second); !slices.Equal(got, want) {
		t.Fatalf("owner filter: %v, want %v", got, want)
	}
	if got := list("owner_id=" + other.ID); !slices.Equal(got, []string{foreign}) {
		t.Fatalf("other owner: %v, want [%s]", got, foreign)
	}
	if got := list("owner_id=" + w.owner.ID + "&query=Lobby"); !slices.Equal(got, []string{first}) {
		t.Fatalf("owner and search: %v, want [%s]", got, first)
	}
	if got := list("owner_id=" + w.owner.ID + "&node_id=" + w.d.NodeID); len(got) != 2 {
		t.Fatalf("owner and node: %v", got)
	}
	if got := list("owner_id=" + ids.New(ids.User)); len(got) != 0 {
		t.Fatalf("unknown owner: %v", got)
	}
	// The cursor pages through one owner's servers only.
	page1 := list("owner_id=" + w.owner.ID + "&limit=1")
	if len(page1) != 1 {
		t.Fatalf("page 1: %v", page1)
	}
	page2 := list("owner_id=" + w.owner.ID + "&limit=1&cursor=" + cursorAfter(t, w, page1[0]))
	if got, want := append(page1, page2...), sorted(first, second); !slices.Equal(got, want) {
		t.Fatalf("pages: %v, want %v", got, want)
	}

	res := w.do(w.admin, http.MethodGet, "/api/application/servers?owner_id=usr_bad", nil)
	okStatus(t, "malformed owner", res, http.StatusUnprocessableEntity)
	wantPointer(t, res, "/owner_id")
}

// cursorAfter reads the next_cursor of the one-item page that ends at id.
func cursorAfter(t *testing.T, w *lw, id string) string {
	t.Helper()
	res := w.do(w.admin, http.MethodGet, "/api/application/servers?owner_id="+w.owner.ID+"&limit=1", nil)
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		NextCursor *string `json:"next_cursor"`
	}
	res.JSON(t, &body)
	if len(body.Data) != 1 || body.Data[0].ID != id || body.NextCursor == nil {
		t.Fatalf("first page: %s", res.Body)
	}
	return *body.NextCursor
}
