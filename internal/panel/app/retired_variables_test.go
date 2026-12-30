package app_test

import (
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// A panel with a variable of a removed setting starts, and its log names the
// variable without its value.
//
// Task: TASK-0734 AC-02
func TestWarnsAboutRetiredVariables(t *testing.T) {
	const warning = "This variable has no effect any more and can be removed"
	for name, env := range map[string]map[string]string{
		"both": {"HALVO_DAEMON_CONNECT_TIMEOUT": "planted-value", "HALVO_DAEMON_REQUEST_TIMEOUT": "planted-value"},
		"one":  {"HALVO_DAEMON_REQUEST_TIMEOUT": "planted-value"},
		"none": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := paneltest.New(t, paneltest.Options{Env: func(k string) string { return env[k] }})
			logged := p.Logs.String()
			if got := strings.Count(logged, warning); got != len(env) {
				t.Errorf("%d warnings, want %d", got, len(env))
			}
			for _, k := range []string{"HALVO_DAEMON_CONNECT_TIMEOUT", "HALVO_DAEMON_REQUEST_TIMEOUT"} {
				if got, want := strings.Contains(logged, k), env[k] != ""; got != want {
					t.Errorf("the log names %s: %v, want %v", k, got, want)
				}
			}
			if strings.Contains(logged, "planted-value") {
				t.Error("the log has the value")
			}
		})
	}
}
