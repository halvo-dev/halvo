package record

import (
	"net/http"
	"strings"
)

// The data set (RECORDING.md § Seed data set). Every name, address and mail
// address is invented.

// clearLimits empties the panel's cache, which holds the rate limiters.
var clearLimits = Op{Artisan: "cache:clear"}

func sqlOp(stmt string, params ...any) Op { return Op{SQL: stmt, Params: params} }

func (o Op) as(name string) Op { o.Save = name; return o }

// encrypted is a stored credential: Pterodactyl encrypts the serialized
// value, Pelican the plain text.
func encrypted(d Dialect, v any) any {
	if d == Pelican {
		return obj{"encryptString": v}
	}
	return obj{"encrypt": v}
}

// keySpec is one API key of the recording. The key text itself comes from
// the generated secrets of the run.
type keySpec struct {
	name, user, allowed string
	application         bool
	level               map[string]int
}

var keySpecs = []keySpec{
	{name: "app", user: "admin", application: true, level: map[string]int{"*": 3}},
	{name: "app_limited", user: "admin", application: true, level: map[string]int{"users": 1, "servers": 1, "locations": 1}},
	{name: "app_read", user: "admin", application: true, level: map[string]int{"*": 1}},
	{name: "app_ip", user: "admin", application: true, allowed: `["198.51.100.1"]`, level: map[string]int{"*": 3}},
	{name: "client_admin", user: "admin"},
	{name: "client_owner", user: "owner"},
	{name: "client_sub", user: "member"},
	{name: "client_totp", user: "totp"},
	{name: "client_ip", user: "owner", allowed: `["198.51.100.1"]`},
	{name: "client_burst", user: "totp"},
}

// KeyNames lists the keys a run needs, for the generated secrets.
func KeyNames() []string {
	out := make([]string, len(keySpecs))
	for i, k := range keySpecs {
		out[i] = k.name
	}
	return out
}

// KeyPrefix is the prefix of a key in the dialect.
func KeyPrefix(d Dialect, name string) string {
	application := false
	for _, k := range keySpecs {
		if k.name == name {
			application = k.application
		}
	}
	switch {
	case d == Pelican && application:
		return "papp_"
	case d == Pelican:
		return "pacc_"
	case application:
		return "ptla_"
	default:
		return "ptlc_"
	}
}

var pterodactylResources = []string{
	"servers", "nodes", "allocations", "users", "locations", "nests", "eggs", "database_hosts", "server_databases",
}

var pelicanResources = []string{
	"server", "node", "allocation", "user", "egg", "database_host", "server_database", "mount", "role", "webhook", "plugin",
}

func level(k keySpec, resource string) int {
	if l, ok := k.level["*"]; ok {
		return l
	}
	return k.level[resource]
}

func seedKeys(d Dialect) []Op {
	ops := make([]Op, 0, len(keySpecs))
	for _, k := range keySpecs {
		kind := 1
		if k.application {
			kind = 2
		}
		allowed := k.allowed
		if allowed == "" {
			allowed = "[]"
		}
		cols := "user_id, key_type, identifier, token, memo, allowed_ips, created_at, updated_at"
		vals := "?, ?, ?, ?, ?, ?, NOW(), NOW()"
		params := []any{Ref(k.user + "_id"), kind, Ref("keyid_" + k.name), encrypted(d, Ref("keytoken_"+k.name)), "recording " + k.name, allowed}
		if d == Pterodactyl {
			for _, res := range pterodactylResources {
				cols, vals = cols+", r_"+res, vals+", ?"
				params = append(params, level(k, res))
			}
		} else if k.application {
			levels := obj{}
			for _, res := range pelicanResources {
				levels[res] = level(k, res+"s")
			}
			cols, vals = cols+", permissions", vals+", ?"
			params = append(params, obj{"json": levels})
		}
		ops = append(ops, sqlOp("insert into api_keys ("+cols+") values ("+vals+")", params...))
	}
	return ops
}

const (
	gameImage    = "ghcr.io/pterodactyl/yolks:alpine"
	gameImage2   = "ghcr.io/pterodactyl/yolks:debian"
	installImage = "ghcr.io/pterodactyl/installers:alpine"
	startup      = "sh ./serve.sh {{SERVER_PORT}} {{GREETING}}"

	// The invented game server: a shell loop that answers its console. The
	// world file makes a backup take a moment: Pelican loses the result of
	// one that ends before the request that started it.
	installScript = `#!/bin/sh
mkdir -p /mnt/server/logs
cat > /mnt/server/serve.sh <<'EOF'
echo "listening on port $1"
echo "ready"
while read -r line; do
  [ "$line" = stop ] && exit 0
  echo "$2: $line"
done
EOF
printf 'port=0\ngreeting=none\n' > /mnt/server/server.properties
echo "first line" > /mnt/server/logs/latest.log
truncate -s 256M /mnt/server/world.bin
`
	configFiles = `{"server.properties":{"parser":"properties","find":{"port":"{{server.build.default.port}}"}}}`
	configStart = `{"done":"ready"}`
	images      = `{"Alpine":"` + gameImage + `","Debian":"` + gameImage2 + `"}`
)

type eggSpec struct{ key, uuid, nest, name string }

var eggSpecs = []eggSpec{
	{"echo", "11111111-1111-4111-8111-111111111111", "games", "Echo Server"},
	{"relay", "22222222-2222-4222-8222-222222222222", "games", "Relay Server"},
	{"voice", "33333333-3333-4333-8333-333333333333", "voice", "Voice Stub"},
}

func seedEggs(d Dialect) []Op {
	var ops []Op
	if d == Pterodactyl {
		for i, n := range []string{"games", "voice"} {
			ops = append(ops, sqlOp("insert into nests (uuid, author, name, description, created_at, updated_at) values (?, 'author@example.com', ?, ?, NOW(), NOW())",
				[]string{"44444444-4444-4444-8444-444444444444", "55555555-5555-4555-8555-555555555555"}[i], n, "Recorded nest "+n).as("nest_"+n))
		}
	}
	for _, e := range eggSpecs {
		cols := "uuid, author, name, description, features, docker_images, file_denylist, config_files, config_startup, config_logs, config_stop, script_container, script_entry, script_is_privileged, script_install, force_outgoing_ip, created_at, updated_at"
		vals := "?, 'author@example.com', ?, ?, ?, ?, ?, ?, ?, '{}', 'stop', ?, 'ash', 1, ?, 0, NOW(), NOW()"
		params := []any{e.uuid, e.name, "An invented game for the recording.", `["eula"]`, images, `["secret.txt"]`, configFiles, configStart, installImage, installScript}
		if d == Pterodactyl {
			cols, vals = cols+", nest_id, startup", vals+", ?, ?"
			params = append(params, Ref("nest_"+e.nest), startup)
		} else {
			cols, vals = cols+", tags, startup_commands", vals+", ?, ?"
			params = append(params, `["`+e.nest+`"]`, `{"Default":"`+startup+`"}`)
		}
		ops = append(ops, sqlOp("insert into eggs ("+cols+") values ("+vals+")", params...).as("egg_"+e.key))
		for i, v := range [][5]any{
			{"Greeting", "GREETING", "hello", 1, 1},
			{"Build number", "BUILD_NUMBER", "7", 1, 0},
		} {
			rules := any("required|string|max:20")
			cols, vals := "egg_id, name, description, env_variable, default_value, user_viewable, user_editable, rules, created_at, updated_at", "?, ?, ?, ?, ?, ?, ?, ?, NOW(), NOW()"
			params := []any{Ref("egg_" + e.key), v[0], "A variable of the recording.", v[1], v[2], v[3], v[4], rules}
			if d == Pelican {
				cols, vals = cols+", sort", vals+", ?"
				params[7] = `["required","string","max:20"]`
				params = append(params, i+1)
			}
			ops = append(ops, sqlOp("insert into egg_variables ("+cols+") values ("+vals+")", params...))
		}
	}
	return ops
}

func seedUsers(d Dialect) []Op {
	var ops []Op
	for _, u := range []struct {
		name  string
		admin int
	}{{"admin", 1}, {"owner", 0}, {"member", 0}, {"totp", 0}} {
		args := obj{
			"--email": u.name + "@example.com", "--username": u.name, "--password": Ref("user_password"),
			"--admin": u.admin, "--no-interaction": true,
		}
		if d == Pterodactyl {
			args["--name-first"], args["--name-last"] = u.name, "Example"
		}
		ops = append(ops, Op{Artisan: "p:user:make", Args: args},
			sqlOp("select id from users where username = ?", u.name).as(u.name+"_id"))
	}
	ops = append(ops, sqlOp("update users set external_id = 'crm-1001' where username = 'owner'"))
	if d == Pterodactyl {
		return append(ops, sqlOp("update users set use_totp = 1, totp_secret = ?, totp_authenticated_at = NOW() where username = 'totp'", encrypted(d, Ref("totp_secret"))))
	}
	return append(ops, sqlOp("update users set mfa_app_secret = ? where username = 'totp'", encrypted(d, Ref("totp_secret"))))
}

// Seed prepares a fresh panel up to the point where the API can do the rest.
func Seed(d Dialect) []*Step {
	host := []Op{sqlOp("insert into database_hosts (name, host, port, username, password, max_databases, created_at, updated_at) values ('Main', 'db.example.com', 3306, 'dbhost', ?, null, NOW(), NOW())",
		encrypted(d, Ref("db_host_password"))).as("dbhost")}
	if d == Pelican {
		// A role of the web interface: the ones the API creates cannot be
		// used (cases api-created-role).
		host = append(host, sqlOp("insert into roles (name, guard_name, created_at, updated_at) values ('Moderator', 'web', NOW(), NOW())").as("role_web"))
	}
	return []*Step{
		{Method: http.MethodPost, ID: "seed", Hook: seedUsers(d)},
		{Method: http.MethodPost, ID: "seed", Hook: seedKeys(d)},
		{Method: http.MethodPost, ID: "seed", Hook: seedEggs(d)},
		{Method: http.MethodPost, ID: "seed", Hook: host},
	}
}

// roleVerbs and roleExtra are the permissions of a role as the role editor of
// the Pelican panel offered them on 2026-12-27. The API ignores permissions
// in a request, so a role that has any must come from the seed.
var roleVerbs = []string{"viewList", "view", "create", "update", "delete"}

var roleExtra = []string{
	"import egg", "export egg", "view settings", "update settings", "view health", "view activityLog", "seeIps activityLog",
	"view panelLog", "delete panelLog", "viewList plugin", "create plugin", "update plugin", "delete plugin",
}

func roleNames() []string {
	var names []string
	for _, model := range []string{"apiKey", "allocation", "backupHost", "databaseHost", "database", "egg", "mount", "node", "role", "server", "user", "webhook"} {
		for _, verb := range roleVerbs {
			names = append(names, verb+" "+model)
		}
	}
	return append(names, roleExtra...)
}

// seedFullRole makes a role with every permission.
func seedFullRole() []Op {
	names := roleNames()
	params := make([]any, len(names))
	for i, name := range names {
		params[i] = name
	}
	values := strings.TrimSuffix(strings.Repeat("(?, 'web', NOW(), NOW()), ", len(names)), ", ")
	return []Op{
		sqlOp("insert into roles (name, guard_name, created_at, updated_at) values ('Everything', 'web', NOW(), NOW())").as("role_full"),
		sqlOp("insert into permissions (name, guard_name, created_at, updated_at) values "+values, params...),
		sqlOp("insert into role_has_permissions (permission_id, role_id) select id, ? from permissions", Ref("role_full")),
	}
}
