package config

import (
	"errors"
	"strings"
	"testing"
)

// TASK-0157 F1: -h and --help print the flag list with its defaults
// (halvod used to discard it and print only "invalid halvod flags").
func TestHelpListsFlagsWithDefaults(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"run", "-h"}, []string{"usage: halvod run [flags]", "-listen", `(default ":8443")`, "-disk-reserve", `(default "1GiB")`, "-env-file"}},
		{[]string{"run", "--help"}, []string{"-servers-dir", "/var/lib/halvod/servers"}},
		{[]string{"enroll", "-help"}, []string{"usage: halvod enroll [flags]", "-panel", "-token-file", "-state-dir"}},
		{[]string{"doctor", "-h"}, []string{"usage: halvod doctor [flags]", "-json", "-probe", "-quick"}},
		{[]string{"uninstall", "-h"}, []string{"-purge"}},
		{[]string{"maintenance", "image-prune", "-h"}, []string{"usage: halvod maintenance image-prune [flags]", "-dry-run"}},
		{[]string{"maintenance", "cleanup", "-h"}, []string{"usage: halvod maintenance cleanup [flags]", "-listen"}},
		{[]string{"version", "-h"}, []string{"usage: halvod version [flags]", "-json"}},
		{[]string{"setup-docker", "--help"}, []string{"usage: halvod setup-docker [flags]", "-config", `(default "/etc/docker/daemon.json")`, "-userns-remap"}},
		{[]string{"update", "apply", "-h"}, []string{"usage: halvod update apply [flags]", "-run-id", "-update-dir"}},
		// Without a command: the command list and how to get the flags.
		{[]string{"-h"}, []string{"usage: halvod enroll|run|doctor", "halvod <command> -h"}},
		{[]string{"--help"}, []string{"usage: halvod enroll|run|doctor"}},
		{[]string{"help"}, []string{"usage: halvod enroll|run|doctor"}},
		{[]string{"maintenance", "-h"}, []string{"usage: halvod maintenance image-prune"}},
		{[]string{"update", "--help"}, []string{"usage: halvod update apply"}},
	} {
		_, err := ParseEnv(tc.args, Env{})
		var help *HelpError
		if !errors.As(err, &help) {
			t.Fatalf("%v: want a help error, got %v", tc.args, err)
		}
		for _, w := range tc.want {
			if !strings.Contains(help.Usage, w) {
				t.Errorf("%v: help lacks %q:\n%s", tc.args, w, help.Usage)
			}
		}
		if help.Error() == "" {
			t.Errorf("%v: empty error text", tc.args)
		}
	}
}

// A real flag error stays a short usage error, never the help text.
func TestFlagErrorsAreNotHelp(t *testing.T) {
	for _, args := range [][]string{{"run", "--no-such-flag"}, {"version", "--bogus"}, {"setup-docker", "--nope"}, {"update", "apply", "--x"}, {"bogus"}} {
		_, err := ParseEnv(args, Env{})
		var help *HelpError
		if err == nil || errors.As(err, &help) {
			t.Fatalf("%v: want a plain error, got %v", args, err)
		}
	}
}
