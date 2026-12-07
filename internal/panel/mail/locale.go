package mail

import (
	"context"
	"fmt"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/i18n"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// RecipientLocale is the language a mail to userID is rendered in
// (SPEC-0013 D16; SPEC-0009 D25, D81, D96): the recipient's stored
// account language (auth.Service.StoredLanguage, the auth-owned mail
// state of 00075), then the request's Accept-Language when the recipient
// is the requester ("" otherwise: a queued mail never uses the language
// of whoever caused it), then the instance's app.default_locale, then
// "en". The fallbacks apply to an account without a stored choice, a mail
// without a recipient account, or when prefs is nil (a CLI command
// without the auth service).
//
// q is a transaction or the pool; prefs and st may be nil. A failed read
// is returned and fails the caller's enqueue: in a transaction it only
// fails when the transaction already is broken.
func RecipientLocale(ctx context.Context, q db.DBTX, prefs AccountPrefs, st Settings, userID, acceptLanguage string) (string, error) {
	if userID != "" && prefs != nil {
		l, stored, err := prefs.StoredLanguage(ctx, q, userID)
		if err != nil {
			return "", fmt.Errorf("mail: recipient language: %w", err)
		}
		if l, ok := i18n.Normalize(l); stored && ok {
			return l, nil
		}
	}
	if l := i18n.FromAcceptLanguage(acceptLanguage); l != "" || st == nil {
		return i18n.Resolve(l), nil
	}
	instance, err := st.String(ctx, q, gensettings.AppDefaultLocale)
	if err != nil {
		return "", fmt.Errorf("mail: default locale: %w", err)
	}
	return i18n.Resolve(instance), nil
}
