package slots

import (
	"context"
	"io"
	"time"
)

// Places bounds the large bodies or answers that are in memory at the same
// time (S-07): those of one user, and those of all users. Who is slow keeps a
// place until the deadline of the request, but one user never has more than a
// small part of them (S-09).
type Places struct{ users, panel *Slots }

// NewPlaces returns ofPanel places of which one user has at most perUser. A
// call waits up to wait for the one of the user, and again for one of the
// panel.
func NewPlaces(perUser, ofPanel int, wait time.Duration) *Places {
	return &Places{users: New(perUser, wait), panel: New(ofPanel, wait)}
}

// WithQueue lets at most n calls of one user wait for a place; the next one is
// told at once to come back. For bodies: over HTTP/2 the server takes a part of
// one before anybody reads it, also while its request waits.
func (p *Places) WithQueue(n int) *Places {
	p.users.queue = n
	return p
}

// Take waits for a place of a user. First the one of the user: who waits for
// it takes none of the others.
func (p *Places) Take(ctx context.Context, userID string) (leave func(), err error) {
	leaveUser, err := p.users.Take(ctx, userID)
	if err != nil {
		return nil, err
	}
	leavePanel, err := p.panel.Take(ctx, "")
	if err != nil {
		leaveUser()
		return nil, err
	}
	return func() { leavePanel(); leaveUser() }, nil
}

// Try is Take for a place that is free now.
func (p *Places) Try(userID string) (leave func(), ok bool) {
	leaveUser, ok := p.users.Try(userID)
	if !ok {
		return nil, false
	}
	leavePanel, ok := p.panel.Try("")
	if !ok {
		leaveUser()
		return nil, false
	}
	return func() { leavePanel(); leaveUser() }, true
}

// FreeBody is what every request may send without a place, about as much as
// its connection takes anyway.
const FreeBody = 16 << 10

// Body is the body of a request that may be answered. It takes a place when
// somebody reads more than FreeBody of it, and has it until Close: what was
// read is in memory as long as the request runs. A handler that reads it has
// checked the permissions before.
type Body struct {
	from io.Reader
	take func() (leave func(), err error)

	free  int // what is left of FreeBody
	leave func()
	err   error // there was no place
}

// Body returns from as the body that a user sends.
func (p *Places) Body(ctx context.Context, userID string, from io.Reader) *Body {
	return &Body{from: from, take: func() (func(), error) { return p.Take(ctx, userID) }, free: FreeBody}
}

// Read reads the body and waits for a place when it needs one. Without one it
// returns the error of Take, also later.
func (b *Body) Read(p []byte) (int, error) {
	if b.leave == nil && b.free == 0 && b.err == nil {
		b.leave, b.err = b.take()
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

// Close gives the place back.
func (b *Body) Close() {
	if b.leave != nil {
		b.leave()
	}
}
