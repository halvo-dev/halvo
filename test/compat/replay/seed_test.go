package replay_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/compat"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/test/compat/record"
)

// The recorder changes the database of the original panel and runs commands
// in its container (record.Op). Each kind of that is a native action here. One
// that has none fails, so a new step of the recorder cannot get lost.

type operation struct {
	SQL     string         `json:"sql"`
	Params  []any          `json:"params"`
	Artisan string         `json:"artisan"`
	Args    map[string]any `json:"args"`
	Env     string         `json:"env"`
	Value   string         `json:"value"`
}

// text is a parameter as text.
func (o operation) text(i int) string { return fmt.Sprint(o.Params[i]) }

// columns are the values of an insert by their column.
func (o operation) columns() map[string]any {
	list, _, _ := strings.Cut(o.SQL[strings.Index(o.SQL, "(")+1:], ")")
	_, values, _ := strings.Cut(o.SQL, "values (")
	out, next := map[string]any{}, 0
	names := strings.Split(list, ", ")
	for i, v := range splitValues(values) {
		if v == "?" {
			out[names[i]] = o.Params[next]
			next++
			continue
		}
		out[names[i]] = strings.Trim(v, "'")
	}
	return out
}

// splitValues splits "?, 'a, b', NOW())" at the commas outside of quotes.
func splitValues(values string) []string {
	quoted, last := false, 0
	var out []string
	for i, c := range values {
		switch {
		case c == '\'':
			quoted = !quoted
		case !quoted && c == '(':
			quoted = false
		case !quoted && c == ',':
			out = append(out, strings.TrimSpace(values[last:i]))
			last = i + 1
		}
	}
	return append(out, strings.TrimSpace(strings.TrimSuffix(values[last:], ")")))
}

// hook answers as stack/hook.php of the recorder.
func (w *world) hook(r *http.Request) (*http.Response, error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	var list []operation
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&list); err != nil {
		return nil, err
	}
	results := make([]any, len(list))
	for i, op := range list {
		if results[i], err = w.perform(op); err != nil {
			return nil, fmt.Errorf("%s%s%s: %w", op.SQL, op.Artisan, op.Env, explain(err))
		}
	}
	if !w.away {
		if err := w.ids.Sync(r.Context()); err != nil {
			return nil, err
		}
	}
	if data, err = json.Marshal(results); err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
}

// statements are the ones of the recorder by their beginning.
var statements = map[string]func(*world, operation) (any, error){
	"select id from users": func(w *world, op operation) (any, error) {
		n, err := w.number(identity.User, w.users[op.text(0)].ID)
		return []any{map[string]any{"id": n}}, err
	},
	"update users set external_id = 'crm-1001'": func(w *world, _ operation) (any, error) {
		return nil, w.exec(`UPDATE auth.users SET external_id = 'crm-1001' WHERE username = 'owner'`)
	},
	"update users set use_totp":       (*world).secondFactor,
	"update users set mfa_app_secret": (*world).secondFactor,
	"insert into api_keys":            (*world).insertKey,
	"insert into nests": func(w *world, op operation) (any, error) {
		return w.number(identity.Nest, fmt.Sprint(op.columns()["name"]))
	},
	"insert into eggs":          (*world).insertEgg,
	"insert into egg_variables": (*world).insertVariable,
	"insert into database_hosts": func(w *world, op operation) (any, error) {
		in := databases.HostInput{Name: "Main", Host: "db.example.com", Port: 3306, AdminUser: "dbhost", Password: secret.New("FixturePassword"), AllowPrivate: true}
		host, err := w.App.Databases.SaveHost(context.Background(), paneltest.Subject(w.admin), "", in)
		if err != nil {
			return nil, err
		}
		if _, err := w.App.Backups.SaveTarget(context.Background(), paneltest.Subject(w.admin), "", backups.TargetInput{Name: "local", Kind: openapi.NodeLocal, IsDefault: true}); err != nil {
			return nil, err
		}
		return w.number(identity.DatabaseHost, host.ID)
	},
	"insert into roles (name, guard_name, created_at, updated_at) values ('Moderator'": func(w *world, _ operation) (any, error) {
		// The first role of Pelican stands for the root admin. Halvo has none
		// that does, so here it is one like any other.
		if _, err := w.role("Root Admin"); err != nil {
			return nil, err
		}
		return w.role("Moderator")
	},
	"insert into roles (name, guard_name, created_at, updated_at) values ('Everything'": func(w *world, _ operation) (any, error) {
		return w.role("Everything")
	},
	"insert into permissions": func(w *world, op operation) (any, error) {
		id, err := w.column(`SELECT id FROM authz.roles WHERE name = 'Everything'`)
		if err != nil {
			return nil, err
		}
		list := []string{}
		for _, p := range compat.RolePermissions() {
			if slices.Contains(op.Params, any(p.Name)) {
				list = append(list, texts(p.Native)...)
			}
		}
		slices.Sort(list)
		list = slices.Compact(list)
		_, err = w.App.Roles.Update(context.Background(), paneltest.Subject(w.admin), id[0], authz.RoleInput{Permissions: &list})
		return nil, err
	},
	"insert into role_has_permissions": nothing,

	// The fourth server moves to the second node.
	"update allocations set server_id = null where server_id = ?": func(w *world, op operation) (any, error) {
		server, err := w.native(identity.Server, op.Params[0])
		if err != nil {
			return nil, err
		}
		if strings.Contains(op.SQL, "id <> ?") { // what was only held for a case
			kept, err := w.native(identity.Allocation, op.Params[1])
			if err != nil {
				return nil, err
			}
			return nil, w.exec(`UPDATE infra.allocations SET server_id = NULL WHERE server_id = $1 AND id <> $2`, server, kept)
		}
		return nil, nil // with the server itself, below
	},
	"update allocations set server_id = ? where id = ?": nothing,
	"update allocations set server_id = ? where server_id is null and node_id = ?": func(w *world, op operation) (any, error) {
		server, err := w.native(identity.Server, op.Params[0])
		node, err2 := w.native(identity.Node, op.Params[1])
		return nil, errors.Join(err, err2, w.exec(`UPDATE infra.allocations SET server_id = $1 WHERE server_id IS NULL AND node_id = $2`, server, node))
	},
	"update servers set node_id = ?, allocation_id = ? where id = ?": func(w *world, op operation) (any, error) {
		node, err := w.native(identity.Node, op.Params[0])
		allocation, err2 := w.native(identity.Allocation, op.Params[1])
		server, err3 := w.native(identity.Server, op.Params[2])
		if err := errors.Join(err, err2, err3); err != nil {
			return nil, err
		}
		return nil, db.InTx(context.Background(), w.Pool, func(tx pgx.Tx) error {
			for _, step := range []struct {
				query string
				args  []any
			}{
				{`SET CONSTRAINTS ALL DEFERRED`, nil},
				{`UPDATE infra.allocations SET server_id = $1 WHERE id = $2`, []any{server, allocation}},
				{`UPDATE servers.servers SET node_id = $2, primary_allocation_id = $3 WHERE id = $1`, []any{server, node, allocation}},
				{`UPDATE infra.allocations SET server_id = NULL WHERE server_id = $1 AND id <> $2`, []any{server, allocation}},
			} {
				if _, err := tx.Exec(context.Background(), step.query, step.args...); err != nil {
					return fmt.Errorf("%s: %w", step.query, err)
				}
			}
			return nil
		})
	},

	// Every request of the replay has its own second already.
	"update activity_logs a join": nothing,
	"update servers set database_limit": func(w *world, op operation) (any, error) {
		server, err := w.native(identity.Server, op.Params[0])
		n := regexp.MustCompile(`\d+`).FindAllString(op.SQL, 3)
		return nil, errors.Join(err, w.exec(`UPDATE servers.servers SET database_limit = $2::int, backup_limit = $3::int, allocation_limit = $4::int WHERE id = $1`, server, n[0], n[1], n[2]))
	},
	"update backups set created_at": func(w *world, _ operation) (any, error) {
		return nil, w.exec(`UPDATE backups.backups SET created_at = created_at - interval '1 day'`)
	},
	"update servers set status = ? where id = ?": func(w *world, op operation) (any, error) {
		server, err := w.native(identity.Server, op.Params[1])
		if err != nil {
			return nil, err
		}
		install, restore := "succeeded", new("running")
		switch op.Params[0] {
		case "installing":
			install, restore = "running", nil
		case "install_failed":
			install, restore = "failed", nil
		case "restoring_backup":
		case nil:
			restore = nil
		default:
			return nil, fmt.Errorf("unknown status %v", op.Params[0])
		}
		return nil, w.exec(`UPDATE servers.servers SET install_state = $2, restore_state = $3, install_error_code = CASE $2 WHEN 'failed' THEN 'install_failed' END WHERE id = $1`, server, install, restore)
	},
	"insert into server_transfers": func(w *world, op operation) (any, error) {
		server, err := w.native(identity.Server, op.Params[0])
		target, err2 := w.native(identity.Node, op.Params[2])
		return nil, errors.Join(err, err2, w.exec(`INSERT INTO servers.transfers (id, server_id, source_node_id, target_node_id, state, take_node_local_repository, start_on_completion, created_at)
 SELECT 'trf_01m834d12we2e8b2v8d8353hcz', id, node_id, $2, 'streaming', false, false, $3 FROM servers.servers WHERE id = $1`, server, target, w.Clock.Now()))
	},
	"update server_transfers set successful = 0": func(w *world, _ operation) (any, error) {
		return nil, w.exec(`UPDATE servers.transfers SET state = 'failed', finished_at = $1 WHERE finished_at IS NULL`, w.Clock.Now())
	},
	"update nodes set maintenance_mode = 0": func(w *world, _ operation) (any, error) {
		return nil, w.exec(`UPDATE infra.nodes SET maintenance_mode = false`)
	},
	// The recorder stands in for the second node while its name is that of the
	// recorder.
	"update nodes set fqdn = ? where id = ?": func(w *world, op operation) (any, error) {
		id, err := w.native(identity.Node, op.Params[1])
		if err != nil {
			return nil, err
		}
		n, err := w.node(id)
		if err != nil {
			return nil, err
		}
		n.silent = !strings.HasPrefix(op.text(0), "target.")
		return nil, n.beat()
	},

	"insert into settings (`key`, value) values ('settings::pterodactyl:auth:2fa_required'": func(w *world, _ operation) (any, error) {
		return nil, w.set("auth.mfa_required", settings.Change{Value: "all"})
	},
	"delete from settings where `key` = 'settings::pterodactyl:auth:2fa_required'": func(w *world, _ operation) (any, error) {
		return nil, w.set("auth.mfa_required", settings.Change{Clear: true})
	},
	"rename table nodes to nodes_away": func(w *world, _ operation) (any, error) {
		w.away = true
		return nil, w.exec(`ALTER TABLE infra.nodes RENAME TO nodes_away`)
	},
	"rename table nodes_away to nodes": func(w *world, _ operation) (any, error) {
		w.away = false
		return nil, w.exec(`ALTER TABLE infra.nodes_away RENAME TO nodes`)
	},
}

func nothing(*world, operation) (any, error) { return nil, nil }

func (w *world) perform(op operation) (any, error) {
	marker := filepath.Join(w.App.Updates.Paths.PublicDir, updates.MaintenanceFile)
	done := map[string]any{"code": 0}
	switch op.Artisan {
	case "cache:clear": // the limits are in the cache of the original panels
		return done, errors.Join(w.exec(`DELETE FROM platform.rate_counters`), w.exec(`DELETE FROM platform.rate_buckets`))
	case "p:user:make":
		return done, w.makeUser(op)
	case "down":
		return done, os.WriteFile(marker, nil, 0o600)
	case "up":
		return done, os.Remove(marker)
	}
	if op.Env == "APP_2FA_REQUIRED" {
		return nil, w.set("auth.mfa_required", map[bool]settings.Change{true: {Value: "all"}, false: {Clear: true}}[op.Value == "2"])
	}
	// The longest beginning: one statement can be the beginning of another.
	for _, beginning := range slices.SortedFunc(maps.Keys(statements), func(a, b string) int { return len(b) - len(a) }) {
		if op.SQL != "" && strings.HasPrefix(op.SQL, beginning) {
			return statements[beginning](w, op)
		}
	}
	return nil, errors.New("the replay does not know this operation of the recorder")
}

func (w *world) set(key string, change settings.Change) error {
	ctx := context.Background()
	_, err := w.App.Settings.Update(ctx, activity.Origin(ctx, paneltest.Subject(w.admin)), map[string]settings.Change{key: change})
	return err
}

func (w *world) makeUser(op operation) error {
	name, root := fmt.Sprint(op.Args["--username"]), fmt.Sprint(op.Args["--admin"]) == "1"
	u := paneltest.User{Username: name, Email: fmt.Sprint(op.Args["--email"]), Password: fmt.Sprint(op.Args["--password"]), Root: root}
	created, err := w.App.Auth.CreateUser(context.Background(), u.Username, u.Email, secret.New(u.Password), root)
	if err != nil {
		return err
	}
	u.ID = created.ID
	w.users[name] = u
	if root {
		w.admin = u
	}
	return w.exec(`UPDATE auth.users SET first_name = $2, last_name = $3 WHERE id = $1`, u.ID, textOf(op.Args["--name-first"]), textOf(op.Args["--name-last"]))
}

// textOf is the text of a value, empty without one: Pelican has no names.
func textOf(v any) string {
	s, _ := v.(string)
	return s
}

func (w *world) secondFactor(operation) (any, error) {
	w.second = "totp"
	return nil, nil
}

// insertKey makes the key that the recorder is going to use under the name in
// its text. Its owner makes it in a session, as every key of Halvo.
func (w *world) insertKey(op operation) (any, error) {
	in := op.columns()
	number, name := in["user_id"], fmt.Sprint(in["identifier"])
	id, err := w.native(identity.User, number)
	if err != nil {
		return nil, err
	}
	var owner paneltest.User
	for _, u := range w.users {
		if u.ID == id {
			owner = u
		}
	}
	body := map[string]any{"description": in["memo"], "format": w.dialect.String()}
	if allowed := fmt.Sprint(in["allowed_ips"]); allowed != "[]" {
		body["allowed_ips"] = json.RawMessage(allowed)
	}
	path := "/api/client/account/api-keys"
	if fmt.Sprint(in["key_type"]) == "2" {
		path, body["scopes"] = "/api/application/api-keys", w.scopes(in)
	}
	res := w.Do(paneltest.Request{Method: http.MethodPost, Path: path, Cookie: w.SudoLogin(owner), Body: body})
	if res.Status != http.StatusCreated {
		return nil, fmt.Errorf("the key %s: %d %s", name, res.Status, res.Body)
	}
	var created struct{ Key string }
	if err := json.Unmarshal(res.Body, &created); err != nil {
		return nil, err
	}
	w.runner.Vars["key_"+name] = created.Key
	if name == "client_burst" { // the last one
		return nil, w.exec(`INSERT INTO auth.email_mfa (user_id, created_at) VALUES ($1, $2)`, w.users[w.second].ID, w.Clock.Now())
	}
	return nil, nil
}

// scopes are the native ones of the levels that a key has for the resources:
// 1 is read, 2 write and 3 both.
func (w *world) scopes(in map[string]any) []string {
	levels := map[string]any{}
	if list, ok := in["permissions"].(map[string]any); ok {
		levels, _ = list["json"].(map[string]any)
	}
	out := []string{}
	for _, r := range compat.Resources() {
		level := 0
		if w.dialect == record.Pelican {
			level = number(levels[r.Pelican])
		} else {
			for _, name := range r.Pterodactyl {
				level |= number(in["r_"+name])
			}
		}
		if level&1 != 0 {
			out = append(out, texts(r.Read)...)
		}
		if level&2 != 0 {
			out = append(out, texts(r.Write)...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func number(v any) int {
	n, _ := json.Number(fmt.Sprint(v)).Int64()
	return int(n)
}

func texts(list []permissions.Permission) []string {
	out := []string{}
	for _, p := range list {
		out = append(out, string(p))
	}
	return out
}

func (w *world) role(name string) (int64, error) {
	// Halvo has no role without a permission.
	list := []string{string(permissions.AdminServersRead)}
	role, err := w.App.Roles.Create(context.Background(), paneltest.Subject(w.admin), authz.RoleInput{Name: &name, Permissions: &list})
	if err != nil {
		return 0, err
	}
	return w.number(identity.Role, role.ID)
}

// insertEgg imports the egg as the file that the original panel exports. Its
// tag is the nest.
func (w *world) insertEgg(op operation) (any, error) {
	in := op.columns()
	var tags []string
	startup := in["startup"]
	if w.dialect == record.Pelican {
		var commands map[string]string
		if err := errors.Join(json.Unmarshal([]byte(fmt.Sprint(in["tags"])), &tags), json.Unmarshal([]byte(fmt.Sprint(in["startup_commands"])), &commands)); err != nil {
			return nil, err
		}
		startup = commands["Default"]
	} else {
		tag, err := w.native(identity.Nest, in["nest_id"])
		if err != nil {
			return nil, err
		}
		tags = []string{tag}
	}
	variables := variablesOf(w.dialect, fmt.Sprint(in["uuid"]))
	raw := func(column string) json.RawMessage { return json.RawMessage(fmt.Sprint(in[column])) }
	file, err := json.Marshal(map[string]any{
		"meta": map[string]any{"version": "PTDL_v2", "update_url": nil}, "exported_at": "2026-12-27T00:00:00+00:00", "name": in["name"], "author": in["author"], "description": in["description"],
		"features": raw("features"), "docker_images": raw("docker_images"), "file_denylist": raw("file_denylist"), "startup": startup,
		"config":  map[string]any{"files": in["config_files"], "startup": in["config_startup"], "logs": in["config_logs"], "stop": in["config_stop"]},
		"scripts": map[string]any{"installation": map[string]any{"script": in["script_install"], "container": in["script_container"], "entrypoint": in["script_entry"]}}, "variables": variables,
	})
	if err != nil {
		return nil, err
	}
	ctx, admin := context.Background(), paneltest.Subject(w.admin)
	preview, err := w.App.Eggs.ImportContent(ctx, admin, file)
	if err != nil {
		return nil, err
	}
	if preview.ErrorCount > 0 {
		return nil, fmt.Errorf("the egg is refused: %+v", preview.Issues)
	}
	saved, _, err := w.App.Eggs.Confirm(ctx, admin, preview.ID, eggs.ConfirmInput{})
	if err != nil {
		return nil, err
	}
	w.eggs = append(w.eggs, saved.ID)
	if err := w.changeEgg(saved.ID, func(d *format.Definition) { d.Tags = tags }); err != nil {
		return nil, err
	}
	// Before the panel does it on its own: in the order of the recorded ones.
	for _, v := range variables {
		if _, err := w.number(identity.EggVariable, saved.ID+"/"+fmt.Sprint(v["env_variable"])); err != nil {
			return nil, err
		}
	}
	return w.number(identity.Egg, saved.ID)
}

// variablesOf are the variables that the recorder adds to an egg afterwards.
// Halvo refuses a start command with one that the egg does not have.
func variablesOf(d record.Dialect, uuid string) []map[string]any {
	out := []map[string]any{}
	for _, s := range record.Seed(d) {
		this := false
		for _, op := range s.Hook {
			switch {
			case strings.HasPrefix(op.SQL, "insert into eggs"):
				this = op.Params[0] == uuid
			case this && strings.HasPrefix(op.SQL, "insert into egg_variables"):
				v := operation{SQL: op.SQL, Params: op.Params}.columns()
				out = append(out, map[string]any{"name": v["name"], "description": v["description"], "env_variable": v["env_variable"], "default_value": v["default_value"],
					"user_viewable": true, "user_editable": v["user_editable"] == 1, "rules": "required|string|max:20", "field_type": "text"})
			}
		}
	}
	return out
}

func (w *world) insertVariable(op operation) (any, error) {
	in := op.columns()
	id, err := w.native(identity.Egg, in["egg_id"])
	if err != nil {
		return nil, err
	}
	return w.number(identity.EggVariable, id+"/"+fmt.Sprint(in["env_variable"]))
}

func (w *world) changeEgg(id string, change func(*format.Definition)) error {
	ctx, admin := context.Background(), paneltest.Subject(w.admin)
	egg, err := w.App.Eggs.Get(ctx, admin, id)
	if err != nil {
		return err
	}
	definition := egg.Definition
	change(&definition)
	_, err = w.App.Eggs.Update(ctx, admin, id, egg.Version, definition)
	return err
}

// repositories gives every server a place for its backups that is ready.
func (w *world) repositories() error {
	list, err := w.column(`SELECT id FROM servers.servers s WHERE deletion_state IS NULL AND provisioning = 'ready' AND EXISTS (SELECT 1 FROM backups.targets)
 AND NOT EXISTS (SELECT 1 FROM backups.repositories r WHERE r.server_id = s.id) ORDER BY id`)
	if err != nil {
		return err
	}
	ctx := context.Background()
	for _, server := range list {
		if err := db.InTx(ctx, w.Pool, func(tx pgx.Tx) error {
			r, err := w.App.Backups.EnsureRepositoryTx(ctx, tx, server)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE backups.repositories SET state = 'ready', credential_ready = true WHERE id = $1`, r.ID); err != nil {
				return err
			}
			// It counts as created: the job that creates it would hold it.
			_, err = tx.Exec(ctx, `DELETE FROM river_job WHERE args->>'repository_id' = $1`, r.ID)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}
