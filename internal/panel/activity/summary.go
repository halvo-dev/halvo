package activity

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity/store"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Summary counts recent activity in one indexed statement. Membership,
// permission revocation and server state are read in the query's snapshot.
func (rd *Reader) Summary(ctx context.Context, sub authz.Subject, since, now time.Time) (openapi.ActivitySummary, error) {
	if !sub.Authenticated() {
		return openapi.ActivitySummary{}, problem.New(apierrors.Unauthorized, "")
	}
	if since.After(now) {
		return openapi.ActivitySummary{}, problem.Validation(problem.Field("/since", apierrors.ValidationFailed))
	}
	since, now = since.UTC(), now.UTC()
	if oldest := now.Add(-31 * 24 * time.Hour); since.Before(oldest) {
		since = oldest
	}
	out := openapi.ActivitySummary{Since: since, Until: now, Events: []openapi.ActivitySummaryEvent{}}
	// This owner-shaped resource checks only the account key's scope through
	// the canonical authorizer (no database lookup for an owner). It grants no
	// actual server: the SQL below intersects with real membership and grants.
	err := rd.Authz.Check(ctx, sub, permissions.ServerActivityRead, authz.Server("summary", sub.UserID))
	if errors.Is(err, authz.ErrDenied) {
		return out, nil
	}
	if err != nil {
		return openapi.ActivitySummary{}, err
	}
	showAdmin := false
	if rd.Setting != nil {
		showAdmin, err = rd.Setting(ctx, gensettings.ActivityShowAdminOnServers)
		if err != nil {
			return openapi.ActivitySummary{}, err
		}
	}
	list, err := store.New(rd.Pool).ListSummaryEvents(ctx, store.ListSummaryEventsParams{
		UserID: sub.UserID, ActivityPermission: string(permissions.ServerActivityRead), Since: since, Until: now,
		RootAdmin: sub.RootAdmin, ShowAdmin: showAdmin,
	})
	if err != nil {
		return openapi.ActivitySummary{}, fmt.Errorf("activity: summary: %w", err)
	}
	if len(list) > 10000 {
		out.Truncated = true
		list = list[:10000]
	}
	type counts struct {
		total   int64
		servers map[string]openapi.ActivitySummaryServer
	}
	byEvent := map[string]*counts{}
	for _, row := range list {
		c := byEvent[row.Event]
		if c == nil {
			c = &counts{servers: map[string]openapi.ActivitySummaryServer{}}
			byEvent[row.Event] = c
		}
		c.total++
		s := c.servers[row.ServerID]
		s.ServerId, s.Name, s.Count = row.ServerID, row.Name, s.Count+1
		c.servers[row.ServerID] = s
	}
	for event, c := range byEvent {
		ev := openapi.ActivitySummaryEvent{Event: event, Count: c.total, Servers: make([]openapi.ActivitySummaryServer, 0, len(c.servers))}
		for _, s := range c.servers {
			ev.Servers = append(ev.Servers, s)
		}
		slices.SortFunc(ev.Servers, func(a, b openapi.ActivitySummaryServer) int {
			if a.Count != b.Count {
				if a.Count > b.Count {
					return -1
				}
				return 1
			}
			return strings.Compare(a.ServerId, b.ServerId)
		})
		if len(ev.Servers) > 3 {
			ev.Servers = ev.Servers[:3]
		}
		out.Events = append(out.Events, ev)
	}
	slices.SortFunc(out.Events, func(a, b openapi.ActivitySummaryEvent) int {
		if a.Count != b.Count {
			if a.Count > b.Count {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Event, b.Event)
	})
	if len(out.Events) > 64 {
		out.Events = out.Events[:64]
	}
	return out, nil
}
