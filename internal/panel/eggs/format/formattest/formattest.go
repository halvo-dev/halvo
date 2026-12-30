// Package formattest makes the largest definition that is valid, for the tests
// of the limits that every egg has to pass (TASK-0703).
package formattest

import (
	"fmt"

	"github.com/halvo/halvo/internal/panel/eggs/format"
)

// Words are n different short texts.
func Words(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("w%d", i)
	}
	return out
}

// Largest is a valid definition with as many values as the format allows, but
// each as short as can be: every list is full, and every optional field is set.
// A list of values gives a variable more of them than any other rule.
func Largest() format.Definition {
	d := format.Definition{
		Format: format.FormatV1, Name: "Largest", Author: "test@example.test", DefaultPort: 25565,
		Tags: Words(format.MaxTags), Features: format.Features[:format.MaxFeatures:format.MaxFeatures],
		Stop: format.Stop{Kind: format.StopSignal, Signal: new("SIGTERM")}, StopTimeoutSeconds: 30, StartupTimeoutSeconds: 300,
		Started:      format.Started{Substrings: Words(format.MaxStartedEntries), Regexes: Words(format.MaxStartedEntries)},
		Install:      &format.Install{Image: "ghcr.io/x/y:1", Shell: "ash", Script: "true", TimeoutSeconds: 1800, Rootfs: new(format.RootfsWritable)},
		FileDenylist: Words(format.MaxDenylist), Runtime: new(format.RuntimeJVM),
	}
	for i := range format.MaxImages {
		d.Images = append(d.Images, format.Image{Label: fmt.Sprintf("i%d", i), Ref: "ghcr.io/x/y:1", JavaMajor: new(int64(21))})
	}
	for i := range format.MaxStartupCommands {
		argv := Words(format.MaxArgv)
		argv[1] = format.SpliceJVMOpts
		d.Startup = append(d.Startup, format.StartupCommand{Label: fmt.Sprintf("s%d", i), Argv: argv})
	}
	for i := range format.MaxConfigFiles {
		f := format.ConfigFile{Path: fmt.Sprintf("{{server.id}}-%d.properties", i), PathTemplate: true, Parser: "properties", Create: true}
		for _, key := range Words(format.MaxEditsTotal / format.MaxConfigFiles) {
			f.Edits = append(f.Edits, format.ConfigEdit{Key: key, Value: "v", Type: "string", WhenCurrentMatches: new("w")})
		}
		d.ConfigFiles = append(d.ConfigFiles, f)
	}
	for i := range format.MaxVariables {
		d.Variables = append(d.Variables, format.Variable{EnvName: fmt.Sprintf("V%d", i), Name: fmt.Sprintf("v%d", i), Default: "w0", UserAccess: "read",
			Rules: format.Rules{Type: "enum", Required: true, Patterns: []string{}, Values: Words(format.MaxEnumValues)}})
	}
	return d
}
