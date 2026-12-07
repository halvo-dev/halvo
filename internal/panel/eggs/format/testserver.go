package format

// The migrated M1 test egg (SPEC-0001 § Test egg, SPEC-0002 D18, AC-20):
// servers created with egg: halvo-test-server use an egg row with exactly
// this definition. The migration 00006 inserts the same canonical JSON.
const (
	TestServerEggName = "Halvo test server"
	testServerImage   = "halvo/test-server:m1"
)

// TestServer returns the definition of the migrated test-server egg.
func TestServer() Definition {
	cmd := "stop"
	return Definition{
		Format:      FormatV1,
		Name:        TestServerEggName,
		Author:      "Halvo",
		Description: "The built-in M1 test server (SPEC-0001 § Test egg), migrated to an egg row.",
		Tags:        []string{},
		Features:    []string{},
		Images:      []Image{{Label: "Test server", Ref: testServerImage}},
		Startup:     []StartupCommand{{Label: "Default", Argv: []string{"/halvo-test-server"}}},
		DefaultPort: 25565,
		Stop:        Stop{Kind: "command", Command: &cmd},
		// SPEC-0001 § Test egg: 30 s each.
		StopTimeoutSeconds:    30,
		StartupTimeoutSeconds: 30,
		Started:               Started{Substrings: []string{"Halvo test server ready"}, Regexes: []string{}},
		ConfigFiles:           []ConfigFile{},
		Install:               nil,
		Variables: []Variable{{
			EnvName: "HALVO_TEST_GREETING", Name: "Greeting", Description: "The greeting the test server prints.",
			Default: "Halvo test server", UserAccess: "read",
			Rules: Rules{Type: "string", Required: true, Patterns: []string{}, Values: []string{}},
		}},
		FileDenylist: []string{},
	}
}
