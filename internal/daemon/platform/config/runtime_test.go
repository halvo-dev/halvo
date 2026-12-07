package config

import (
	"log/slog"
	"path/filepath"
	"testing"
)

// SPEC-0014 D6, D7, D8, D59: the runtime-platform flags, their defaults,
// their environment forms (also from the env file) and their validation.
func TestRuntimePlatformFlags(t *testing.T) {
	c, err := ParseEnv(args(""), Env{})
	if err != nil {
		t.Fatal(err)
	}
	if c.LogFile != "" || c.LogLevel != slog.LevelInfo || c.Timezone != "" || c.NoRemoteSettings {
		t.Fatalf("defaults %q %v %q %v", c.LogFile, c.LogLevel, c.Timezone, c.NoRemoteSettings)
	}
	c, err = ParseEnv(args("", "--log-file", "/var/log/halvod.log", "--log-level", "debug", "--timezone", "Europe/Berlin", "--no-remote-settings"), Env{})
	if err != nil || c.LogFile != "/var/log/halvod.log" || c.LogLevel != slog.LevelDebug || c.Timezone != "Europe/Berlin" || !c.NoRemoteSettings {
		t.Fatalf("flags %+v %v", c, err)
	}
	file := writeFile(t, filepath.Join(confDir(t), "halvod.env"), "HALVOD_NO_REMOTE_SETTINGS=true\nHALVOD_TIMEZONE=Asia/Tokyo\nHALVOD_LOG_LEVEL=warn\nHALVOD_LOG_FILE=/var/log/halvo/halvod.log\n", 0o640)
	c, err = ParseEnv(args(file), Env{})
	if err != nil || !c.NoRemoteSettings || c.Timezone != "Asia/Tokyo" || c.LogLevel != slog.LevelWarn || c.LogFile != "/var/log/halvo/halvod.log" {
		t.Fatalf("env file %+v %v", c, err)
	}
	c, err = ParseEnv(args("", "--no-remote-settings=false"), envOf(map[string]string{"HALVOD_NO_REMOTE_SETTINGS": "true"}))
	if err != nil || c.NoRemoteSettings {
		t.Fatalf("flag beats environment: %v %v", c.NoRemoteSettings, err)
	}
	// The doctor reads the same switches (it reports them).
	c, err = ParseEnv([]string{"doctor", "--env-file", "", "--timezone", "Europe/Berlin", "--no-remote-settings"}, Env{})
	if err != nil || c.Timezone != "Europe/Berlin" || !c.NoRemoteSettings {
		t.Fatalf("doctor %+v %v", c, err)
	}
	for _, bad := range [][]string{
		{"--log-level", "verbose"}, {"--log-level", "INFO+2"}, {"--log-file", "relative.log"}, {"--log-file", "/var/log/../x.log"},
		{"--timezone", string(make([]byte, 129))},
	} {
		if _, err = ParseEnv(args("", bad...), Env{}); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	// An invalid zone is not a start failure: the platform falls back to
	// UTC with a doctor warning (D8).
	if _, err = ParseEnv(args("", "--timezone", "Mars/Olympus"), Env{}); err != nil {
		t.Fatal(err)
	}
}
