// Package config is a docsref fixture: halvod's flags.
package config

import (
	"flag"
	"io"
	"time"
)

// DefaultStateDir is the state root.
const DefaultStateDir = "/var/lib/fixture"

var noEnv = map[string]bool{"env-file": true, "json": true, "token": true}

var knownKeys = func() []string { return []string{"enroll", "run", "doctor"} }

type Config struct {
	S string
	B bool
	D time.Duration
}

func newFlagSet(c *Config, command string) *flag.FlagSet {
	f := flag.NewFlagSet("halvod", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&c.S, "env-file", "", "env file")
	f.StringVar(&c.S, "state-dir", DefaultStateDir, "state directory")
	if command == "enroll" {
		f.StringVar(&c.S, "token", "", "one-time token")
	} else {
		f.DurationVar(&c.D, "disk-check-interval", 60*time.Second, "disk measurement interval")
		f.StringVar(&c.S, "servers-dir", DefaultStateDir+"/servers", "server data")
		if command == "doctor" {
			f.BoolVar(&c.B, "json", false, "print JSON")
		}
	}
	return f
}

// ParseEnv adds the maintenance flags.
func ParseEnv(c *Config, maintenance string) {
	f := newFlagSet(c, "maintenance")
	if maintenance == "image-prune" {
		f.BoolVar(&c.B, "dry-run", false, "remove nothing")
	}
	_ = f
}

func parseVersion(c *Config) {
	f := flag.NewFlagSet("halvod version", flag.ContinueOnError)
	f.BoolVar(&c.B, "json", false, "machine-readable")
}
