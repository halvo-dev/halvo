//go:build race

package importer_test

// raceFactor scales wall-clock budgets of TestAttackFastRejection: the race
// detector slows parsing several times; without it the budget is exact.
const raceFactor = 10
