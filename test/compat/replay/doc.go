// Package replay sends the requests of the recordings (test/compat/testdata)
// to a whole Halvo panel and compares the answers with those of the original
// panels (SPEC-0016 § Test strategy, TASK-0532). The recorder of
// test/compat/record makes the requests, in the order in which it recorded
// them: every case has the state behind it that the original panel had.
//
// What the recorder does to an original panel behind its API is done to Halvo
// natively (seed_test.go), and the node of the servers is one of this package
// (node_test.go). An answer may differ from the recording only where
// differences_test.go says so and why.
package replay
