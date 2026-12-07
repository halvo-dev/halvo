// Package config is a docsref fixture: the panel's variables.
package config

import "flag"

// EnvPublicURL is the panel's public URL.
const EnvPublicURL = "HALVO_PUBLIC_URL"

// Environment variables of the fixture.
const (
	EnvListen = "HALVO_LISTEN"
	EnvSecret = "HALVO_DATABASE_URL"
)

// EnvSecretFile is the file form.
const EnvSecretFile = EnvSecret + "_FILE"

func flags(fs *flag.FlagSet) {
	fs.String("listen", "", "listen address (env "+EnvListen+", default :8443)")
}
