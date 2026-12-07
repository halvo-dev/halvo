package app

import (
	"log/slog"
	"net/http"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/i18n"
	"github.com/halvo/halvo/internal/panel/settings"
)

// pageLocale is the document language of an SPA page load (SPEC-0013
// D16): Accept-Language, then app.default_locale, then en. The account
// language and a stored choice are applied by the SPA (TASK-0125). An
// unreadable setting falls back to en and is logged.
func pageLocale(st *settings.Service, logger *slog.Logger) func(*http.Request) string {
	return func(r *http.Request) string {
		if l := i18n.FromAcceptLanguage(r.Header.Get("Accept-Language")); l != "" {
			return l
		}
		def, err := st.String(r.Context(), nil, gensettings.AppDefaultLocale)
		if err != nil {
			logger.WarnContext(r.Context(), "app.default_locale unreadable", "error", err)
		}
		return i18n.Resolve(def)
	}
}
