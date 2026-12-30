// Package upload reads the pictures and fonts that users send into memory.
// Every module that takes one shares the same places, so that slow uploads hold
// little memory, however many there are (S-07, S-09).
package upload

import (
	"errors"
	"io"
	"net/http"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/slots"
)

const (
	// PerUser and OfPanel are the uploads over slots.FreeBody that are in
	// memory at the same time. An upload keeps its place until its request
	// ends, or its deadline is over.
	PerUser = 2
	OfPanel = 16
	// Wait is how long an upload waits for a place before it is rate_limited,
	// and Queue how many of one user wait. One more is rate_limited at once.
	Wait  = 5 * time.Second
	Queue = 2
)

// Reader reads uploads. The panel has one; the zero value is not usable.
type Reader struct{ places *slots.Places }

// NewReader returns a reader with all its places free.
func NewReader() *Reader {
	return &Reader{places: slots.NewPlaces(PerUser, OfPanel, Wait).WithQueue(Queue)}
}

// Read reads the body of r that userID sends, up to limit bytes; more is
// tooLarge. The caller has checked the permission before, and calls done when
// it needs the body no longer. done is never nil.
func (u *Reader) Read(r *http.Request, userID string, limit int64, tooLarge error) (b []byte, done func(), err error) {
	body := u.places.Body(r.Context(), userID, r.Body)
	b, err = io.ReadAll(io.LimitReader(body, limit+1))
	if err == nil && int64(len(b)) <= limit {
		return b, body.Close, nil
	}
	body.Close()
	_, over := errors.AsType[*http.MaxBytesError](err)
	_, refused := errors.AsType[*problem.Error](err)
	switch {
	case over || err == nil:
		err = tooLarge
	case !refused:
		err = problem.New(apierrors.BadRequest, "The request body could not be read.")
	}
	return nil, func() {}, err
}
