package webhooks_test

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/webhooks"
	"github.com/halvo/halvo/internal/shared/ids"
)

type fixtureFile struct {
	Fixtures []fixture `json:"fixtures"`
}

type fixture struct {
	Name           string          `json:"name"`
	Valid          bool            `json:"valid"`
	StoredEvent    json.RawMessage `json:"stored_event"`
	WebhookPayload json.RawMessage `json:"webhook_payload"`
}

func loadFixtures(t testing.TB) []fixture {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/activity-fixtures.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var file fixtureFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	return file.Fixtures
}

func decode(t testing.TB, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func canonical(t testing.TB, raw []byte) []byte {
	t.Helper()
	out, err := genactivity.CanonicalJSON(decode(t, raw))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// storedEvent rebuilds the stored event of a fixture (the CanonicalEnvelope
// object of D53) as the Recorder hands it to the outbox writer.
func storedEvent(t testing.TB, raw []byte) genactivity.Event {
	t.Helper()
	v := decode(t, raw)
	str := func(x any) string { s, _ := x.(string); return s }
	at := func(x any) time.Time {
		if s := str(x); s != "" {
			tm, err := time.Parse(time.RFC3339Nano, s)
			if err != nil {
				t.Fatal(err)
			}
			return tm
		}
		return time.Time{}
	}
	actor, _ := v["actor"].(map[string]any)
	ev := genactivity.Event{
		Name: genactivity.Name(str(v["event"])), OccurredAt: at(v["occurred_at"]), ReceivedAt: at(v["received_at"]),
		Actor:    genactivity.Actor{Kind: genactivity.ActorKind(str(actor["kind"])), ID: str(actor["id"]), IsAdmin: actor["is_admin"] == true},
		ServerID: str(v["server_id"]), UserAgent: str(v["user_agent"]), BatchID: str(v["batch_id"]),
		ReportedByNode: v["reported_by_node"] == true, ClockAdjusted: v["clock_adjusted"] == true,
	}
	if ip := str(v["ip"]); ip != "" {
		ev.IP = netip.MustParseAddr(ip)
	}
	ev.Properties, _ = v["properties"].(map[string]any)
	subjects, _ := v["subjects"].([]any)
	for _, s := range subjects {
		m := s.(map[string]any)
		ev.Subjects = append(ev.Subjects, genactivity.Subject{Type: str(m["type"]), ID: str(m["id"])})
	}
	return ev
}

// AC-19 (webhook part, D38, D53): every valid stored fixture event yields a
// regular global payload byte-identical to its webhook_payload, including
// 20 × 512-byte samples, worst-case escaping and the exact budgets; invalid
// fixtures are refused by the catalog check before any payload exists.
// AC: SPEC-0008 AC-19
func TestRegularPayloadFixtures(t *testing.T) {
	checked := 0
	for _, f := range loadFixtures(t) {
		ev := storedEvent(t, f.StoredEvent)
		if err := genactivity.ValidateEvent(ev); (err == nil) != f.Valid {
			t.Fatalf("%s: valid %v, ValidateEvent %v", f.Name, f.Valid, err)
		}
		if !f.Valid {
			continue
		}
		want := canonical(t, f.WebhookPayload)
		srv := decode(t, f.WebhookPayload)["server"].(map[string]any)
		got, err := webhooks.RegularPayload(ev, &webhooks.ServerInfo{ID: ev.ServerID, Name: srv["name"].(string)})
		if err != nil {
			t.Fatalf("%s: %v", f.Name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s: payload differs\n got %.300s\nwant %.300s", f.Name, got, want)
		}
		// The regular body of Render is the same bytes.
		body, err := webhooks.Render(webhooks.Target{Scope: webhooks.ScopeGlobal, Type: webhooks.TypeRegular}, ev, &webhooks.ServerInfo{ID: ev.ServerID, Name: srv["name"].(string)}, nil)
		if err != nil || !bytes.Equal(body, want) {
			t.Fatalf("%s: Render differs: %v", f.Name, err)
		}
		checked++
	}
	if checked < 4 {
		t.Fatalf("only %d valid fixtures checked", checked)
	}
}

// D4, SPEC-0005 D52: server webhook payloads show the owner marker, a
// membership ID or null, never a usr_ ID; the server is always present.
func TestServerPayloadProjection(t *testing.T) {
	owner, member, admin := ids.New(ids.User), ids.New(ids.User), ids.New(ids.User)
	sub := ids.New(ids.Subuser)
	srv := &webhooks.ServerInfo{ID: ids.New(ids.Server), Name: "Lobby", OwnerID: owner, Members: map[string]string{member: sub}}
	ev := genactivity.Event{
		Name: genactivity.ServerSubuserCreate, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: owner},
		Subjects:   []genactivity.Subject{{Type: "server", ID: srv.ID}, {Type: "user", ID: member}, {Type: "subuser", ID: sub}},
		Properties: map[string]any{"permission_count": int64(3)}, ServerID: srv.ID, OccurredAt: time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC),
	}
	body, err := webhooks.ServerPayload(ev, srv)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"actor":{"id":"owner","kind":"user"},"event":"server:subuser.create","occurred_at":"2026-11-25T12:00:00Z","properties":{"permission_count":3},` +
		`"server":{"id":"` + srv.ID + `","name":"Lobby"},"subjects":[{"id":"` + srv.ID + `","type":"server"},{"id":"` + sub + `","type":"user"},{"id":"` + sub + `","type":"subuser"}]}`
	if string(body) != want {
		t.Fatalf("\n got %s\nwant %s", body, want)
	}
	ev.Actor.ID = admin
	ev.Subjects[1].ID = admin
	body, err = webhooks.ServerPayload(ev, srv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "usr_") || !strings.Contains(string(body), `"actor":{"id":null,"kind":"user"}`) {
		t.Fatalf("admin not projected to null: %s", body)
	}
}

// D24: the Discord embed is built from the same data; mentions are off.
func TestDiscordPayload(t *testing.T) {
	srv := &webhooks.ServerInfo{ID: ids.New(ids.Server), Name: "@everyone hub", Members: map[string]string{}}
	ev := genactivity.Event{
		Name: genactivity.ServerBackupComplete, Actor: genactivity.Actor{Kind: genactivity.SystemActor},
		Subjects:   []genactivity.Subject{{Type: "server", ID: srv.ID}, {Type: "backup", ID: ids.New(ids.Backup)}},
		Properties: map[string]any{"bytes": int64(1024), "incomplete": false}, ServerID: srv.ID, OccurredAt: time.Unix(1764072000, 0),
	}
	body, err := webhooks.Render(webhooks.Target{Scope: webhooks.ScopeServer, Type: webhooks.TypeDiscord}, ev, srv, nil)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		AllowedMentions struct {
			Parse []string `json:"parse"`
		} `json:"allowed_mentions"`
		Embeds []struct {
			Title  string `json:"title"`
			Fields []struct {
				Name, Value string
			} `json:"fields"`
		} `json:"embeds"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.AllowedMentions.Parse == nil || len(doc.AllowedMentions.Parse) != 0 || len(doc.Embeds) != 1 || doc.Embeds[0].Title != "server:backup.complete" {
		t.Fatalf("%s", body)
	}
	if !strings.Contains(string(body), `"value":"1024"`) || !strings.Contains(string(body), "@everyone hub") {
		t.Fatalf("%s", body)
	}
}
