//go:build halvo_dbhost

package databases

import "testing"

// FixtureEngineForTest shares the same digest-pinned fixtures with external
// host-service tests, which may import paneltest without a package cycle.
func FixtureEngineForTest(t *testing.T, name string) (*Client, HostInput, Credential) {
	t.Helper()
	image := ""
	switch name {
	case "mysql-current":
		image = mysqlCurrent
	case "mysql-legacy":
		image = mysqlLegacy
	case "mariadb":
		image = mariaCurrent
	default:
		t.Fatal("unknown fixture engine")
	}
	return fixtureEngine(t, image, true)
}
