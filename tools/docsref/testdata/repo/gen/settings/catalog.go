// Package settings is a docsref fixture of the generated settings catalog.
package settings

type Key string

const (
	AppName      Key = "app.name"
	MailPassword Key = "mail.password"
)

type Definition struct {
	Key      Key
	Type     string
	Default  any
	Min      int64
	Max      int64
	MaxLen   int
	Secret   bool
	Env      string
	Values   []string
	RootOnly bool
	Format   string
	MaxItems int
}

func Describe(key Key) (Definition, bool) {
	switch key {
	case AppName:
		return Definition{Key: key, Type: "string", Default: "Halvo", MaxLen: 64, Env: "HALVO_APP_NAME", Values: []string{}}, true
	case MailPassword:
		return Definition{Key: key, Type: "string", Default: "", MaxLen: 512, Secret: true, Env: "HALVO_MAIL_PASSWORD", Values: []string{}, RootOnly: true}, true
	}
	return Definition{}, false
}
