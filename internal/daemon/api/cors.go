package api

import (
	"net/http"
	"strings"

	apierrors "github.com/halvo/halvo/gen/errors"
)

// allowedOrigin reports whether origin may use an endpoint that takes a token.
// No answer has Access-Control-Allow-Credentials, so a page never reads one that
// a cookie of its visitor authorized (T-D12).
func allowedOrigin(set *OriginSet, legacy, origin string) bool {
	if set != nil {
		return set.Allows(origin)
	}
	return origin == legacy
}

// allowedPanelOrigin is allowedOrigin without the extra origins, for the
// download sessions: their cookie is the credential.
func allowedPanelOrigin(set *OriginSet, legacy, origin string) bool {
	if set != nil {
		return set.AllowsPanel(origin)
	}
	return origin == legacy
}

// originPattern makes the pattern of the WebSocket library that matches exactly
// one origin. The library compares with path.Match, which would read the
// brackets of an IPv6 address as a character class.
var originPattern = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// startsSession reports whether the answer of the operation can set the cookie of
// a download session.
func startsSession(operationID string) bool {
	return operationID == "createDownloadSession" || operationID == "downloadBackup"
}

// preflight answers CORS preflights for the origins of allowed only (D17).
//
// A page on a public address that reaches a node on a private one may also ask
// for Private Network Access. The answer grants nothing beyond the allowed
// origins, so there is no switch for it (SPEC-0017 D11). Chrome never enforced
// these preflights (https://developer.chrome.com/blog/pna-on-hold) and replaced
// them with Local Network Access, where the user decides and no header of the
// node counts (https://developer.chrome.com/blog/local-network-access and
// https://wicg.github.io/local-network-access/, read on 2026-12-27).
func (f *Files) preflight(allowed func(set *OriginSet, legacy, origin string) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		baseHeaders(w)
		if !allowed(f.Origins, f.Origin, r.Header.Get("Origin")) {
			f.problem(w, r, apierrors.CrossOriginRejected, nil, true)
			return
		}
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
		h.Set("Vary", "Origin")
		h.Set("Access-Control-Allow-Methods", "GET, POST, PUT")
		h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-Match")
		h.Set("Access-Control-Max-Age", "600")
		if r.Header.Get("Access-Control-Request-Private-Network") == "true" {
			h.Set("Access-Control-Allow-Private-Network", "true")
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
