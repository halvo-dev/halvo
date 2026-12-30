package jsonbody

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/slots"
)

// The bodies over slots.FreeBody that are in memory at the same time, in bytes
// (S-07, S-09). They count by size, because an egg import has up to 4 MiB and
// nearly all others 64 KiB: a user sends one such import and more beside it, or
// more than a hundred of the others.
const (
	PerUser = 8 << 20
	OfPanel = 64 << 20
	// Wait is how long a body waits for its bytes before it is rate_limited, and
	// Queue how many of one user wait. One more is rate_limited at once.
	Wait  = 5 * time.Second
	Queue = 8
)

// Places are those of all JSON bodies of the panel.
type Places struct{ budget *slots.Budget }

// NewPlaces returns places that are all free.
func NewPlaces() *Places {
	return &Places{budget: slots.NewBudget(PerUser, OfPanel, Wait, Queue)}
}

type placeKey struct{}

// place is the one of the body of a request.
type place struct {
	places *Places
	name   string
	limit  int64
	body   *slots.Body // nil until Read
}

// For lets Read take a place for the body of r when it needs one. name is the
// user, and limit the most that the route reads. The caller calls done when the
// request ends: what was decoded is in memory until then.
func (p *Places) For(r *http.Request, name string, limit int64) (_ *http.Request, done func()) {
	own := &place{places: p, name: name, limit: limit}
	return r.WithContext(context.WithValue(r.Context(), placeKey{}, own)), func() {
		if own.body != nil {
			own.body.Close()
		}
	}
}

// bodyOf is the body of r that takes a place. Its size is the one that the
// client tells, more of it is never read.
func bodyOf(r *http.Request) io.Reader {
	own, ok := r.Context().Value(placeKey{}).(*place)
	if !ok {
		return r.Body // a route whose limit is no more than slots.FreeBody
	}
	size := own.limit
	if r.ContentLength >= 0 {
		size = min(size, r.ContentLength)
	}
	own.body = own.places.budget.Body(r.Context(), own.name, size, r.Body)
	return own.body
}
