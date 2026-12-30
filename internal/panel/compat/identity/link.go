package identity

import (
	"context"
	"strconv"
	"strings"
)

// Number reads the number of an entity from a path; ok is false for a text
// that no answer has given out.
func Number(text string) (n int64, ok bool) {
	n, err := strconv.ParseInt(text, 10, 64)
	return n, err == nil && n > 0 && strconv.FormatInt(n, 10) == text
}

// Link returns the page of the web interface for a path into the one of the
// other panels, which integrations keep (D36). ok is false for a path that
// names no entity. The answer holds a native ID, so it is only for a visitor
// with a session; the page itself checks what they may see.
func (s *Service) Link(ctx context.Context, path string) (page string, ok bool, err error) {
	kind, page, reference := linkOf(path)
	id := ""
	if kind == "" { // {server} of the client API
		if page != "" {
			id, ok, err = s.ServerID(ctx, reference)
		}
	} else if number, isNumber := Number(reference); isNumber {
		id, ok, err = s.NativeID(ctx, kind, number)
	}
	if err != nil || !ok {
		return "", false, err
	}
	return page + id, true, nil
}

// linkOf splits a path into the page of Halvo and what the entity is called in
// it: a server as in the client API, or the number of an entity of kind. page
// is empty for another path.
func linkOf(path string) (kind Kind, page, reference string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case len(parts) >= 2 && parts[0] == "server":
		return "", "/servers/", parts[1]
	case len(parts) != 4 || parts[0] != "admin":
	case parts[1] == "servers" && parts[2] == "view":
		return Server, "/admin/servers/", parts[3]
	case parts[1] == "servers" && parts[3] == "edit":
		return Server, "/admin/servers/", parts[2]
	case parts[1] == "users" && parts[2] == "view":
		return User, "/admin/users/", parts[3]
	}
	return "", "", ""
}
