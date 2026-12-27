package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// task0639AccessNote names the first and last name in the note of the class
// account_settings.
const task0639AccessNote = "      The first and last name need no sudo either.\n"

// withoutTask0639AccessNote drops that sentence, so that the "access matrix
// unchanged" tests keep pinning every other byte.
func withoutTask0639AccessNote(t *testing.T, text string) string {
	t.Helper()
	before, after, ok := strings.Cut(text, task0639AccessNote)
	if !ok {
		t.Fatal("the note of account_settings does not name the first and last name")
	}
	return before + after
}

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
	// The admin API refuses the same characters and says so too.
	for schema, texts := range map[string][]string{
		"AccountUpdate":   {"Null is refused", "writing direction", "U+2028", "unless it is the stored name", "is_managed_externally", "409 conflict"},
		"AdminUserCreate": {"writing direction", "U+2028"},
		"AdminUserUpdate": {"writing direction", "U+2028", "unless it is the stored name"},
	} {
		description := strings.Join(strings.Fields(lookup(lookup(schemas, schema), "description").Value), " ")
		for _, text := range texts {
			if !strings.Contains(description, text) {
				t.Errorf("the description of %s does not mention %q", schema, text)
			}
		}
	}
	operation := operationNode(t, lookup(document, "paths"), "updateAccount")
	if !slices.Contains(names(lookup(operation, "x-halvo-errors")), "conflict") {
		t.Error("updateAccount does not list conflict")
	}
}
