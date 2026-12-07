// Package apierrors is a docsref fixture of the generated problem catalog.
package apierrors

type Code string

const (
	NodeOffline  Code = "node_offline"
	SchemaTooNew Code = "schema_too_new"
)

type Definition struct {
	Type   string
	Title  string
	Status int
}

func Describe(code Code) (Definition, bool) {
	switch code {
	case NodeOffline:
		return Definition{Type: "urn:halvo:problem:node_offline", Title: "Node is offline", Status: 409}, true
	case SchemaTooNew:
		return Definition{Type: "urn:halvo:problem:schema_too_new", Title: "Database schema is newer than this version", Status: 503}, true
	}
	return Definition{}, false
}
