package activity

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity/store"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The compatible client API has numbered pages with a total and shows the
// oldest event first (SPEC-0016 D21). Visibility and projection are those of
// Server and Account.

// PageQuery asks for a page of a list by its number.
type PageQuery struct {
	// Events are the events to list; without one the list is empty.
	Events []genactivity.Name
	// OldestFirst turns the order of the list around.
	OldestFirst bool
	// Skip events of the list are before the page of Limit events.
	Skip, Limit int
	// MaxTotal bounds the work: a list with more events has no page, only a
	// total above MaxTotal.
	MaxTotal int
}

// Page is a page of a list and the number of events in the whole list.
type Page[E any] struct {
	Data []E
	// Own tells of each event whether the subject performed it, as the user
	// or with one of their API keys.
	Own   []bool
	Total int
}

// newestFirst is where the page is in the list that the queries read, whose
// newest event is the first. A page beyond the end has no events.
func (q PageQuery) newestFirst(total int) (skip, limit int) {
	limit = max(min(q.Limit, total-q.Skip), 0)
	if q.OldestFirst {
		return max(total-q.Skip-limit, 0), limit
	}
	return q.Skip, limit
}

func (q PageQuery) names() []string {
	out := make([]string, len(q.Events))
	for i, e := range q.Events {
		out[i] = string(e)
	}
	return out
}

// readPage counts the events and reads the page from the same snapshot, so that
// an event that arrives in between moves neither.
func (rd *Reader) readPage(ctx context.Context, q PageQuery, count func(q *store.Queries, upTo int64) (int64, error), list func(q *store.Queries, skip, limit int64) ([]row, error)) (rows []row, total int, err error) {
	if q.Skip < 0 || q.Limit < 1 || q.MaxTotal < 1 {
		return nil, 0, errors.New("activity: page out of range")
	}
	err = db.InReadSnapshot(ctx, rd.Pool, func(tx pgx.Tx) error {
		st := store.New(tx)
		n, err := count(st, int64(q.MaxTotal)+1)
		if err != nil {
			return fmt.Errorf("activity: count events: %w", err)
		}
		total = int(n)
		skip, limit := q.newestFirst(total)
		if limit == 0 || total > q.MaxTotal {
			return nil
		}
		if rows, err = list(st, int64(skip), int64(limit)); err != nil {
			return fmt.Errorf("activity: page of events: %w", err)
		}
		return nil
	})
	if q.OldestFirst {
		slices.Reverse(rows)
	}
	return rows, total, err
}

// own tells of each row whether sub performed it.
func (rd *Reader) own(ctx context.Context, sub authz.Subject, rows []row) ([]bool, error) {
	var keyIDs []string
	for _, r := range rows {
		if r.ActorKind == string(genactivity.APIKeyActor) && r.ActorID != nil && !slices.Contains(keyIDs, *r.ActorID) {
			keyIDs = append(keyIDs, *r.ActorID)
		}
	}
	var mine []string
	if len(keyIDs) > 0 {
		var err error
		if mine, err = store.New(rd.Pool).OwnKeys(ctx, store.OwnKeysParams{UserID: sub.UserID, Ids: keyIDs}); err != nil {
			return nil, fmt.Errorf("activity: own keys: %w", err)
		}
	}
	out := make([]bool, len(rows))
	for i, r := range rows {
		out[i] = performedBy(r, sub) || (r.ActorKind == string(genactivity.APIKeyActor) && r.ActorID != nil && slices.Contains(mine, *r.ActorID))
	}
	return out, nil
}

// ServerPage is Server by page number.
func (rd *Reader) ServerPage(ctx context.Context, sub authz.Subject, serverID string, in PageQuery) (Page[openapi.ServerActivityEvent], error) {
	none := Page[openapi.ServerActivityEvent]{}
	q := store.New(rd.Pool)
	owner, err := rd.checkServer(ctx, q, sub, serverID)
	if err != nil {
		return none, err
	}
	showAdmin, err := rd.showsAdmins(ctx)
	if err != nil {
		return none, err
	}
	rows, total, err := rd.readPage(ctx, in, func(q *store.Queries, upTo int64) (int64, error) {
		return q.CountServerEvents(ctx, store.CountServerEventsParams{ServerID: serverID, ShowAdmin: showAdmin, Events: in.names(), Max: upTo})
	}, func(q *store.Queries, skip, limit int64) ([]row, error) {
		list, err := q.PageServerEvents(ctx, store.PageServerEventsParams{ServerID: serverID, ShowAdmin: showAdmin, Events: in.names(), Skip: skip, Max: limit})
		rows := make([]row, len(list))
		for i, r := range list {
			rows[i] = row(r)
		}
		return rows, err
	})
	if err != nil {
		return none, err
	}
	data, err := rd.serverEvents(ctx, q, sub, serverID, owner, rows)
	if err != nil {
		return none, err
	}
	own, err := rd.own(ctx, sub, rows)
	return Page[openapi.ServerActivityEvent]{Data: data, Own: own, Total: total}, err
}

// AccountPage is Account by page number.
func (rd *Reader) AccountPage(ctx context.Context, sub authz.Subject, in PageQuery) (Page[openapi.ActivityEvent], error) {
	none := Page[openapi.ActivityEvent]{}
	if !sub.Authenticated() {
		return none, problem.New(apierrors.Unauthorized, "")
	}
	includeAdmin := rd.Authz.Has(ctx, sub, permissions.AdminAuditRead, authz.Admin())
	rows, total, err := rd.readPage(ctx, in, func(q *store.Queries, upTo int64) (int64, error) {
		return q.CountAccountEvents(ctx, store.CountAccountEventsParams{UserID: sub.UserID, IncludeAdmin: includeAdmin, Events: in.names(), Max: upTo})
	}, func(q *store.Queries, skip, limit int64) ([]row, error) {
		list, err := q.PageAccountEvents(ctx, store.PageAccountEventsParams{UserID: sub.UserID, IncludeAdmin: includeAdmin, Events: in.names(), Skip: skip, Max: limit})
		rows := make([]row, len(list))
		for i, r := range list {
			rows[i] = row(r)
		}
		return rows, err
	})
	if err != nil {
		return none, err
	}
	data, err := rd.globalEvents(ctx, sub, store.New(rd.Pool), rows, rd.accountIPs(ctx, sub))
	if err != nil {
		return none, err
	}
	own, err := rd.own(ctx, sub, rows)
	return Page[openapi.ActivityEvent]{Data: data, Own: own, Total: total}, err
}
