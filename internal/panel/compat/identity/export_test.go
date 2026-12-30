package identity

// SetDraw replaces the source of the short identifiers.
func (s *Service) SetDraw(fn func(Kind) string) { s.draw = fn }

// Batch is how many entities get their numbers in one statement.
const Batch = batch

// LinkOf is linkOf.
func LinkOf(path string) (kind Kind, page, reference string) { return linkOf(path) }
