//go:build !halvo_dbhost

package databases

import "testing"

// The default fuzz run is pure. The mandatory halvo_dbhost invocation runs
// every accepted token through the actual MySQL/MariaDB SQL parsers as well.
func fuzzSQLOracle(*testing.F) func(*testing.T, string) { return nil }
