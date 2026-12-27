package config

import (
	"flag"
	"net/url"
	"slices"
	"strings"
)

// Source says where the value of a flag comes from.
type Source int

// The sources in the order in which a later one wins.
const (
	SourceDefault Source = iota
	SourceEnv            // the env file or the environment
	SourceFlag           // the command line
)

// Setting is one flag as it is set on this node.
type Setting struct {
	Flag string
	// Value is the text of the value as the flag takes it, list entries
	// separated by commas; "" with Secret.
	Value  string
	Source Source
	// Secret marks a value that is a secret or leads to one (S-13).
	Secret bool
}

// Setting returns the flag with this name.
func (c Config) Setting(name string) (Setting, bool) {
	i, ok := slices.BinarySearchFunc(c.Settings, name, func(s Setting, name string) int { return strings.Compare(s.Flag, name) })
	if !ok {
		return Setting{}, false
	}
	return c.Settings[i], true
}

// given returns the names of the flags that are set so far.
func given(f *flag.FlagSet) map[string]bool {
	names := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { names[fl.Name] = true })
	return names
}

// settingsOf lists the flags in the order of the names. cli are those of the
// command line; every other flag that is set has its value from the environment.
func settingsOf(f *flag.FlagSet, cli map[string]bool) []Setting {
	set := given(f)
	var out []Setting
	f.VisitAll(func(fl *flag.Flag) {
		if fl.Name == "env-file" {
			return // the run loop does not learn the path of the operator's file
		}
		s := Setting{Flag: fl.Name, Value: fl.Value.String()}
		switch {
		case cli[fl.Name]:
			s.Source = SourceFlag
		case set[fl.Name]:
			s.Source = SourceEnv
		}
		switch fl.Name {
		case "registry-auth-file", "token", "token-file":
			s.Secret, s.Value = true, ""
		case "release-url":
			s.Value = withoutUserinfo(s.Value)
		}
		out = append(out, s)
	})
	return out
}

// withoutUserinfo removes the credentials of a URL. A text that is no URL could
// hide some, so nothing of it is left.
func withoutUserinfo(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if u.User == nil {
		return raw
	}
	u.User = nil
	return u.String()
}
