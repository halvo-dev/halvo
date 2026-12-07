//go:build !race

package importer_test

// raceFactor scales wall-clock budgets of TestAttackFastRejection (1 without
// the race detector: the 100 ms bound of AC-09 holds exactly).
const raceFactor = 1
