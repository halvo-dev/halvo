package main

import (
	"testing"

	catalogerrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
)

// SPEC-0015 D35 (TASK-0350): the structural check that replaced the closed
// per-spec operation manifests. Every operation of the generated tables,
// whichever spec or task added it, declares a known permission or an
// explicit "none", a route class and its error codes. Each spec's own test
// still checks its own operations by name; none lists the later ones.
func TestEveryOperationHasPermissionAndClass(t *testing.T) {
	rules := permissions.Rules()
	if len(rules) == 0 {
		t.Fatal("no operations in the generated permission table")
	}
	seen := map[string]bool{}
	for _, rule := range rules {
		if rule.Method == "" || rule.Path == "" {
			t.Errorf("%s: no method or path", rule.OperationID)
		}
		switch {
		case rule.None && rule.Permission != "":
			t.Errorf("%s: both a permission and none", rule.OperationID)
		case !rule.None && rule.Permission == "":
			t.Errorf("%s: no permission and no explicit none", rule.OperationID)
		case !rule.None:
			if _, ok := permissions.Describe(rule.Permission); !ok {
				t.Errorf("%s: unknown permission %q", rule.OperationID, rule.Permission)
			}
		}
		if seen[rule.OperationID] {
			continue
		}
		seen[rule.OperationID] = true
		if _, ok := permissions.OperationClass(rule.OperationID); !ok {
			t.Errorf("%s: no route class (x-halvo-access)", rule.OperationID)
		}
		if _, ok := catalogerrors.OperationErrors(rule.OperationID); !ok {
			t.Errorf("%s: no error codes (x-halvo-errors)", rule.OperationID)
		}
	}
}
