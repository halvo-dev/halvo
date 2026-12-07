package health

// InflightWaiters is the number of callers that joined the running refresh
// (0 without one).
func InflightWaiters(s *Service) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight == nil {
		return 0
	}
	return s.inflight.waiters
}
