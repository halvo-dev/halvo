package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Task: TASK-0639 AC-01, AC-02. AccountUpdate takes the two names with the
// limits of Account. Both stay optional and neither is nullable: an absent
// name stays, an empty one clears it.
func TestTASK0639AccountUpdateNames(t *testing.T) {
	document := loadPanel(t, "contracts/openapi/panel.yaml")
	schemas := lookup(lookup(document, "components"), "schemas")
	update := lookup(schemas, "AccountUpdate")
	if lookup(update, "required") != nil {
		t.Error("AccountUpdate requires a field")
	}
	for _, name := range []string{"first_name", "last_name"} {
		field, stored := lookup(lookup(update, "properties"), name), lookup(lookup(lookup(schemas, "Account"), "properties"), name)
		if field == nil {
			t.Errorf("AccountUpdate has no %s", name)
			continue
		}
		requireTask0509Value(t, field, "type", "string")
		requireTask0509Value(t, field, "maxLength", "64")
		requireTask0509Value(t, field, "pattern", lookup(stored, "pattern").Value)
		if lookup(field, "minLength") != nil {
			t.Errorf("%s cannot be cleared with an empty value", name)
		}
		re := regexp.MustCompile(lookup(field, "pattern").Value)
		if !re.MatchString("") || !re.MatchString("Ayşe Dvořák") || re.MatchString("a\nb") || re.MatchString("a\u0085b") {
			t.Errorf("%s: unexpected pattern %q", name, re)
		}
	}
	for _, text := range []string{"Null is refused", "writing direction", "is_managed_externally", "409 conflict"} {
		if !strings.Contains(strings.Join(strings.Fields(lookup(update, "description").Value), " "), text) {
			t.Errorf("the description of AccountUpdate does not mention %q", text)
		}
	}
	operation := operationNode(t, lookup(document, "paths"), "updateAccount")
	if !slices.Contains(names(lookup(operation, "x-halvo-errors")), "conflict") {
		t.Error("updateAccount does not list conflict")
	}
}
