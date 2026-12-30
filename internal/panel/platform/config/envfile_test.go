package config_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/panel/platform/config"
)

// The two variables of the removed daemon timeouts may stay in halvo.env, and
// only these two: every other unknown key still refuses the start.
//
// Task: TASK-0734 AC-02
func TestRetiredKeysInTheEnvFile(t *testing.T) {
	load := func(content string) error {
		t.Helper()
		path := filepath.Join(t.TempDir(), "halvo.env")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := config.LoadEnvFile(path, true, config.EnvFileKeys())
		return err
	}
	if err := load("HALVO_DAEMON_CONNECT_TIMEOUT=5\nHALVO_DAEMON_REQUEST_TIMEOUT=not-a-number\n"); err != nil {
		t.Errorf("the retired keys: %v", err)
	}
	for _, key := range []string{"HALVO_DAEMON_TIMEOUT", "HALVO_DAEMON_CONNECT_TIMEOUT_FILE", "HALVO_DAEMON_REQUEST_TIMEOUTS", "HALVO_DAEMON"} {
		if err := load(key + "=5\n"); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s: %v, want a refusal that names it", key, err)
		}
	}
}

// Task: TASK-0734 AC-02
func TestRetiredEnvironment(t *testing.T) {
	env := map[string]string{"HALVO_DAEMON_REQUEST_TIMEOUT": "30", "HALVO_DAEMON_TIMEOUT": "1", "HALVO_APP_NAME": "Panel"}
	if got := config.RetiredEnvironment(func(k string) string { return env[k] }); !slices.Equal(got, []string{"HALVO_DAEMON_REQUEST_TIMEOUT"}) {
		t.Errorf("retired variables %q", got)
	}
	if got := config.RetiredEnvironment(nil); got != nil {
		t.Errorf("without an environment: %q", got)
	}
}
