package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestProblemEnumsFollowCatalog(t *testing.T) {
	data, err := os.ReadFile("../../contracts/errors.yaml")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := parseErrors(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	// The panel and (SPEC-0003 D22) the daemon File API contract.
	for _, name := range []string{"panel.yaml", "daemon.yaml"} {
		schema, err := os.ReadFile("../../contracts/openapi/" + name) //nolint:gosec // the two fixed contract names above
		if err != nil {
			t.Fatal(err)
		}
		if err := checkProblemEnums(strings.NewReader(string(schema)), entries); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, change := range []struct{ old, new string }{
			{"enum: [allocation_conflict, allocation_in_use", "enum: [obsolete, allocation_in_use"},
			{"- urn:halvo:problem:bad_request", "- urn:halvo:problem:obsolete"},
			{"enum: [400, 401", "enum: [418, 401"},
			{"enum: [400, 401, 403, 404, 409, 412, 413", "enum: [400, 401, 403, 404, 409, 413"},
			{"required: [type, title, status, code]", "required: [type, title, status]"},
		} {
			if !strings.Contains(string(schema), change.old) {
				t.Fatalf("%s: fixture anchor %q is missing", name, change.old)
			}
			if err := checkProblemEnums(strings.NewReader(strings.ReplaceAll(string(schema), change.old, change.new)), entries); err == nil {
				t.Fatalf("%s: schema/catalog drift was accepted: %s", name, change.old)
			}
		}
	}
}

// realInputs opens the repository's contract files as generator inputs.
func realInputs(t *testing.T) contractInputs {
	t.Helper()
	readers := make([]*strings.Reader, len(contractFiles))
	for i, name := range contractFiles {
		readers[i] = strings.NewReader(contractText(t, name))
	}
	inputs := make([]io.Reader, len(readers))
	for i, reader := range readers {
		inputs[i] = reader
	}
	return newContractInputs(inputs)
}
