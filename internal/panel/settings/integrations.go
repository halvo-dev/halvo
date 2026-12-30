package settings

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The opt-in integrations (SPEC-0010 D56 to D60) and the outside services that
// are values of an instance setting: a captcha service (SPEC-0009 D15, D101) and
// an avatar provider (D102). They follow the one pattern of SPEC-0010 § Opt-in
// integrations.

// IgnoredEnvironment returns the environment variables that are set without an
// effect, for a warning at startup: HALVO_INTEGRATIONS_TELEMETRY_ENABLED=true,
// because the environment can only force telemetry off (D59).
func (s *Service) IgnoredEnvironment() []string { return slices.Clone(s.ignoredEnv) }

// integration returns the outside service that value v of k turns on, or "".
// Telemetry is not one of them: it is on only together with its state, so its
// module records the switch.
func integration(k gensettings.Key, v any) string {
	switch {
	case k == gensettings.IntegrationsPasteEnabled && v == true:
		return "paste"
	case k == gensettings.AuthCaptcha && (v == "turnstile" || v == "recaptcha"),
		k == gensettings.AppAvatarsProvider && (v == "gravatar" || v == "uiavatars"):
		return v.(string)
	}
	return ""
}

// switchEvents returns the events of the change p of a key that held stored
// (nil: nothing) before (OI-7): the service it turns off, then the one it turns
// on. Changing from one service to another is both.
func switchEvents(p prepared, stored []byte) []genactivity.Event {
	before, after := defaultValue(p.def), p.typed
	if typed, ok := decodeStored(p.def, stored); ok {
		before = typed
	}
	if p.clear {
		after = defaultValue(p.def)
	}
	off, on := integration(p.key, before), integration(p.key, after)
	if off == on {
		return nil
	}
	var out []genactivity.Event
	if off != "" {
		out = append(out, genactivity.Event{Name: genactivity.AdminIntegrationDisable, Properties: map[string]any{"integration": off}})
	}
	if on != "" {
		out = append(out, genactivity.Event{Name: genactivity.AdminIntegrationEnable, Properties: map[string]any{"integration": on}})
	}
	return out
}

// recaptchaKeys are what reCAPTCHA needs to verify a token.
var recaptchaKeys = []string{string(gensettings.AuthRecaptchaSecretKey), string(gensettings.AuthRecaptchaSiteKey)}

// touchesRecaptcha reports whether a change of names can leave reCAPTCHA
// without a key.
func touchesRecaptcha(names []string) bool {
	return slices.ContainsFunc(names, func(n string) bool {
		return n == string(gensettings.AuthCaptcha) || slices.Contains(recaptchaKeys, n)
	})
}

// lockedWith returns names and the keys whose rows an update of names must lock
// too: one admin who selects reCAPTCHA and another who clears a key at the same
// time wait for each other, and the second one is refused.
func lockedWith(names []string) []string {
	if !touchesRecaptcha(names) {
		return names
	}
	return append(slices.Clone(names), recaptchaKeys...)
}

// MissingRecaptchaKeys returns the keys that reCAPTCHA needs and does not have
// while it is selected, wherever the values come from. Until they are set, the
// panel refuses every sign-in with a password.
func (s *Service) MissingRecaptchaKeys(ctx context.Context, dbtx db.DBTX) ([]string, error) {
	kind, err := s.String(ctx, dbtx, gensettings.AuthCaptcha)
	if err != nil || kind != "recaptcha" {
		return nil, err
	}
	var missing []string
	for _, name := range recaptchaKeys {
		v, err := s.Get(ctx, dbtx, gensettings.Key(name))
		if err != nil {
			return nil, err
		}
		if !v.HasValue {
			missing = append(missing, name)
		}
	}
	return missing, nil
}

// checkConfigured refuses, after the changes are written, to select reCAPTCHA
// without both keys and to clear a key while it is selected (SPEC-0009 D101,
// SPEC-0010 OI-3): nobody could sign in with a password any longer. Setting one
// missing key after the other stays possible, which a captcha kind locked by
// the environment needs.
func (s *Service) checkConfigured(ctx context.Context, tx pgx.Tx, changed []string) error {
	if !touchesRecaptcha(changed) {
		return nil
	}
	missing, err := s.MissingRecaptchaKeys(ctx, tx)
	if err != nil {
		return err
	}
	var fields []problem.FieldError
	refuse := slices.Contains(changed, string(gensettings.AuthCaptcha))
	for _, name := range missing {
		fields = append(fields, problem.Field("/values/"+name, apierrors.IntegrationNotConfigured))
		refuse = refuse || slices.Contains(changed, name)
	}
	if len(fields) == 0 || !refuse {
		return nil
	}
	return &problem.Error{Code: apierrors.IntegrationNotConfigured, Detail: "reCAPTCHA needs a site key and a secret key.", Fields: fields}
}

// checkTargets refuses a change after which an integration is on without an
// address (OI-3): turning it on before there is one, and removing the address
// while it is on. SwitchTelemetryTx turns telemetry on; its caller looks at the
// address.
func (s *Service) checkTargets(ctx context.Context, tx pgx.Tx, changed []string) error {
	for _, target := range []struct{ on, url gensettings.Key }{
		{gensettings.IntegrationsPasteEnabled, gensettings.IntegrationsPasteUrl},
		{gensettings.IntegrationsTelemetryEnabled, gensettings.IntegrationsTelemetryUrl},
	} {
		if !slices.Contains(changed, string(target.url)) && (target.on != gensettings.IntegrationsPasteEnabled || !slices.Contains(changed, string(target.on))) {
			continue
		}
		on, err := s.Bool(ctx, tx, target.on)
		if err != nil {
			return err
		}
		url, err := s.String(ctx, tx, target.url)
		if err != nil {
			return err
		}
		if on && url == "" {
			return &problem.Error{Code: apierrors.IntegrationNotConfigured, Detail: "The integration needs an address while it is on.",
				Fields: []problem.FieldError{problem.Field("/values/"+string(target.url), apierrors.IntegrationNotConfigured)}}
		}
	}
	return nil
}

// SwitchTelemetryTx turns telemetry on or off inside the caller's transaction
// and records admin:settings.update. It is the only way to change that setting
// (D59); the caller keeps the state that belongs to it and passes the returned
// keys to Committed after the commit. Turning it on is refused with
// setting_locked while the environment forces it off, turning it off never is.
func (s *Service) SwitchTelemetryTx(ctx context.Context, tx pgx.Tx, base genactivity.Event, updatedBy string, on bool) ([]string, error) {
	k := gensettings.IntegrationsTelemetryEnabled
	if _, forcedOff := s.env[k]; on && forcedOff {
		return nil, problem.New(apierrors.SettingLocked, "The environment forces telemetry off.")
	}
	d, _ := gensettings.Describe(k)
	if err := s.apply(ctx, tx, &base, updatedBy, []prepared{{key: k, def: d, clear: !on, typed: true, raw: []byte("true")}}); err != nil {
		return nil, err
	}
	return []string{string(k)}, nil
}
