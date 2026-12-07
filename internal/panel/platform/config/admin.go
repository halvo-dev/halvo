package config

import (
	"flag"
	"net/url"
)

// Admin are the settings every SPEC-0010 admin command shares (`halvo
// user list|delete|set-root`, `node list|create|token`, `server power`,
// `info`; TASK-0092): the database, the master key (the commands run the
// wired panel services, whose signing key and mail payloads it protects)
// and the public URL, which only the enrollment commands need.
type Admin struct {
	Common
	MasterKeyFile string
	// PublicURL is the bootstrap URL; nil defers to app.public_url in the DB.
	PublicURL *url.URL
}

// AdminFlags registers the shared flags of an admin command on fs; Finish
// reads the environment after fs.Parse.
type AdminFlags struct {
	dev     *bool
	keyFile *string
}

// NewAdminFlags registers --dev and --master-key-file on fs.
func NewAdminFlags(fs *flag.FlagSet) *AdminFlags {
	return &AdminFlags{
		dev:     fs.Bool("dev", false, "dev mode (a plain-HTTP loopback public URL)"),
		keyFile: fs.String("master-key-file", "", "master key file (env "+EnvMasterKeyFile+")"),
	}
}

// Finish returns the settings after fs.Parse.
func (a *AdminFlags) Finish(env Env) (Admin, error) {
	c, err := common(env)
	if err != nil {
		return Admin{}, err
	}
	c.Dev = *a.dev
	out := Admin{Common: c, MasterKeyFile: MasterKeyPath(*a.keyFile, env)}
	if raw := InitialPublicURL(env); raw != "" {
		u, err := PublicURL(raw, c.Dev)
		if err != nil {
			return Admin{}, err
		}
		out.PublicURL = u
	}
	return out, nil
}
