package core

import (
	"context"
	"io"

	"github.com/halvo/halvo/internal/panel/compat/slots"
)

// The large bodies that the panel holds at the same time (S-07). A key may
// send hundreds of requests in a minute, and each of them can take its time.
const (
	// freeBody is what every request may send without a place, about as much as
	// its connection takes anyway.
	freeBody = 16 << 10
	// bodiesPerUser are the places of one user with all keys, and bodiesOfPanel
	// those of all users. Who sends slowly keeps a place until the deadline of
	// the request, but one user never has more than an eighth of them (S-09).
	bodiesPerUser = 4
	bodiesOfPanel = 32
)

// bodies are the places for large bodies.
type bodies struct{ users, panel *slots.Slots }

func newBodies() *bodies {
	return &bodies{users: slots.New(bodiesPerUser, placeWait), panel: slots.New(bodiesOfPanel, placeWait)}
}

// take waits for a place of a user. First the one of the user: who waits for
// it takes none of the others.
func (b *bodies) take(ctx context.Context, userID string) (leave func(), err error) {
	leaveUser, err := b.users.Take(ctx, userID)
	if err != nil {
		return nil, err
	}
	leavePanel, err := b.panel.Take(ctx, "")
	if err != nil {
		leaveUser()
		return nil, err
	}
	return func() { leavePanel(); leaveUser() }, nil
}

// body is the body of a request that may be answered. It takes a place when
// somebody reads more than freeBody of it, and has it until close: what was
// read is in memory as long as the request runs. A handler that reads it has
// checked the permissions before.
type body struct {
	ctx    context.Context //nolint:containedctx // of the one request that sends the body
	from   io.Reader
	places *bodies
	userID string

	free  int // what is left of freeBody
	leave func()
	err   error // there was no place
}

func (b *bodies) body(ctx context.Context, userID string, from io.Reader) *body {
	return &body{ctx: ctx, from: from, places: b, userID: userID, free: freeBody}
}

func (b *body) Read(p []byte) (int, error) {
	if b.leave == nil && b.free == 0 && b.err == nil {
		b.leave, b.err = b.places.take(b.ctx, b.userID)
	}
	if b.err != nil {
		return 0, b.err
	}
	if b.leave != nil {
		return b.from.Read(p)
	}
	n, err := b.from.Read(p[:min(len(p), b.free)])
	b.free -= n
	return n, err
}

// close gives the place back.
func (b *body) close() {
	if b.leave != nil {
		b.leave()
	}
}
