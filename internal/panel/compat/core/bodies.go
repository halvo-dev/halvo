package core

import (
	"context"

	"github.com/halvo/halvo/internal/panel/platform/slots"
)

// The large bodies and answers that the panel holds at the same time (S-07). A
// key may send hundreds of requests in a minute, and each of them can take its
// time.
const (
	// bodiesPerUser are the places of one user with all keys, and bodiesOfPanel
	// those of all users. Who sends slowly keeps a place until the deadline of
	// the request, but one user never has more than an eighth of them (S-09).
	// Only a few more of a user wait for one, and the next one is refused at
	// once: over HTTP/2 the server has a part of a body that waits in memory.
	bodiesPerUser = 4
	bodiesOfPanel = 32
	bodiesInQueue = 2
	// The same for answers with more than early. There are fewer: an answer has
	// up to maxAnswerBytes, and what it is made of is in memory as well. Who
	// reads slowly has a place for a short time only, see paced.
	answersPerUser = 2
	answersOfPanel = 16
)

// place is the one for the answer of a request.
type place struct {
	places *slots.Places
	userID string

	leave   func() // nil without a place
	missing bool   // the answer to a read needs one, and none was free
}

// now takes a place if one is free. After the first refusal there is none
// until wait: the read starts again, and what goes on until then loads nothing
// more, also if a place comes free.
func (p *place) now() bool {
	if p.leave == nil && !p.missing {
		p.leave, _ = p.places.Try(p.userID)
	}
	p.missing = p.leave == nil
	return !p.missing
}

// wait takes a place as soon as one is free.
func (p *place) wait(ctx context.Context) (err error) {
	if p.leave == nil {
		p.leave, err = p.places.Take(ctx, p.userID)
	}
	p.missing = false
	return err
}

func (p *place) close() {
	if p.leave != nil {
		p.leave()
	}
}
