package main

import (
	"strconv"
	"testing"

	"github.com/halvo/halvo/gen/settings"
)

// The settings answer holds every key of the catalog. Its bound is above the
// size of the catalog, so that a new key does not change the bound of an
// answer each time; once the catalog outgrows it, this test asks for a new one.
//
// Task: TASK-0697 AC-01
func TestTASK0697SettingsListHoldsTheCatalog(t *testing.T) {
	data := lookup(lookup(lookup(componentSchemas(t, "contracts/openapi/panel.yaml"), "SettingsList"), "properties"), "data")
	bound, err := strconv.Atoi(lookup(data, "maxItems").Value)
	if err != nil {
		t.Fatal(err)
	}
	if size := len(settings.All()); size > bound {
		t.Errorf("SettingsList.data allows %d entries, the settings catalog has %d", bound, size)
	}
}
