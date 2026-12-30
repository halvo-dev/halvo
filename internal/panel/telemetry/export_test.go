package telemetry

import "context"

// ErrOff is what Still returns when a payload must not go out any more.
var ErrOff = errOff

// Claim takes the payload of the day without settling the state before, as
// when the consent goes away in between. It reports whether there is one.
func (s *Service) Claim(ctx context.Context) (bool, error) {
	next, err := s.claim(ctx)
	return next != nil, err
}

// Still is the last look before a payload goes out.
func (s *Service) Still(ctx context.Context, id string) error { return s.still(ctx, id) }
