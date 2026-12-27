// Package daemonsettingstest has the test vectors for the bounds of the daemon
// settings. The panel and the daemon run the same ones against their own
// entry points (SPEC-0017 D9.3).
package daemonsettingstest

import (
	_ "embed"
	"encoding/json"
	"testing"
)

//go:embed vectors.json
var vectors []byte

// Vector is one set of values and the fields that must be refused.
type Vector struct {
	Name string `json:"name"`
	// Settings has the JSON form of the API and of daemonsettings.Settings.
	Settings json.RawMessage `json:"settings"`
	// Invalid are the refused fields in the order of daemonsettings.Fields.
	Invalid []string `json:"invalid"`
}

// Vectors returns the vectors.
func Vectors(t testing.TB) []Vector {
	t.Helper()
	var v []Vector
	if err := json.Unmarshal(vectors, &v); err != nil {
		t.Fatal(err)
	}
	return v
}
