package cli

import (
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/config"
)

// SPEC-0010 D18 (TASK-0092): serve's backup throttle flags, when given,
// lock backups.throttle_limit and backups.throttle_period like their
// variables (the flag wins); without them the environment is unchanged.
func TestServeEnvThrottleLocks(t *testing.T) {
	env := func(k string) string {
		return map[string]string{"HALVO_BACKUPS_THROTTLE_LIMIT": "9", "HALVO_APP_NAME": "x"}[k]
	}
	cfg := config.Serve{BackupThrottleLimit: 3, BackupThrottlePeriod: 90 * time.Second, BackupThrottleLimitSet: true, BackupThrottlePeriodSet: true}
	got := serveEnv(cfg, env)
	if got("HALVO_BACKUPS_THROTTLE_LIMIT") != "3" || got("HALVO_BACKUPS_THROTTLE_PERIOD") != "90" || got("HALVO_APP_NAME") != "x" {
		t.Fatalf("flags: %q %q", got("HALVO_BACKUPS_THROTTLE_LIMIT"), got("HALVO_BACKUPS_THROTTLE_PERIOD"))
	}
	unset := serveEnv(config.Serve{BackupThrottleLimit: 2, BackupThrottlePeriod: 10 * time.Minute}, env)
	if unset("HALVO_BACKUPS_THROTTLE_LIMIT") != "9" || unset("HALVO_BACKUPS_THROTTLE_PERIOD") != "" {
		t.Fatal("defaults must not lock the keys")
	}
	if _, err := config.ParseServe([]string{"--dev", "--backup-throttle-period", "1500ms"}, func(k string) string {
		return map[string]string{config.EnvDatabaseURL: "postgres://x", config.EnvPublicURL: "http://127.0.0.1:8443"}[k]
	}, nil); err == nil {
		t.Fatal("a sub-second throttle period was accepted")
	}
	c, err := config.ParseServe([]string{"--dev", "--listen", "127.0.0.1:8443", "--backup-throttle-limit", "4"}, func(k string) string {
		return map[string]string{config.EnvDatabaseURL: "postgres://x", config.EnvPublicURL: "http://127.0.0.1:8443"}[k]
	}, nil)
	if err != nil || !c.BackupThrottleLimitSet || c.BackupThrottlePeriodSet {
		t.Fatalf("set flags: %+v %v", c, err)
	}
}
