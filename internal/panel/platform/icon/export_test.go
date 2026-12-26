package icon

import "time"

// SetTimeout replaces the time limit of a fetch.
func (s *Service) SetTimeout(d time.Duration) { s.timeout = d }
