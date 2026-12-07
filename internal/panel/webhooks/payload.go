package webhooks

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/shared/units"
)

// OwnerMarker is the D4 projection of the server's owner (as in server
// activity).
const OwnerMarker = "owner"

// ServerInfo is the event's server as payloads show it. Members maps the
// global user IDs of the server's subusers to their membership IDs (D4,
// SPEC-0005 D52); it is used only by server webhook payloads.
type ServerInfo struct {
	ID      string
	Name    string
	OwnerID string
	Members map[string]string
}

func stamp(t time.Time) string { return t.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano) }

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func properties(ev genactivity.Event) map[string]any {
	if ev.Properties == nil {
		return map[string]any{}
	}
	return ev.Properties
}

// globalDocument is WebhookPayload (D24): global IDs, the server or null.
func globalDocument(ev genactivity.Event, server *ServerInfo) map[string]any {
	subjects := make([]any, 0, len(ev.Subjects))
	for _, s := range ev.Subjects {
		subjects = append(subjects, map[string]any{"type": s.Type, "id": s.ID})
	}
	var srv any
	if server != nil && ev.ServerID != "" {
		srv = map[string]any{"id": server.ID, "name": server.Name}
	}
	return map[string]any{
		"event": string(ev.Name), "occurred_at": stamp(ev.OccurredAt),
		"actor":    map[string]any{"kind": string(ev.Actor.Kind), "id": nullable(ev.Actor.ID)},
		"subjects": subjects, "properties": properties(ev), "server": srv,
	}
}

// serverDocument is ServerWebhookPayload: the D4 projection of user
// identities (owner marker, membership ID or null; never a usr_ ID) and
// always the webhook's server.
func serverDocument(ev genactivity.Event, server *ServerInfo) map[string]any {
	identity := func(userID string) any {
		switch {
		case userID == "":
			return nil
		case userID == server.OwnerID:
			return OwnerMarker
		case server.Members[userID] != "":
			return server.Members[userID]
		}
		return nil
	}
	actor := map[string]any{"kind": string(ev.Actor.Kind), "id": nullable(ev.Actor.ID)}
	if ev.Actor.Kind == genactivity.UserActor {
		actor["id"] = identity(ev.Actor.ID)
	}
	subjects := make([]any, 0, len(ev.Subjects))
	for _, s := range ev.Subjects {
		var id any = s.ID
		if s.Type == "user" {
			id = identity(s.ID)
		}
		subjects = append(subjects, map[string]any{"type": s.Type, "id": id})
	}
	return map[string]any{
		"event": string(ev.Name), "occurred_at": stamp(ev.OccurredAt), "actor": actor,
		"subjects": subjects, "properties": properties(ev),
		"server": map[string]any{"id": server.ID, "name": server.Name},
	}
}

// RegularPayload is the body of a regular global webhook (WebhookPayload):
// the canonical JSON of D53, so a stored fixture event yields exactly the
// webhook_payload of contracts/activity-fixtures.yaml (AC-19).
func RegularPayload(ev genactivity.Event, server *ServerInfo) ([]byte, error) {
	return genactivity.CanonicalJSON(globalDocument(ev, server))
}

// ServerPayload is the body of a regular server webhook
// (ServerWebhookPayload).
func ServerPayload(ev genactivity.Event, server *ServerInfo) ([]byte, error) {
	if server == nil {
		return nil, fmt.Errorf("webhooks: server webhook payload without a server")
	}
	return genactivity.CanonicalJSON(serverDocument(ev, server))
}

// templateValues are the D24 placeholder values of a document.
func templateValues(doc map[string]any) Values {
	v := Values{"event": doc["event"], "occurred_at": doc["occurred_at"]}
	if a, ok := doc["actor"].(map[string]any); ok {
		v["actor.kind"], v["actor.id"] = a["kind"], a["id"]
	}
	if s, ok := doc["server"].(map[string]any); ok {
		v["server.id"], v["server.name"] = s["id"], s["name"]
	}
	if p, ok := doc["properties"].(map[string]any); ok {
		for k, val := range p {
			v["properties."+k] = val
		}
	}
	return v
}

// Discord limits (embed field count, name and value lengths, total).
const (
	discordFields     = 25
	discordFieldValue = 1024
	discordTitle      = 256
	discordTotal      = 5500
)

func cut(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max-1]) + "…"
}

// discordDocument is the D24 embed built from the same document: the event
// name, its catalog description, the time and one field per server, actor
// and property. Mentions are disabled, so no value can ping anyone.
func discordDocument(name genactivity.Name, doc map[string]any) map[string]any {
	d, _ := genactivity.Describe(name)
	description := d.DescriptionEN
	if name == genactivity.HalvoWebhookTest {
		description = "Halvo test delivery."
	}
	fields := []any{}
	total := 0
	add := func(k, v string, inline bool) {
		if len(fields) >= discordFields {
			return
		}
		if v == "" {
			v = "–"
		}
		k, v = cut(k, discordTitle), cut(v, discordFieldValue)
		if total+utf8.RuneCountInString(k)+utf8.RuneCountInString(v) > discordTotal {
			return
		}
		total += utf8.RuneCountInString(k) + utf8.RuneCountInString(v)
		fields = append(fields, map[string]any{"name": k, "value": v, "inline": inline})
	}
	if s, ok := doc["server"].(map[string]any); ok {
		add("Server", text(s["name"])+" ("+text(s["id"])+")", true)
	}
	if a, ok := doc["actor"].(map[string]any); ok {
		add("Actor", strings.TrimSpace(text(a["kind"])+" "+text(a["id"])), true)
	}
	if p, ok := doc["properties"].(map[string]any); ok {
		keys := make([]string, 0, len(p))
		for k := range p {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := p[k]
			if list, ok := v.([]string); ok {
				add(k, strings.Join(list, "\n"), false)
				continue
			}
			if list, ok := v.([]any); ok {
				parts := make([]string, 0, len(list))
				for _, item := range list {
					parts = append(parts, text(item))
				}
				add(k, strings.Join(parts, "\n"), false)
				continue
			}
			add(k, text(v), true)
		}
	}
	return map[string]any{
		"username":         "Halvo",
		"allowed_mentions": map[string]any{"parse": []any{}},
		"embeds": []any{map[string]any{
			"title": cut(string(name), discordTitle), "description": description,
			"timestamp": doc["occurred_at"], "fields": fields,
		}},
	}
}

// Target is what a payload is rendered for: one webhook's scope, type and
// template.
type Target struct {
	Scope    string
	Type     string
	Template *Template
}

// Render builds the body of one delivery at event time (D23, D24): the
// regular payload (WebhookPayload or ServerWebhookPayload), the Discord
// embed or the rendered template. A template that cannot render is
// ErrTemplate (the delivery fails webhook_template_invalid).
func Render(t Target, ev genactivity.Event, server *ServerInfo, now func() time.Time) ([]byte, error) {
	var doc map[string]any
	if t.Scope == ScopeServer {
		if server == nil {
			return nil, fmt.Errorf("webhooks: server webhook payload without a server")
		}
		doc = serverDocument(ev, server)
	} else {
		doc = globalDocument(ev, server)
	}
	var body []byte
	var err error
	switch {
	case t.Template != nil:
		body, err = t.Template.Render(templateValues(doc), now)
	case t.Type == TypeDiscord:
		body, err = genactivity.CanonicalJSON(discordDocument(ev.Name, doc))
	default:
		body, err = genactivity.CanonicalJSON(doc)
	}
	if err != nil {
		return nil, err
	}
	if len(body) > MaxPayloadBytes {
		return nil, fmt.Errorf("%w: payload exceeds %s", ErrTemplate, units.Bound(MaxPayloadBytes))
	}
	return body, nil
}
