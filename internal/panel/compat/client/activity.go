package client

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/compat"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
)

// The order and the filter of both lists.
const (
	sortTimestamp = "timestamp"
	filterEvent   = "event"
)

// maxEvents bounds a list like every other one of the API (D21).
const maxEvents = 100_000

// event is an entry of either native list.
type event struct {
	id         int64
	name       string
	actor      string
	batch, ip  *string
	at         time.Time
	properties openapi.ActivityProperties
}

// ListAccountActivity is C10, GET /api/client/account/activity: what happened
// to the account of the key's user. What they did on a server is in the list
// of the server.
func (h *Handler) ListAccountActivity(ctx context.Context, call *core.Call) (core.Reply, error) {
	return h.activityPage(ctx, call, "account", func(ctx context.Context, q activity.PageQuery) ([]event, []bool, int, error) {
		page, err := h.Activity.AccountPage(ctx, call.Subject, q)
		events := make([]event, len(page.Data))
		for i, e := range page.Data {
			events[i] = event{id: e.Id, name: e.Event, actor: string(e.Actor.Kind), batch: e.BatchId, ip: e.Ip, at: e.OccurredAt, properties: e.Properties}
		}
		return events, page.Own, page.Total, err
	})
}

// ListServerActivity is C21, GET /api/client/servers/{server}/activity.
func (h *Handler) ListServerActivity(ctx context.Context, call *core.Call) (core.Reply, error) {
	return h.activityPage(ctx, call, "server", func(ctx context.Context, q activity.PageQuery) ([]event, []bool, int, error) {
		page, err := h.Activity.ServerPage(ctx, call.Subject, call.Server.ID, q)
		events := make([]event, len(page.Data))
		for i, e := range page.Data {
			events[i] = event{id: e.Id, name: e.Event, actor: string(e.Actor.Kind), batch: e.BatchId, ip: e.Ip, at: e.OccurredAt, properties: e.Properties}
		}
		return events, page.Own, page.Total, err
	})
}

// activityPage answers a page of a native list, the oldest event first unless
// the request sorts it. read returns the events of the page, which of them the
// user of the key performed, and how many the whole list has.
func (h *Handler) activityPage(ctx context.Context, call *core.Call, scope string, read func(context.Context, activity.PageQuery) ([]event, []bool, int, error)) (core.Reply, error) {
	q := activity.PageQuery{Events: eventsOf(scope, call.Query.Filters[filterEvent]), OldestFirst: true,
		Skip: (call.Query.Page - 1) * call.Query.PerPage, Limit: call.Query.PerPage, MaxTotal: maxEvents}
	if len(call.Query.Sort) > 0 {
		q.OldestFirst = !call.Query.Sort[0].Desc
	}
	var events []event
	var own []bool
	// The database sorts and pages this list; Walk and Paginate see only how
	// long it is, for the limits and the description of the page.
	list, err := core.Walk(ctx, func(ctx context.Context, _ string) (list []struct{}, _ string, err error) {
		total := 0
		events, own, total, err = read(ctx, q)
		return make([]struct{}, total), "", err
	})
	if err != nil {
		return core.Reply{}, err
	}
	_, meta, err := core.Paginate(ctx, call, list, func(struct{}) int64 { return 0 },
		map[string]func(a, b struct{}) int{sortTimestamp: func(_, _ struct{}) int { return 0 }})
	if err != nil {
		return core.Reply{}, err
	}
	// Every event of the user has the same actor.
	self := sync.OnceValues(func() (compat.ClientUserItem, error) { return h.keyUser(ctx, call) })
	out := compat.ActivityLogPage{Data: make([]compat.ActivityLogItem, 0, len(events)), Meta: meta}
	for i, e := range events {
		item, err := activityItem(e)
		if err != nil {
			return core.Reply{}, err
		}
		actor, err := core.RelateIf(ctx, call.Query.Include, "actor", own[i], func(context.Context, core.Includes) (compat.ClientUserItem, error) {
			return self()
		})
		if err != nil {
			return core.Reply{}, err
		}
		if actor != nil {
			item.Relationships = &compat.ActivityLogRelationships{Actor: actor}
		}
		out.Data = append(out.Data, compat.ActivityLogItem{Attributes: item})
	}
	return core.Reply{Body: out}, nil
}

// eventsOf are the native events of a list whose name for the clients
// contains one of the texts, or all of them without a text.
func eventsOf(scope string, texts []string) []genactivity.Name {
	var out []genactivity.Name
	for _, name := range genactivity.All() {
		d, ok := genactivity.Describe(name)
		if ok && d.Scope == scope && (len(texts) == 0 || containsAny(compat.UpstreamActivity(name), texts)) {
			out = append(out, name)
		}
	}
	return out
}

// activityItem is an event as the clients show it: the name as upstream, the
// properties as Halvo records them.
func activityItem(e event) (compat.ActivityLog, error) {
	raw, err := json.Marshal(e.properties)
	properties := map[string]any{}
	if err == nil {
		err = json.Unmarshal(raw, &properties)
	}
	if err != nil {
		return compat.ActivityLog{}, fmt.Errorf("compat: properties of an event: %w", err)
	}
	return compat.ActivityLog{
		ID: identity.ActivityID(strconv.FormatInt(e.id, 10)), Batch: e.batch, Event: compat.UpstreamActivity(genactivity.Name(e.name)),
		IsAPI: e.actor == string(genactivity.APIKeyActor), IP: e.ip, Properties: properties,
		// The clients then show that the properties say more than the name.
		HasAdditionalMetadata: len(properties) > 0, Timestamp: e.at,
	}, nil
}
