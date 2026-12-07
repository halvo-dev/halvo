package activity

import (
	"context"
	"fmt"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// Origin returns the actor and origin of a change by sub (TASK-0072): sub
// as a user actor (a root admin is marked actor_is_admin, which only the
// server-scope reads interpret, D4) and the request's IP and bounded user
// agent from ctx (authz.WithClient). Without a subject (jobs, node
// reports, the CLI) the actor is the system.
func Origin(ctx context.Context, sub authz.Subject) genactivity.Event {
	c := authz.ClientFrom(ctx)
	ev := genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}, IP: c.IP, UserAgent: UserAgent(c.UserAgent)}
	if sub.Authenticated() {
		ev.Actor = ActorOf(sub, sub.RootAdmin)
	}
	return ev
}

// ActorOf is the actor of a change by sub (SPEC-0009 D18): the user, or for
// a request admitted with an API key the key (actor_kind api_key, its key_
// ID). isAdmin is the caller's actor_is_admin decision, which stays the
// key user's (root flag, membership); the user ID itself remains the
// subject's for every other purpose (updated_by, membership checks).
func ActorOf(sub authz.Subject, isAdmin bool) genactivity.Actor {
	if sub.Key != nil && sub.Key.ID() != "" {
		return genactivity.Actor{Kind: genactivity.APIKeyActor, ID: sub.Key.ID(), IsAdmin: isAdmin}
	}
	return genactivity.Actor{Kind: genactivity.UserActor, ID: sub.UserID, IsAdmin: isAdmin}
}

// ServerOrigin is Origin for a change on serverID owned by ownerID: the
// actor is actor_is_admin only when it is a root admin who is neither the
// owner nor a subuser of the server (D4), so the event stays visible in
// server activity for the server's own members. q is read only (the
// membership row of authz.subusers, the same read as the D4 projection).
func ServerOrigin(ctx context.Context, q db.DBTX, sub authz.Subject, serverID, ownerID string) (genactivity.Event, error) {
	ev := Origin(ctx, sub)
	ev.ServerID = serverID
	if (ev.Actor.Kind != genactivity.UserActor && ev.Actor.Kind != genactivity.APIKeyActor) || !ev.Actor.IsAdmin {
		return ev, nil
	}
	// The membership is the user's: an API key acts as its user.
	if sub.UserID == ownerID {
		ev.Actor.IsAdmin = false
		return ev, nil
	}
	var member bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM authz.subusers WHERE server_id = $1 AND user_id = $2)`, serverID, sub.UserID).Scan(&member); err != nil {
		return ev, fmt.Errorf("activity: membership: %w", err)
	}
	ev.Actor.IsAdmin = !member
	return ev, nil
}

// With returns ev named name with properties and subjects (TASK-0072): a
// small builder for call sites that start from Origin or ServerOrigin.
func With(ev genactivity.Event, name genactivity.Name, props map[string]any, subjects ...genactivity.Subject) genactivity.Event {
	ev.Name, ev.Properties = name, props
	if ev.Properties == nil {
		ev.Properties = map[string]any{}
	}
	ev.Subjects = append(append([]genactivity.Subject(nil), ev.Subjects...), subjects...)
	return ev
}

// Changed returns the names whose flag is set, in the given order, bounded
// to the catalog's 20 items of 64 bytes (changed is list(20, 64), D3): the
// D3 "names of the changed fields, never their values".
func Changed(fields ...ChangedField) []string {
	out := []string{}
	for _, f := range fields {
		if f.Changed && len(out) < 20 && len(f.Name) <= 64 {
			out = append(out, f.Name)
		}
	}
	return out
}

// ChangedField is one field of Changed.
type ChangedField struct {
	Name    string
	Changed bool
}

// Field builds a ChangedField.
func Field(name string, changed bool) ChangedField { return ChangedField{Name: name, Changed: changed} }
