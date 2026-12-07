// Package profile builds the plaintext of the panel profile (SPEC-0006 D117,
// ADR-0042 point 1): settings, roles, eggs, schedules and users, never a
// secret. The backups package encrypts it (D116) and writes it to every
// backup target (D118, D119); v1 has no import, export or restore.
//
// The builder reads an explicit allowlist of columns. Credentials live in
// columns and tables it never selects (password hashes, factors, keys,
// sessions, tokens, target credentials, server variables, recovery data),
// and secret settings are dropped by the settings catalog's secret flag
// before their value is read.
package profile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/recovery"
)

// Setting is one non-secret stored setting; ValueJSON is compact JSON text.
type Setting struct {
	Key       string `json:"key"`
	ValueJSON string `json:"value_json"`
}

// Role is an admin role (SPEC-0010) with its permissions.
type Role struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Permissions []string  `json:"permissions"`
	NodeIDs     *[]string `json:"node_ids"`
}

// Egg carries the stored canonical halvo.egg/v1 document.
type Egg struct {
	ID              string  `json:"id"`
	Version         int64   `json:"version"`
	DefinitionJSON  string  `json:"definition_json"`
	SourceFormat    *string `json:"source_format"`
	SourceUUID      *string `json:"source_uuid"`
	SourceUpdateURL *string `json:"source_update_url"`
}

// Task is one schedule step; PayloadJSON is compact JSON text.
type Task struct {
	Sequence          int64  `json:"sequence"`
	Action            string `json:"action"`
	PayloadJSON       string `json:"payload_json"`
	OffsetSeconds     int64  `json:"offset_seconds"`
	ContinueOnFailure bool   `json:"continue_on_failure"`
}

// Schedule is a server schedule with its tasks.
type Schedule struct {
	ID              string `json:"id"`
	ServerID        string `json:"server_id"`
	Name            string `json:"name"`
	Cron            string `json:"cron"`
	Timezone        string `json:"timezone"`
	Active          bool   `json:"active"`
	OnlyWhenOnline  bool   `json:"only_when_online"`
	AuthorityUserID string `json:"authority_user_id"`
	Tasks           []Task `json:"tasks"`
}

// User is an account without any credential: name, e-mail and roles.
type User struct {
	ID        string   `json:"id"`
	Username  string   `json:"username"`
	Email     string   `json:"email"`
	RootAdmin bool     `json:"root_admin"`
	RoleIDs   []string `json:"role_ids"`
}

// Sections is everything the profile carries; its digest drives D119's
// debounce (created_at is deliberately not part of it).
type Sections struct {
	Settings  []Setting  `json:"settings"`
	Roles     []Role     `json:"roles"`
	Eggs      []Egg      `json:"eggs"`
	Schedules []Schedule `json:"schedules"`
	Users     []User     `json:"users"`
}

// content is the halvo.panel-profile-content/v1 document in the schema's
// member order.
type content struct {
	Format         string     `json:"format"`
	ProfileVersion int64      `json:"profile_version"`
	InstanceID     string     `json:"instance_id"`
	CreatedAt      string     `json:"created_at"`
	HalvoVersion   string     `json:"halvo_version"`
	Settings       []Setting  `json:"settings"`
	Roles          []Role     `json:"roles"`
	Eggs           []Egg      `json:"eggs"`
	Schedules      []Schedule `json:"schedules"`
	Users          []User     `json:"users"`
}

// Read collects the sections from the panel database in one snapshot (the
// caller passes a repeatable-read transaction or a pool). Every list is
// ordered by ID so equal panels give equal digests.
func Read(ctx context.Context, q db.DBTX) (Sections, error) {
	var s Sections
	var err error
	if s.Settings, err = readSettings(ctx, q); err != nil {
		return s, fmt.Errorf("profile: settings: %w", err)
	}
	if s.Roles, err = readRoles(ctx, q); err != nil {
		return s, fmt.Errorf("profile: roles: %w", err)
	}
	if s.Eggs, err = readEggs(ctx, q); err != nil {
		return s, fmt.Errorf("profile: eggs: %w", err)
	}
	if s.Schedules, err = readSchedules(ctx, q); err != nil {
		return s, fmt.Errorf("profile: schedules: %w", err)
	}
	if s.Users, err = readUsers(ctx, q); err != nil {
		return s, fmt.Errorf("profile: users: %w", err)
	}
	return s, nil
}

// Digest is the SHA-256 of the sections' JSON (D119).
func (s Sections) Digest() ([32]byte, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(b), nil
}

// Plaintext renders the D117 document and validates it against the closed
// v1 schema. A profile above 8 MiB is refused with recovery.ErrProfileTooLarge
// before anything is encrypted.
func Plaintext(s Sections, instanceID string, created time.Time, halvoVersion string) ([]byte, error) {
	c := content{Format: recovery.ProfileContentFormat, ProfileVersion: recovery.ProfileVersion, InstanceID: instanceID,
		CreatedAt: recovery.ProfileTime(created), HalvoVersion: halvoVersion,
		Settings: s.Settings, Roles: s.Roles, Eggs: s.Eggs, Schedules: s.Schedules, Users: s.Users}
	b, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	if len(b) > recovery.MaxProfilePlaintext {
		return nil, recovery.ErrProfileTooLarge
	}
	if err := recovery.CheckProfileContent(b); err != nil {
		return nil, fmt.Errorf("profile: plaintext does not match the v1 schema: %w", err)
	}
	return b, nil
}

func compactJSON(raw []byte) (string, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func readSettings(ctx context.Context, q db.DBTX) ([]Setting, error) {
	// Only rows with a plain value: a secret setting is stored as
	// ciphertext (value IS NULL) and its column is never selected.
	rows, err := q.Query(ctx, `SELECT key, value::text FROM platform.settings WHERE value IS NOT NULL ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Setting{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		def, ok := gensettings.Describe(gensettings.Key(key))
		if !ok || def.Secret {
			continue // unknown keys and secrets never enter a profile
		}
		compact, err := compactJSON([]byte(value))
		if err != nil {
			return nil, err
		}
		out = append(out, Setting{Key: key, ValueJSON: compact})
	}
	return out, rows.Err()
}

func readRoles(ctx context.Context, q db.DBTX) ([]Role, error) {
	rows, err := q.Query(ctx, `SELECT id, name, description, permissions, node_ids FROM authz.roles ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Role{}
	for rows.Next() {
		var r Role
		var nodes []string
		if err := rows.Scan(&r.ID, &r.Name, &r.Description, &r.Permissions, &nodes); err != nil {
			return nil, err
		}
		if nodes != nil {
			r.NodeIDs = &nodes
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func readEggs(ctx context.Context, q db.DBTX) ([]Egg, error) {
	rows, err := q.Query(ctx, `SELECT id, version, definition::text, source_format, source_uuid, source_update_url FROM eggs.eggs ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Egg{}
	for rows.Next() {
		var e Egg
		var def string
		if err := rows.Scan(&e.ID, &e.Version, &def, &e.SourceFormat, &e.SourceUUID, &e.SourceUpdateURL); err != nil {
			return nil, err
		}
		// jsonb renders with spaces and its own key order; the profile
		// carries the canonical halvo.egg/v1 form (D117).
		d, err := format.ParseCanonical([]byte(def))
		if err != nil {
			return nil, fmt.Errorf("egg %s: %w", e.ID, err)
		}
		canonical, err := format.Canonical(d)
		if err != nil {
			return nil, err
		}
		e.DefinitionJSON = string(canonical)
		out = append(out, e)
	}
	return out, rows.Err()
}

func readSchedules(ctx context.Context, q db.DBTX) ([]Schedule, error) {
	rows, err := q.Query(ctx, `SELECT id, server_id, name, cron, timezone, active, only_when_online, authority_user_id FROM schedules.schedules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	out := []Schedule{}
	index := map[string]int{}
	for rows.Next() {
		var s Schedule
		if err := rows.Scan(&s.ID, &s.ServerID, &s.Name, &s.Cron, &s.Timezone, &s.Active, &s.OnlyWhenOnline, &s.AuthorityUserID); err != nil {
			rows.Close()
			return nil, err
		}
		s.Tasks = []Task{}
		index[s.ID] = len(out)
		out = append(out, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = q.Query(ctx, `SELECT schedule_id, sequence, action, payload::text, offset_seconds, continue_on_failure FROM schedules.tasks ORDER BY schedule_id, sequence`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, payload string
		var t Task
		if err := rows.Scan(&id, &t.Sequence, &t.Action, &payload, &t.OffsetSeconds, &t.ContinueOnFailure); err != nil {
			return nil, err
		}
		i, ok := index[id]
		if !ok {
			continue // a schedule created after the first query
		}
		if t.PayloadJSON, err = compactJSON([]byte(payload)); err != nil {
			return nil, err
		}
		out[i].Tasks = append(out[i].Tasks, t)
	}
	return out, rows.Err()
}

func readUsers(ctx context.Context, q db.DBTX) ([]User, error) {
	rows, err := q.Query(ctx, `SELECT id, username, email, root_admin FROM auth.users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	out := []User{}
	index := map[string]int{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.RootAdmin); err != nil {
			rows.Close()
			return nil, err
		}
		u.RoleIDs = []string{}
		index[u.ID] = len(out)
		out = append(out, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = q.Query(ctx, `SELECT user_id, role_id FROM authz.user_roles ORDER BY user_id, role_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var user, role string
		if err := rows.Scan(&user, &role); err != nil {
			return nil, err
		}
		if i, ok := index[user]; ok {
			out[i].RoleIDs = append(out[i].RoleIDs, role)
		}
	}
	return out, rows.Err()
}

// IsTooLarge reports a D117 size refusal.
func IsTooLarge(err error) bool { return errors.Is(err, recovery.ErrProfileTooLarge) }
