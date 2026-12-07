package api

import (
	"net/http"
	"strings"
)

// StripForeignCookies is the daemon's edge filter against foreign cookies
// (TASK-0258, threat model T-D10). Browsers scope cookies by host, not by
// port: with the panel on https://<host> and the node on
// https://<host>:8443 (the default single-server install and every
// IP-only install) the console WebSocket upgrade, the download form POST
// and the trust probe carry every panel cookie, the __Host-halvo_session
// included. The daemon authenticates browsers only by data-path tokens and
// its own download-session cookie, so it drops every other cookie before
// any route, middleware or log sees the request. Only __Secure-halvo_dl
// pairs survive, re-serialized into a single Cookie line; malformed pairs
// are dropped.
func StripForeignCookies(next http.Handler) http.Handler {
	return &cookieFilter{next: next}
}

type cookieFilter struct{ next http.Handler }

func (f *cookieFilter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if _, ok := r.Header["Cookie"]; ok {
		own := r.CookiesNamed(DownloadSessionCookie)
		r.Header.Del("Cookie")
		if len(own) > 0 {
			pairs := make([]string, 0, len(own))
			for _, c := range own {
				pairs = append(pairs, DownloadSessionCookie+"="+c.Value)
			}
			r.Header.Set("Cookie", strings.Join(pairs, "; "))
		}
	}
	f.next.ServeHTTP(w, r)
}
