// Package settings is the typed instance settings store (SPEC-0008 D20,
// P-BASE-04 subset): the key catalog is contracts/settings.yaml
// (gen/settings); values come from the process environment (which locks the
// key), from platform.settings or from the catalog default. Secret keys are
// envelope-encrypted and never returned (S-13).
package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/store"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
	"github.com/halvo/halvo/internal/shared/secret"
)

// Sources of a value (Setting.source).
const (
	SourceDefault     = "default"
	SourceDatabase    = "database"
	SourceEnvironment = "environment"
)

// Env reads one process environment variable ("" is unset).
type Env func(string) string

// Value is the effective state of one key. Secret keys carry no value.
type Value struct {
	Key        gensettings.Key
	Definition gensettings.Definition
	// Value is an int64, bool or string; nil for secret keys.
	Value    any
	HasValue bool
	Source   string
	Locked   bool
}

// Service reads and writes settings.
type Service struct {
	pool     *pgxpool.Pool
	clock    clock.Clock
	master   secret.Secret
	recorder genactivity.Recorder
	// env holds the parsed values of the environment-locked keys.
	env       map[gensettings.Key]any
	envSecret map[gensettings.Key]secret.Secret
	// ignoredEnv are the variables that are set and mean nothing.
	ignoredEnv []string
	// observe receives every secret value the store reads or writes
	// (SPEC-0010 D34, TASK-0093: the log redactor); set once at startup.
	observe      func(secret.Secret)
	onChange     atomic.Pointer[ChangeHook]
	beforeChange atomic.Pointer[BeforeChangeHook]
	// committed are the listeners of committed updates (AddCommitListener).
	committedMu sync.Mutex
	committed   []func(keys []string)
}

// ObserveSecrets hands the environment's secret values to pin and
// registers observe for every secret value the store reads or writes later
// (SPEC-0010 D34: the log redactor replaces them literally; the startup
// values are pinned, rv0093 F6). Call it once, before serving.
func (s *Service) ObserveSecrets(pin, observe func(secret.Secret)) {
	s.observe = observe
	if pin == nil {
		return
	}
	for _, v := range s.envSecret {
		pin(v)
	}
}

func (s *Service) observed(v secret.Secret) secret.Secret {
	if s.observe != nil && !v.IsZero() {
		s.observe(v)
	}
	return v
}

// AddCommitListener registers fn, called after an update transaction
// committed with the names of the keys the update wrote (sorted; a
// superset of the keys whose value changed). Readers that cache a key
// (the client-IP proxy configuration, TASK-0092) invalidate here; a
// listener must not block.
func (s *Service) AddCommitListener(fn func(keys []string)) {
	s.committedMu.Lock()
	defer s.committedMu.Unlock()
	s.committed = append(s.committed, fn)
}

func (s *Service) notifyCommitted(keys []string) {
	s.committedMu.Lock()
	list := slices.Clone(s.committed)
	s.committedMu.Unlock()
	for _, fn := range list {
		fn(keys)
	}
}

// ChangeHook runs inside the update transaction after the stored values
// changed, with the names of the changed keys (sorted), before the event
// is recorded; its error rolls the update back.
type ChangeHook func(ctx context.Context, tx pgx.Tx, changed []string) error

// SetChangeHook wires the hook (set once at startup: the auth policy
// version bump of SPEC-0009 D40, D84); nil removes it.
func (s *Service) SetChangeHook(fn ChangeHook) {
	if fn == nil {
		s.onChange.Store(nil)
		return
	}
	s.onChange.Store(&fn)
}

// BeforeChangeHook takes invariant locks before any settings row is locked.
// Values are already validated and normalized; secrets are excluded (D58).
type BeforeChangeHook func(context.Context, pgx.Tx, *genactivity.Event, map[gensettings.Key]any) error

// SetBeforeChangeHook wires transition guards once at startup.
func (s *Service) SetBeforeChangeHook(fn BeforeChangeHook) { s.beforeChange.Store(&fn) }

// New returns the store. An environment value that does not fit its key's
// type or bounds is an error: the panel does not start with it.
func New(pool *pgxpool.Pool, clk clock.Clock, master secret.Secret, env Env, recorder genactivity.Recorder) (*Service, error) {
	if pool == nil {
		return nil, errors.New("settings: pool required")
	}
	if clk == nil {
		clk = clock.System{}
	}
	s := &Service{pool: pool, clock: clk, master: master, recorder: recorder, env: map[gensettings.Key]any{}, envSecret: map[gensettings.Key]secret.Secret{}}
	if env == nil {
		return s, nil
	}
	for _, k := range gensettings.All() {
		d, _ := gensettings.Describe(k)
		raw := env(d.Env)
		if d.Env == "" || raw == "" {
			continue
		}
		if d.Secret {
			s.envSecret[k] = secret.New(raw)
			continue
		}
		v, err := parseEnv(d, raw)
		if err != nil {
			return nil, fmt.Errorf("settings: %s: %w", d.Env, err)
		}
		// SPEC-0010 D59: the environment can only force telemetry off. Only
		// SwitchTelemetryTx turns it on, for an admin who saw the payload.
		if k == gensettings.IntegrationsTelemetryEnabled && v == true {
			s.ignoredEnv = append(s.ignoredEnv, d.Env)
			continue
		}
		s.env[k] = v
	}
	return s, nil
}

func parseEnv(d gensettings.Definition, raw string) (any, error) {
	// Preserve the existing explicit --dev loopback override. Database
	// updates of app.public_url always require HTTPS.
	if d.Key == gensettings.AppPublicUrl {
		u, err := parsePublicURL(raw, true)
		if err != nil {
			return nil, err
		}
		return u.String(), nil
	}
	var v any
	switch d.Type {
	case "int":
		n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil {
			return nil, errors.New("not an integer")
		}
		v = n
	case "bool":
		b, err := strconv.ParseBool(strings.TrimSpace(raw))
		if err != nil {
			return nil, errors.New("not a boolean")
		}
		v = b
	default:
		v = raw
	}
	if !valid(d, v) {
		if d.Format == FormatHTTPSURL {
			// Without the value, which may hold a password.
			return nil, fmt.Errorf("not a valid address: it must begin with https:// and have a host, no user info (name or password before an @), no fragment (#) and at most %d characters", d.MaxLen)
		}
		return nil, errors.New("outside the key's bounds")
	}
	return v, nil
}

// valid checks a typed value against the catalog definition.
func valid(d gensettings.Definition, v any) bool {
	switch d.Type {
	case "int":
		n, ok := v.(int64)
		return ok && n >= d.Min && n <= d.Max
	case "bool":
		_, ok := v.(bool)
		return ok
	case "enum":
		s, ok := v.(string)
		return ok && slices.Contains(d.Values, s)
	case "string":
		s, ok := v.(string)
		if !ok || !validText(s, d.MaxLen) {
			return false
		}
		if d.Key == gensettings.AppPublicUrl {
			_, err := parsePublicURL(s, false)
			return err == nil
		}
		switch d.Format {
		case FormatCIDRList:
			_, err := ParseCIDRList(s, d.MaxItems)
			return err == nil
		case FormatHTTPSURL:
			return s == "" || validHTTPSURL(s)
		case FormatOriginList:
			_, err := ParseOriginList(s, d.MaxItems)
			return err == nil
		}
		return true
	}
	return false
}

// FormatCIDRList is the catalog format of security.trusted_proxies
// (SPEC-0010 D18, D28; TASK-0092).
const FormatCIDRList = "cidr_list"

// FormatHTTPSURL is the catalog format of the targets of the integrations
// (SPEC-0010 D56, D60): empty, or an absolute https URL.
const FormatHTTPSURL = "https_url"

// httpsURL is the pattern of the contract (SettingsUpdate).
var httpsURL = regexp.MustCompile(`^https://[^\x00-\x20\x7f/?#@\\]+([/?][^\x00-\x20\x7f#]*)?$`)

// validHTTPSURL reports whether s is an https URL with a host and without
// user info and fragment. Whether the panel may connect to that host is
// decided when it does.
func validHTTPSURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || !httpsURL.MatchString(s) || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		return err == nil && n != 0
	}
	return true
}

// ParseCIDRList parses a cidr_list value: comma-separated CIDRs (spaces
// around an entry are ignored, an empty value is the empty list), at most
// maxItems (0: no bound), each a literal prefix without a zone; the
// returned prefixes are masked, in input order.
func ParseCIDRList(v string, maxItems int) ([]netip.Prefix, error) {
	if strings.TrimSpace(v) == "" {
		return nil, nil
	}
	parts := strings.Split(v, ",")
	if maxItems > 0 && len(parts) > maxItems {
		return nil, fmt.Errorf("settings: more than %d CIDRs", maxItems)
	}
	out := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		p, err := netip.ParsePrefix(strings.TrimSpace(part))
		if err != nil || p.Addr().Zone() != "" {
			return nil, fmt.Errorf("settings: %q is not a CIDR", strings.TrimSpace(part))
		}
		if p.Addr().Is4In6() {
			p = netip.PrefixFrom(p.Addr().Unmap(), max(p.Bits()-96, 0))
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// FormatOriginList is the catalog format of compat.cors_origins (SPEC-0016
// D4, D37).
const FormatOriginList = "origin_list"

// ParseOriginList parses an origin_list value: comma-separated http or https
// origins (spaces around an entry are ignored, an empty value is the empty
// list), at most maxItems (0: no bound), each exactly as a browser sends it
// (daemonsettings.ExactOrigin), in input order.
func ParseOriginList(v string, maxItems int) ([]string, error) {
	if strings.TrimSpace(v) == "" {
		return nil, nil
	}
	out := strings.Split(v, ",")
	if maxItems > 0 && len(out) > maxItems {
		return nil, fmt.Errorf("settings: more than %d origins", maxItems)
	}
	for i, part := range out {
		out[i] = strings.TrimSpace(part)
		if !daemonsettings.ExactOrigin(out[i], true) {
			return nil, fmt.Errorf("settings: %q is not an origin", out[i])
		}
	}
	return out, nil
}

// validText refuses invalid UTF-8, U+0000 (D59) and control characters.
// max_len counts Unicode code points, as the frozen contract does
// (contracts/settings.yaml, the OpenAPI maxLength).
func validText(s string, maxLen int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= maxLen && !strings.ContainsFunc(s, unicode.IsControl)
}

// decodeStored turns a stored JSON value into the key's Go type.
func decodeStored(d gensettings.Definition, raw []byte) (any, bool) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	typed, ok := fromJSON(d, v)
	return typed, ok && valid(d, typed)
}

// fromJSON converts a decoded JSON value (json.Number, bool, string).
func fromJSON(d gensettings.Definition, v any) (any, bool) {
	switch d.Type {
	case "int":
		n, ok := v.(json.Number)
		if !ok {
			return nil, false
		}
		i, err := strconv.ParseInt(n.String(), 10, 64)
		return i, err == nil
	case "bool":
		b, ok := v.(bool)
		return b, ok
	default:
		s, ok := v.(string)
		return s, ok
	}
}

// List returns every catalog key in catalog order.
func (s *Service) List(ctx context.Context, dbtx db.DBTX) ([]Value, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	rows, err := store.New(dbtx).ListSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("settings: list: %w", err)
	}
	stored := map[gensettings.Key]store.ListSettingsRow{}
	for _, r := range rows {
		stored[gensettings.Key(r.Key)] = r
	}
	out := make([]Value, 0, len(gensettings.All()))
	for _, k := range gensettings.All() {
		r, ok := stored[k]
		out = append(out, s.effective(k, r.Value, r.SecretSet, ok))
	}
	return out, nil
}

func (s *Service) effective(k gensettings.Key, raw []byte, secretSet, stored bool) Value {
	d, _ := gensettings.Describe(k)
	v := Value{Key: k, Definition: d, Source: SourceDefault}
	if d.Secret {
		switch {
		case !s.envSecret[k].IsZero():
			v.Source, v.Locked, v.HasValue = SourceEnvironment, true, true
		case stored && secretSet:
			v.Source, v.HasValue = SourceDatabase, true
		}
		return v
	}
	v.Value = defaultValue(d)
	if env, ok := s.env[k]; ok {
		v.Value, v.Source, v.Locked = env, SourceEnvironment, true
	} else if stored {
		if typed, ok := decodeStored(d, raw); ok {
			v.Value, v.Source = typed, SourceDatabase
		}
	}
	v.HasValue = v.Value != ""
	return v
}

func defaultValue(d gensettings.Definition) any {
	switch d.Type {
	case "int":
		switch n := d.Default.(type) {
		case int:
			return int64(n)
		case int64:
			return n
		}
		return int64(0)
	case "bool":
		b, _ := d.Default.(bool)
		return b
	default:
		str, _ := d.Default.(string)
		return str
	}
}

// Get returns the effective value of one key.
func (s *Service) Get(ctx context.Context, dbtx db.DBTX, k gensettings.Key) (Value, error) {
	if _, ok := gensettings.Describe(k); !ok {
		return Value{}, fmt.Errorf("settings: unknown key %q", k)
	}
	if dbtx == nil {
		dbtx = s.pool
	}
	r, err := store.New(dbtx).GetSetting(ctx, string(k))
	if db.IsNoRows(err) {
		return s.effective(k, nil, false, false), nil
	}
	if err != nil {
		return Value{}, fmt.Errorf("settings: get: %w", err)
	}
	return s.effective(k, r.Value, r.Ciphertext != nil, true), nil
}

// Int returns an int key's effective value.
func (s *Service) Int(ctx context.Context, dbtx db.DBTX, k gensettings.Key) (int64, error) {
	v, err := s.Get(ctx, dbtx, k)
	if err != nil {
		return 0, err
	}
	n, ok := v.Value.(int64)
	if !ok {
		return 0, fmt.Errorf("settings: %s is not an int", k)
	}
	return n, nil
}

// Bool returns a bool key's effective value.
func (s *Service) Bool(ctx context.Context, dbtx db.DBTX, k gensettings.Key) (bool, error) {
	v, err := s.Get(ctx, dbtx, k)
	if err != nil {
		return false, err
	}
	b, ok := v.Value.(bool)
	if !ok {
		return false, fmt.Errorf("settings: %s is not a bool", k)
	}
	return b, nil
}

// String returns a string or enum key's effective value.
func (s *Service) String(ctx context.Context, dbtx db.DBTX, k gensettings.Key) (string, error) {
	v, err := s.Get(ctx, dbtx, k)
	if err != nil {
		return "", err
	}
	str, ok := v.Value.(string)
	if !ok {
		return "", fmt.Errorf("settings: %s is not a string", k)
	}
	return str, nil
}

// Secret returns a secret key's value (zero when unset) for its consumer
// (mail.password for SMTP, TASK-0070); it is never part of a response.
func (s *Service) Secret(ctx context.Context, dbtx db.DBTX, k gensettings.Key) (secret.Secret, error) {
	d, ok := gensettings.Describe(k)
	if !ok || !d.Secret {
		return secret.Secret{}, fmt.Errorf("settings: %s is not a secret key", k)
	}
	if v := s.envSecret[k]; !v.IsZero() {
		return v, nil
	}
	if dbtx == nil {
		dbtx = s.pool
	}
	r, err := store.New(dbtx).GetSetting(ctx, string(k))
	if db.IsNoRows(err) || (err == nil && r.Ciphertext == nil) {
		return secret.Secret{}, nil
	}
	if err != nil {
		return secret.Secret{}, fmt.Errorf("settings: get: %w", err)
	}
	v, err := keys.Open(s.master, identity(k), r.Ciphertext)
	if err != nil {
		return secret.Secret{}, err
	}
	return s.observed(v), nil
}

func identity(k gensettings.Key) string { return "setting/" + string(k) }

// Change is one requested key update: Clear removes the database override,
// otherwise Value is the decoded JSON value (json.Number, bool or string).
type Change struct {
	Clear bool
	Value any
}

type prepared struct {
	key    gensettings.Key
	def    gensettings.Definition
	clear  bool
	typed  any
	raw    []byte
	sealed secret.Secret
}

// Validate checks requested changes without writing: unknown keys are
// validation_failed, environment-locked keys setting_locked (409), values
// outside the catalog type or bounds setting_invalid (422). Pointers are
// /values/<key>.
func (s *Service) Validate(changes map[string]Change) error {
	_, err := s.prepare(changes)
	return err
}

func (s *Service) prepare(changes map[string]Change) ([]prepared, error) {
	names := make([]string, 0, len(changes))
	for k := range changes {
		names = append(names, k)
	}
	slices.Sort(names)
	var unknown, locked, invalid []problem.FieldError
	out := make([]prepared, 0, len(names))
	for _, name := range names {
		c := changes[name]
		pointer := "/values/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(name)
		k := gensettings.Key(name)
		d, ok := gensettings.Describe(k)
		if !ok {
			unknown = append(unknown, problem.Field(pointer, apierrors.ValidationFailed))
			continue
		}
		_, envLocked := s.env[k]
		if envLocked || !s.envSecret[k].IsZero() {
			locked = append(locked, problem.Field(pointer, apierrors.SettingLocked))
			continue
		}
		p := prepared{key: k, def: d, clear: c.Clear}
		if k == gensettings.AppPublicUrl && c.Clear {
			invalid = append(invalid, problem.Field(pointer, apierrors.SettingInvalid))
			continue
		}
		if !c.Clear {
			if d.Secret {
				str, ok := c.Value.(string)
				if !ok || !validText(str, d.MaxLen) {
					invalid = append(invalid, problem.Field(pointer, apierrors.SettingInvalid))
					continue
				}
				// An empty secret clears it: a stored empty password
				// would only look configured.
				p.clear = str == ""
				p.sealed = s.observed(secret.New(str))
			} else {
				typed, ok := fromJSON(d, c.Value)
				if !ok || !valid(d, typed) {
					invalid = append(invalid, problem.Field(pointer, apierrors.SettingInvalid))
					continue
				}
				if k == gensettings.AppPublicUrl {
					u, err := parsePublicURL(typed.(string), false)
					if err != nil {
						return nil, err
					}
					typed = u.String()
				}
				raw, err := json.Marshal(typed)
				if err != nil {
					return nil, err
				}
				p.typed, p.raw = typed, raw
			}
		}
		out = append(out, p)
	}
	switch {
	case len(unknown) > 0:
		return nil, problem.Validation(unknown...)
	case len(locked) > 0:
		return nil, &problem.Error{Code: apierrors.SettingLocked, Detail: "The setting is locked by the environment.", Fields: locked}
	case len(invalid) > 0:
		return nil, &problem.Error{Code: apierrors.SettingInvalid, Fields: invalid}
	}
	return out, nil
}

// Update applies changes in one transaction and records
// admin:settings.update with the names of the keys whose stored value
// changed, never their values (D3, D20), and an event for every outside service
// it turns on or off (SPEC-0010 OI-7). base carries the actor, IP and
// user agent of the event; its actor ID is stored as updated_by. It returns
// the new list.
func (s *Service) Update(ctx context.Context, base genactivity.Event, changes map[string]Change) ([]Value, error) {
	by := ""
	if base.Actor.Kind == genactivity.UserActor {
		by = base.Actor.ID
	}
	return s.UpdateBy(ctx, base, by, changes)
}

// UpdateBy is Update with the user stored as updated_by given separately:
// an API-key request records the key as the event's actor (SPEC-0009 D18)
// while the setting row names the key's user; "" stores none.
func (s *Service) UpdateBy(ctx context.Context, base genactivity.Event, by string, changes map[string]Change) ([]Value, error) {
	list, err := s.prepare(changes)
	if err != nil {
		return nil, err
	}
	if len(list) > 0 {
		if err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error { return s.apply(ctx, tx, &base, by, list) }); err != nil {
			return nil, err
		}
		keys := make([]string, len(list))
		for i, p := range list {
			keys[i] = string(p.key)
		}
		slices.Sort(keys)
		s.notifyCommitted(keys)
	}
	return s.List(ctx, nil)
}

func (s *Service) apply(ctx context.Context, tx pgx.Tx, base *genactivity.Event, updatedBy string, list []prepared) error {
	if fn := s.beforeChange.Load(); fn != nil {
		values := map[gensettings.Key]any{}
		for _, p := range list {
			if !p.clear && !p.def.Secret {
				values[p.key] = p.typed
			}
		}
		if err := (*fn)(ctx, tx, base, values); err != nil {
			return err
		}
	}
	q := store.New(tx)
	names := make([]string, len(list))
	for i, p := range list {
		names[i] = string(p.key)
	}
	rows, err := q.LockSettings(ctx, lockedWith(names))
	if err != nil {
		return fmt.Errorf("settings: lock: %w", err)
	}
	old := map[string]store.LockSettingsRow{}
	for _, r := range rows {
		old[r.Key] = r
	}
	now := s.clock.Now()
	var by *string
	if updatedBy != "" {
		by = &updatedBy
	}
	changed, switches := []string{}, []genactivity.Event{}
	for _, p := range list {
		prev, had := old[string(p.key)]
		switch {
		case p.clear:
			if !had {
				continue
			}
			if _, err := q.DeleteSetting(ctx, string(p.key)); err != nil {
				return fmt.Errorf("settings: delete: %w", err)
			}
		case p.def.Secret:
			sealed, err := keys.Seal(s.master, identity(p.key), p.sealed)
			if err != nil {
				return fmt.Errorf("settings: seal: %w", err)
			}
			if err := q.UpsertSettingSecret(ctx, store.UpsertSettingSecretParams{Key: string(p.key), Ciphertext: sealed, Now: now, UpdatedBy: by}); err != nil {
				return fmt.Errorf("settings: store: %w", err)
			}
		default:
			if had && prev.Value != nil {
				if typed, ok := decodeStored(p.def, prev.Value); ok && typed == p.typed {
					continue
				}
			}
			if err := q.UpsertSettingValue(ctx, store.UpsertSettingValueParams{Key: string(p.key), Value: p.raw, Now: now, UpdatedBy: by}); err != nil {
				return fmt.Errorf("settings: store: %w", err)
			}
		}
		changed = append(changed, string(p.key))
		switches = append(switches, switchEvents(p, prev.Value)...)
	}
	if len(changed) == 0 {
		return nil
	}
	if err := s.checkConfigured(ctx, tx, changed); err != nil {
		return err
	}
	if err := s.checkTargets(ctx, tx, changed); err != nil {
		return err
	}
	if fn := s.onChange.Load(); fn != nil {
		if err := (*fn)(ctx, tx, changed); err != nil {
			return fmt.Errorf("settings: on change: %w", err)
		}
	}
	if s.recorder == nil || base == nil {
		return nil
	}
	props, err := activity.Properties(genactivity.AdminSettingsUpdateProperties{Changed: changed})
	if err != nil {
		return err
	}
	for _, e := range append([]genactivity.Event{{Name: genactivity.AdminSettingsUpdate, Properties: props}}, switches...) {
		ev := *base
		ev.Name, ev.Properties = e.Name, e.Properties
		if err := s.recorder.Record(ctx, tx, ev); err != nil {
			return err
		}
	}
	return nil
}

// ApplyInTx validates and writes changes inside the caller's transaction tx
// without recording admin:settings.update: the setup wizard's language and
// instance steps write app.default_locale and app.name as part of the setup,
// which records nothing before its completion (SPEC-0012 D45(6), D47(5)).
// The change hook runs as for Update. It returns the keys of the changes;
// the caller passes them to Committed after tx commits.
func (s *Service) ApplyInTx(ctx context.Context, tx pgx.Tx, changes map[string]Change) ([]string, error) {
	list, err := s.prepare(changes)
	if err != nil {
		return nil, err
	}
	if err := s.apply(ctx, tx, nil, "", list); err != nil {
		return nil, err
	}
	keys := make([]string, len(list))
	for i, p := range list {
		keys[i] = string(p.key)
	}
	slices.Sort(keys)
	return keys, nil
}

// Committed notifies the commit listeners of keys written by ApplyInTx once
// the caller's transaction committed.
func (s *Service) Committed(keys []string) {
	if len(keys) > 0 {
		s.notifyCommitted(keys)
	}
}

// SyncEnvironment stores the environment value of activity.retention_days
// in platform.settings at startup: activity.drop_partitions_before reads the
// retention from the database itself (D55), so an environment lock must
// reach it. Reads still report the key as environment-locked.
func (s *Service) SyncEnvironment(ctx context.Context) error {
	v, ok := s.env[gensettings.ActivityRetentionDays]
	if !ok {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := store.New(s.pool).UpsertSettingValue(ctx, store.UpsertSettingValueParams{Key: string(gensettings.ActivityRetentionDays), Value: raw, Now: s.clock.Now()}); err != nil {
		return fmt.Errorf("settings: sync environment: %w", err)
	}
	return nil
}
