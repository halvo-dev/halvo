package application_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/halvo/halvo/gen/compat"
)

func (w *world) nests() map[string]int64 {
	w.t.Helper()
	out := map[string]int64{}
	for _, n := range answer(w.t, w.call("A43", http.MethodGet, "/nests", nil), http.StatusOK).list() {
		out[n.text("name")] = n.int("id")
	}
	return out
}

// A nest is a tag of eggs and has the number of that text: a tag that is
// renamed is another nest, and one that comes back has its number again.
//
// Task: TASK-0529 AC-02
func TestNestNumbers(t *testing.T) {
	w := newWorld(t, compat.Pterodactyl)
	w.seedEggs()
	if got := w.nests(); len(got) != 2 || got["games"] != 1 || got["voice"] != 2 {
		t.Fatalf("nests %v", got)
	}
	w.tagEgg(w.eggs[2], "talk")
	renamed := w.nests()
	if _, there := renamed["voice"]; there || renamed["talk"] <= 2 {
		t.Fatalf("after a rename: %v", renamed)
	}
	refused(t, w.call("A44", http.MethodGet, "/nests/2", nil), http.StatusNotFound, "NotFoundHttpException", "")
	refused(t, w.call("A46", http.MethodGet, "/nests/2/eggs/3", nil), http.StatusNotFound, "NotFoundHttpException", "")
	w.tagEgg(w.eggs[2], "voice")
	if got := w.nests(); got["voice"] != 2 {
		t.Fatalf("the tag came back with another number: %v", got)
	}
	// An egg with two tags is in both nests and names the older one.
	w.tagEgg(w.eggs[0], "voice", "games")
	for nest := range int64(2) {
		path := "/nests/" + strconv.FormatInt(nest+1, 10) + "/eggs/1"
		if got := answer(t, w.call("A46", http.MethodGet, path, nil), http.StatusOK).attributes().int("nest"); got != 1 {
			t.Errorf("%s: nest %d", path, got)
		}
	}
	// An egg without a tag is in a nest of its own.
	w.tagEgg(w.eggs[1])
	untagged := w.nests()["untagged"]
	if untagged == 0 {
		t.Fatalf("nests %v", w.nests())
	}
	answer(t, w.call("A46", http.MethodGet, "/nests/"+strconv.FormatInt(untagged, 10)+"/eggs/2", nil), http.StatusOK)
}
