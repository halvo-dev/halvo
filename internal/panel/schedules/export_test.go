package schedules

import "github.com/riverqueue/river"

// RunWorkerForTest exposes the actual worker to the external integration suite.
func RunWorkerForTest(s *Service) river.Worker[RunArgs] { return &runWorker{service: s} }
