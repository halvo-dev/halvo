package record

import (
	"context"
	"net/http"
	"strings"
)

// Record seeds the panel, records every case and leaves the panel used.
func (r *Runner) Record(ctx context.Context) error {
	steps := append(Seed(r.Dialect), setup(r.Dialect)...)
	if err := r.Run(ctx, steps); err != nil {
		return err
	}
	stop, err := r.serveTarget(ctx)
	if err != nil {
		return err
	}
	defer stop()
	if err := r.StartNode(ctx, "node1", "http://node1."+r.Dialect.String()+".example.com:8080/"); err != nil {
		return err
	}
	return r.Run(ctx, Cases(r.Dialect))
}

// Cases lists every recorded case of a dialect in the order they run in:
// reads first, then changes, then the states that lock a server.
func Cases(d Dialect) []*Step {
	var out []*Step
	for _, group := range [][]*Step{
		serverCases(d), applicationReads(d), clientReads(d), clientChanges(d),
		applicationChanges(d), errorCases(d), stateCases(d), removalCases(d), panelCases(d),
	} {
		out = append(out, group...)
	}
	return out
}

// to builds the request of an inventory route; case "" records nothing.
func to(id, name, path string, body ...any) *Step {
	r, ok := RouteByID(id)
	if !ok {
		panic("unknown route " + id)
	}
	base, key := "client", "client_owner"
	if strings.HasPrefix(id, "A") {
		base, key = "application", "app"
	}
	if path != "" && !strings.HasPrefix(path, "?") {
		path = "/" + path
	}
	s := &Step{ID: id, Case: name, Key: key, Method: r.Method, Path: base + path}
	if len(body) > 0 {
		s.Body = body[0]
	}
	return s
}

func list(v ...any) []any { return v }

// on keeps a step only for one dialect.
func on(d, want Dialect, steps ...*Step) []*Step {
	if d == want {
		return steps
	}
	return nil
}

func join(groups ...[]*Step) []*Step {
	var out []*Step
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

func nodeBody(d Dialect, name string) obj {
	b := obj{
		"name": name, "fqdn": name + "." + d.String() + ".example.com", "scheme": "http", "behind_proxy": false,
		"public": true, "memory": 4096, "memory_overallocate": 0, "disk": 20480, "disk_overallocate": 0,
		"upload_size": 100, "daemon_sftp": 2022, "daemon_listen": 8080,
	}
	if d == Pterodactyl {
		b["location_id"] = Ref("loc_" + map[string]string{"node1": "fra", "node2": "nyc"}[name])
		return b
	}
	b["cpu"], b["cpu_overallocate"], b["daemon_connect"] = 400, 0, 8080
	b["tags"] = list(map[string]any{"node1": "fra", "node2": "nyc"}[name])
	return b
}

// nodeIP is the address of the node container in stack/stack.sh.
func nodeIP(d Dialect) string {
	if d == Pelican {
		return "192.0.2.20"
	}
	return "192.0.2.10"
}

// setup creates what the node configuration depends on.
func setup(d Dialect) []*Step {
	return join(
		on(d, Pterodactyl,
			to("A21", "create", "locations", obj{"short": "fra", "long": "Frankfurt"}).save("loc_fra", "attributes.id"),
			to("A21", "", "locations", obj{"short": "nyc", "long": "New York"}).save("loc_nyc", "attributes.id")),
		[]*Step{
			to("A13", "create", "nodes", nodeBody(d, "node1")).save("node1", "attributes.id"),
			to("A13", "", "nodes", nodeBody(d, "node2")).save("node2", "attributes.id"),
			to("A17", "create", "nodes/{node1}/allocations", obj{"ip": nodeIP(d), "alias": "play.example.com", "ports": list("25565-25574", "25580")}),
			to("A17", "", "nodes/{node2}/allocations", obj{"ip": "192.0.2.11", "ports": list("25565-25569")}),
			to("A16", "", "nodes/{node1}/allocations").save("alloc_a", "data.port=25565.attributes.id").
				save("alloc_b", "data.port=25566.attributes.id").save("alloc_c", "data.port=25567.attributes.id").
				save("alloc_d", "data.port=25568.attributes.id").save("alloc_e", "data.port=25569.attributes.id").
				save("alloc_free", "data.port=25580.attributes.id").save("alloc_spare", "data.port=25574.attributes.id"),
			to("A16", "", "nodes/{node2}/allocations").save("alloc_n2", "data.port=25565.attributes.id").
				save("alloc_n2b", "data.port=25566.attributes.id"),
		},
	)
}

// serverBody is a server on a given allocation.
func serverBody(d Dialect, name, owner, alloc string) obj {
	b := obj{
		"name": name, "description": "Recorded server " + name, "user": Ref(owner), "egg": Ref("egg_echo"),
		"docker_image": gameImage, "startup": startup,
		"environment":    obj{"GREETING": "hello", "BUILD_NUMBER": "7"},
		"limits":         obj{"memory": 128, "swap": 0, "disk": 1024, "io": 500, "cpu": 50, "threads": nil},
		"feature_limits": obj{"databases": 2, "allocations": 3, "backups": 3},
		"allocation":     obj{"default": Ref(alloc)},
	}
	if d == Pterodactyl {
		b["oom_disabled"] = false
	} else {
		b["oom_killer"] = true
	}
	return b
}

func with(b obj, key string, v any) obj {
	out := obj{}
	for k, e := range b {
		out[k] = e
	}
	out[key] = v
	return out
}

// installed waits until the install script of a server is done.
func installed(name string) *Step {
	return to("C18", "", "servers/{"+name+"}").key("client_admin").until("attributes.is_installing", "false")
}

func serverCases(d Dialect) []*Step {
	alpha := with(with(serverBody(d, "Alpha", "owner_id", "alloc_a"), "external_id", "srv-1001"),
		"allocation", obj{"default": Ref("alloc_a"), "additional": list(Ref("alloc_b"))})
	// One port only: both panels pick a random one of the range.
	deploy := obj{"dedicated_ip": false, "port_range": list("25570")}
	if d == Pterodactyl {
		deploy["locations"] = list(Ref("loc_fra"))
	} else {
		deploy["tags"] = list("fra")
	}
	epsilon := with(serverBody(d, "Epsilon", "member_id", ""), "deploy", deploy)
	delete(epsilon, "allocation")
	save := func(s *Step, name string) *Step {
		return s.save(name+"_id", "attributes.id").save(name, "attributes.identifier").save(name+"_uuid", "attributes.uuid").want(201)
	}
	return []*Step{
		save(to("A30", "create", "servers", alpha), "alpha"),
		save(to("A30", "", "servers", serverBody(d, "Beta", "owner_id", "alloc_c")), "beta"),
		save(to("A30", "", "servers", serverBody(d, "Gamma", "member_id", "alloc_d")), "gamma"),
		save(to("A30", "", "servers", serverBody(d, "Delta", "owner_id", "alloc_e")), "delta"),
		save(to("A30", "deploy", "servers", epsilon), "epsilon"),
		installed("alpha"), installed("beta"), installed("gamma"), installed("delta"), installed("epsilon"),
		// Delta moves to node2, which has no daemon: no client can bring a
		// panel into that state, because it creates the server first.
		{ID: "seed", Hook: []Op{
			sqlOp("update allocations set server_id = null where server_id = ?", Ref("delta_id")),
			sqlOp("update allocations set server_id = ? where id = ?", Ref("delta_id"), Ref("alloc_n2")),
			sqlOp("update servers set node_id = ?, allocation_id = ? where id = ?", Ref("node2"), Ref("alloc_n2"), Ref("delta_id")),
		}},
	}
}

func applicationReads(d Dialect) []*Step {
	userIncludes, nodeIncludes := "servers", "allocations,location,servers"
	serverIncludes := "allocations,user,subusers,nest,egg,variables,location,node,databases"
	if d == Pelican {
		userIncludes, nodeIncludes = "servers,roles", "allocations,servers"
		serverIncludes = "allocations,user,subusers,egg,variables,node,databases"
	}
	deployable := "nodes/deployable?memory=128&disk=256"
	if d == Pterodactyl {
		deployable += "&location_ids[]={loc_fra}"
	} else {
		deployable += "&cpu=10&tags[]=fra"
	}
	return join([]*Step{
		to("A01", "list", "users"),
		to("A01", "page-2", "users?per_page=2&page=2"),
		to("A01", "filter-email", "users?filter[email]=owner@example.com"),
		to("A01", "filter-external-id", "users?filter[external_id]=crm-1001"),
		to("A01", "sort-id-descending", "users?sort=-id"),
		to("A01", "include", "users?include="+userIncludes),
		to("A01", "include-not-permitted", "users?include=servers").key("app_limited"),
		whmcs(to("A01", "accept-vendor-type", "users?per_page=1")),
		to("A02", "one", "users/{owner_id}"),
		to("A02", "two-factor", "users/{totp_id}"),
		to("A02", "include", "users/{owner_id}?include="+userIncludes),
		to("A03", "external", "users/external/crm-1001"),
		to("A03", "not-found", "users/external/unknown").want(404),
		to("A09", "list", "nodes"),
		to("A09", "page-2", "nodes?per_page=1&page=2"),
		to("A09", "filter-name", "nodes?filter[name]=node1"),
		to("A09", "sort-memory-descending", "nodes?sort=-memory"),
		to("A09", "include", "nodes?include="+nodeIncludes),
		to("A10", "deployable", deployable),
		to("A11", "one", "nodes/{node1}"),
		to("A11", "include", "nodes/{node1}?include="+nodeIncludes),
		to("A16", "list", "nodes/{node1}/allocations"),
		to("A16", "page-2", "nodes/{node1}/allocations?per_page=5&page=2"),
		to("A16", "filter-port", "nodes/{node1}/allocations?filter[port]=25565"),
		to("A16", "filter-ip", "nodes/{node1}/allocations?filter[ip]="+nodeIP(d)+"&per_page=1"),
		to("A16", "filter-ip-alias", "nodes/{node1}/allocations?filter[ip_alias]=play&per_page=1"),
		to("A16", "filter-unassigned", "nodes/{node1}/allocations?filter[server_id]=0&per_page=2"),
		to("A16", "include", "nodes/{node1}/allocations?include=node,server&per_page=2"),
		to("A24", "list", "servers"),
		to("A24", "page-2", "servers?per_page=2&page=2"),
		to("A24", "filter-name", "servers?filter[name]=Alpha"),
		to("A24", "filter-external-id", "servers?filter[external_id]=srv-1001"),
		to("A24", "sort-id-descending", "servers?sort=-id"),
		to("A24", "include", "servers?include="+serverIncludes),
		to("A25", "one", "servers/{alpha_id}"),
		to("A25", "include", "servers/{alpha_id}?include="+serverIncludes),
		to("A25", "include-not-permitted", "servers/{alpha_id}?include=node,egg").key("app_limited"),
		to("A25", "include-transfer", "servers/{alpha_id}?include=transfer").want(200, 500),
		to("A26", "external", "servers/external/srv-1001"),
	}, on(d, Pterodactyl,
		to("A19", "list", "locations"),
		to("A19", "page-2", "locations?per_page=1&page=2"),
		to("A19", "filter-short", "locations?filter[short]=fra"),
		to("A19", "sort-id-descending", "locations?sort=-id"),
		to("A19", "include", "locations?include=nodes,servers"),
		to("A20", "one", "locations/{loc_fra}"),
		to("A20", "include", "locations/{loc_fra}?include=nodes,servers"),
		to("A20", "include-not-permitted", "locations/{loc_fra}?include=nodes").key("app_limited"),
		to("A43", "list", "nests"),
		to("A43", "page-2", "nests?per_page=1&page=2"),
		to("A43", "include", "nests?include=eggs,servers"),
		to("A44", "one", "nests/{nest_games}"),
		to("A44", "include", "nests/{nest_games}?include=eggs,servers"),
		to("A45", "list", "nests/{nest_games}/eggs"),
		to("A45", "include", "nests/{nest_games}/eggs?include=nest,servers,config,script,variables"),
		to("A46", "one", "nests/{nest_games}/eggs/{egg_echo}"),
		to("A46", "include", "nests/{nest_games}/eggs/{egg_echo}?include=nest,servers,config,script,variables"),
		to("A46", "other-nest", "nests/{nest_voice}/eggs/{egg_echo}").want(404),
	), on(d, Pelican,
		to("A47", "list", "eggs"),
		to("A47", "page-2", "eggs?per_page=2&page=2"),
		to("A47", "include", "eggs?include=servers,config,script,variables"),
		to("A48", "one", "eggs/{egg_echo}"),
		to("A48", "include", "eggs/{egg_echo}?include=servers,config,script,variables"),
		to("A49", "export", "eggs/{egg_echo}/export"),
		to("A49", "export-json", "eggs/{egg_echo}/export?format=json"),
		to("A53", "list", "database-hosts"),
		to("A53", "include", "database-hosts?include=databases,nodes"),
		to("A54", "one", "database-hosts/{dbhost}"),
		to("A72", "list", "roles"),
		to("A72", "include", "roles?include=permissions,users"),
		to("A73", "one", "roles/1"),
		to("A88", "types", "webhooks/types"),
		to("A89", "events", "webhooks/events"),
	))
}

// whmcs is the Accept header of the WHMCS module of both panels.
func whmcs(s *Step) *Step {
	s.Accept = "Application/vnd.pterodactyl.v1+json"
	return s
}

func clientReads(d Dialect) []*Step {
	return join([]*Step{
		to("C01", "list", ""),
		to("C01", "page-2", "?per_page=1&page=2"),
		to("C01", "filter-name", "?filter[name]=Alpha"),
		to("C01", "filter-any", "?filter[*]=alp"),
		to("C01", "filter-external-id", "?filter[external_id]=srv-1001"),
		to("C01", "include", "?include=egg,subusers"),
		to("C01", "type-admin", "?type=admin").key("client_admin"),
		to("C01", "type-admin-all", "?type=admin-all").key("client_admin"),
		to("C01", "type-admin-as-user", "?type=admin"),
		to("C02", "list", "permissions"),
		to("C03", "account", "account"),
		to("C03", "account-admin", "account").key("client_admin"),
		to("C18", "owner", "servers/{alpha}"),
		to("C18", "by-uuid", "servers/{alpha_uuid}"),
		to("C18", "admin", "servers/{alpha}").key("client_admin"),
		to("C68", "startup", "servers/{alpha}/startup"),
		to("C50", "list", "servers/{alpha}/network/allocations").
			save("net_a", "data.port=25565.attributes.id").save("net_b", "data.port=25566.attributes.id"),
		to("C24", "empty", "servers/{alpha}/databases"),
		to("C41", "empty", "servers/{alpha}/schedules"),
		to("C55", "empty", "servers/{alpha}/users"),
		to("C60", "empty", "servers/{alpha}/backups"),
	})
}

func files(name string) string { return "servers/{alpha}/files/" + name }

func clientChanges(d Dialect) []*Step {
	schedule := obj{"name": "Nightly", "is_active": true, "only_when_online": false, "minute": "30", "hour": "4", "day_of_month": "*", "month": "*", "day_of_week": "*"}
	rename := obj{"name": "Alpha renamed", "description": "A new description"}
	sub := list("websocket.connect", "control.console", "control.start", "file.read", "file.read-content", "database.read")
	power := func(signal string) *Step {
		return to("C23", signal, "servers/{alpha}/power", obj{"signal": signal})
	}
	state := func(want string) *Step {
		return to("C20", "", "servers/{alpha}/resources").until("attributes.current_state", want)
	}
	return join([]*Step{
		// Power, console and statistics.
		to("C20", "offline", "servers/{alpha}/resources"),
		to("C22", "offline", "servers/{alpha}/command", obj{"command": "hello"}).want(204, 400, 409, 502),
		power("start"), state("running"),
		to("C20", "running", "servers/{alpha}/resources"),
		to("C22", "send", "servers/{alpha}/command", obj{"command": "hello"}),
		to("C19", "credentials", "servers/{alpha}/websocket"),
		power("restart"), state("running"),

		// Files.
		to("C28", "root", files("list?directory=/")),
		to("C28", "directory", files("list?directory=/logs")),
		to("C29", "text", files("contents?file=/serve.sh")),
		to("C29", "not-found", files("contents?file=/missing.txt")).want(400, 404, 500, 502).row("E-daemon-error"),
		to("C30", "link", files("download?file=/serve.sh")),
		to("C33", "new", files("write?file=/notes.txt")).raw([]byte("one\ntwo\n"), 204),
		to("C33", "overwrite", files("write?file=/notes.txt")).raw([]byte("three\n"), 204),
		to("C32", "copy", files("copy"), obj{"location": "/notes.txt"}),
		to("C31", "rename", files("rename"), obj{"root": "/", "files": list(obj{"from": "notes copy.txt", "to": "renamed.txt"})}),
		to("C37", "create", files("create-folder"), obj{"root": "/", "name": "maps"}),
		to("C38", "chmod", files("chmod"), obj{"root": "/", "files": list(obj{"file": "renamed.txt", "mode": "600"})}),
		to("C34", "compress", files("compress"), obj{"root": "/", "files": list("notes.txt", "renamed.txt")}).save("archive", "attributes.name"),
		to("C35", "decompress", files("decompress"), obj{"root": "/", "file": Ref("archive")}),
		to("C39", "pull", files("pull"), obj{"url": "https://raw.githubusercontent.com/pterodactyl/panel/v1.15.3/LICENSE.md", "directory": "/", "filename": "pulled.txt", "foreground": true}).before(clearLimits),
		to("C40", "link", files("upload")),
		to("C36", "delete", files("delete"), obj{"root": "/", "files": list("renamed.txt", "pulled.txt", Ref("archive"))}),

		// Databases.
		to("C25", "create", "servers/{alpha}/databases", obj{"database": "world", "remote": "%"}).before(clearLimits).save("db", "attributes.id"),
		to("C24", "list", "servers/{alpha}/databases"),
		to("C24", "include-password", "servers/{alpha}/databases?include=password"),
		to("C26", "rotate", "servers/{alpha}/databases/{db}/rotate-password"),

		// Schedules and tasks.
		to("C42", "create", "servers/{alpha}/schedules", schedule).before(clearLimits).save("schedule", "attributes.id"),
		to("C47", "command", "servers/{alpha}/schedules/{schedule}/tasks", obj{"action": "command", "payload": "hello", "time_offset": 0}).save("task", "attributes.id"),
		to("C47", "backup", "servers/{alpha}/schedules/{schedule}/tasks", obj{"action": "backup", "payload": "*.log", "time_offset": 60, "continue_on_failure": true}).save("task_backup", "attributes.id"),
		to("C48", "update", "servers/{alpha}/schedules/{schedule}/tasks/{task}", obj{"action": "power", "payload": "restart", "time_offset": 5}),
		to("C41", "list", "servers/{alpha}/schedules"),
		to("C43", "one", "servers/{alpha}/schedules/{schedule}"),
		to("C44", "update", "servers/{alpha}/schedules/{schedule}", with(schedule, "name", "Nightly restart")),
		to("C49", "delete", "servers/{alpha}/schedules/{schedule}/tasks/{task_backup}"),
		to("C45", "execute", "servers/{alpha}/schedules/{schedule}/execute").want(202),
		to("C46", "delete", "servers/{alpha}/schedules/{schedule}"),
		state("running"),

		// Network.
		// Pterodactyl gives away a random free address of the node before it
		// makes a new one; with none free, both panels make the same.
		to("C51", "create", "servers/{alpha}/network/allocations").save("net_new", "attributes.id").
			before(clearLimits, sqlOp("update allocations set server_id = ? where server_id is null and node_id = ?", Ref("beta_id"), Ref("node1"))).
			after(sqlOp("update allocations set server_id = null where server_id = ? and id <> ?", Ref("beta_id"), Ref("alloc_c"))),
		to("C52", "notes", "servers/{alpha}/network/allocations/{net_b}", obj{"notes": "Voice chat"}),
		to("C50", "with-notes", "servers/{alpha}/network/allocations"),
		to("C53", "primary", "servers/{alpha}/network/allocations/{net_b}/primary"),
		to("C53", "", "servers/{alpha}/network/allocations/{net_a}/primary"),
		to("C54", "delete", "servers/{alpha}/network/allocations/{net_new}"),
		to("C54", "primary", "servers/{alpha}/network/allocations/{net_a}").want(400),

		// Subusers.
		to("C56", "create", "servers/{alpha}/users", obj{"email": "member@example.com", "permissions": sub}).before(clearLimits).save("subuser", "attributes.uuid"),
		to("C55", "list", "servers/{alpha}/users"),
		to("C57", "one", "servers/{alpha}/users/{subuser}"),
		to("C58", "update", "servers/{alpha}/users/{subuser}", obj{"permissions": sub[:4]}),
		to("C18", "subuser", "servers/{alpha}").key("client_sub"),
		to("C18", "include", "servers/{alpha}?include=egg,subusers"),
		to("C18", "include-not-permitted", "servers/{alpha}?include=subusers").key("client_sub"),
		to("C28", "subuser", files("list?directory=/logs")).key("client_sub"),

		// Backups.
		to("C61", "create", "servers/{alpha}/backups", obj{"name": "First", "ignored": "logs/", "is_locked": false}).before(clearLimits).save("backup", "attributes.uuid"),
		to("C62", "completed", "servers/{alpha}/backups/{backup}").until("attributes.is_successful", "true"),
		to("C60", "list", "servers/{alpha}/backups"),
		to("C63", "link", "servers/{alpha}/backups/{backup}/download"),
	}, on(d, Pelican,
		to("C64", "rename", "servers/{alpha}/backups/{backup}/rename", obj{"name": "First renamed"}),
	), []*Step{
		to("C65", "lock", "servers/{alpha}/backups/{backup}/lock"),
		to("C67", "locked", "servers/{alpha}/backups/{backup}").want(400),
		to("C65", "unlock", "servers/{alpha}/backups/{backup}/lock"),
		to("C23", "stop", "servers/{alpha}/power", obj{"signal": "stop"}), state("offline"),
		to("C66", "restore", "servers/{alpha}/backups/{backup}/restore", obj{"truncate": false}).before(clearLimits),
		to("C18", "", "servers/{alpha}").until("attributes.status", "null"),
		to("C67", "delete", "servers/{alpha}/backups/{backup}"),
		to("C23", "", "servers/{alpha}/power", obj{"signal": "start"}), state("running"),
		to("C23", "kill", "servers/{alpha}/power", obj{"signal": "kill"}), state("offline"),

		// Startup and settings.
		to("C69", "variable", "servers/{alpha}/startup/variable", obj{"key": "GREETING", "value": "welcome"}),
		to("C69", "not-editable", "servers/{alpha}/startup/variable", obj{"key": "BUILD_NUMBER", "value": "8"}).want(400),
		to("C73", "image", "servers/{alpha}/settings/docker-image", obj{"docker_image": gameImage2}),
		to("C73", "", "servers/{alpha}/settings/docker-image", obj{"docker_image": gameImage}),
		to("C70", "rename", "servers/{alpha}/settings/rename", rename),
	}, on(d, Pelican,
		to("C71", "description", "servers/{alpha}/settings/description", obj{"description": "Another description"}),
	), []*Step{
		to("C72", "reinstall", "servers/{alpha}/settings/reinstall").want(202),
		installed("alpha"),

		// Key routes are not applicable in Halvo; their history fills the
		// account activity.
		to("C12", "create", "account/api-keys", obj{"description": "A recorded key", "allowed_ips": list("192.0.2.0/24")}).want(200, 201).save("new_key", "attributes.identifier"),
		to("C11", "list", "account/api-keys"),
		to("C13", "delete", "account/api-keys/{new_key}"),

		// The history of everything above. Its events get one second each:
		// upstream orders events of the same second as it likes.
		to("C10", "list", "account/activity").before(sqlOp("update activity_logs a join (select max(id) as last from activity_logs) m " +
			"set a.timestamp = date_sub(now(), interval (m.last - a.id) second)")),
		to("C10", "page-2", "account/activity?per_page=1&page=2"),
		to("C10", "include", "account/activity?include=actor&per_page=2"),
		to("C10", "sort-timestamp-descending", "account/activity?sort=-timestamp&per_page=2"),
		to("C21", "list", "servers/{alpha}/activity"),
		to("C21", "page-2", "servers/{alpha}/activity?per_page=2&page=2"),
		to("C21", "filter-event", "servers/{alpha}/activity?filter[event]=server:backup"),
		to("C21", "include", "servers/{alpha}/activity?include=actor&per_page=2"),
		to("C21", "sort-timestamp-descending", "servers/{alpha}/activity?sort=-timestamp&per_page=2"),
	})
}

// pelicanOnly has the resources Pterodactyl has no API for.
func pelicanOnly() []*Step {
	mount := obj{"name": "Maps", "description": "Shared maps", "source": "/srv/compat/maps", "target": "/maps", "read_only": true, "user_mountable": false}
	host := obj{"name": "Second", "host": "db.example.com", "port": 3306, "username": "dbhost", "password": Ref("db_host_password")}
	hook := obj{"name": "Deploys", "description": "A recorded webhook", "endpoint": "https://hooks.example.com/recording", "events": list(Ref("event"))}
	hookNew := with(hook, "name", "Deploys renamed")
	eggImport := obj{
		"_comment": "invented", "meta": obj{"version": "PLCN_v3", "update_url": nil}, "exported_at": "2026-12-27T00:00:00+00:00",
		"name": "Imported Egg", "author": "author@example.com", "uuid": "66666666-6666-4666-8666-666666666666",
		"description": "An egg for the import case.", "image": nil, "tags": list("games"), "features": list(),
		"docker_images": obj{"Alpine": gameImage}, "file_denylist": list(), "startup_commands": obj{"Default": startup},
		"config":    obj{"files": "{}", "startup": configStart, "logs": "{}", "stop": "stop"},
		"scripts":   obj{"installation": obj{"script": "#!/bin/sh\ntrue\n", "container": installImage, "entrypoint": "ash"}},
		"variables": list(),
	}
	return []*Step{
		to("A74", "create", "roles", obj{"name": "Support", "permissions": list("view server", "view user")}).save("role", "attributes.id"),
		to("A75", "update", "roles/{role}", obj{"name": "Support team"}),
		to("A73", "include", "roles/{role}?include=permissions,users"),
		to("A06", "api-created-role", "users/{member_id}/roles/assign", obj{"roles": list(Ref("role"))}).want(500),
		to("A76", "api-created-role", "roles/{role}").want(500),
		to("A06", "assign", "users/{member_id}/roles/assign", obj{"roles": list(Ref("role_web"))}),
		to("A02", "with-role", "users/{member_id}?include=roles"),
		to("A07", "remove", "users/{member_id}/roles/remove", obj{"roles": list(Ref("role_web"))}),
		to("A06", "", "users/{member_id}/roles/assign", obj{"roles": list(Ref("role_web"))}),
		to("A76", "delete-in-use", "roles/{role_web}"),
		to("A73", "permissions", "roles/{role_full}?include=permissions").before(seedFullRole()...),
		to("A75", "permissions", "roles/{role_full}", obj{"name": "Everything", "permissions": list("view server")}),
		to("A73", "permissions-kept", "roles/{role_full}?include=permissions"),

		to("A50", "import", "eggs/import", eggImport).save("egg_imported", "attributes.id"),
		to("A51", "delete", "eggs/{egg_imported}"),
		to("A50", "", "eggs/import", eggImport),
		to("A52", "delete", "eggs/uuid/66666666-6666-4666-8666-666666666666"),

		to("A55", "create", "database-hosts", host).save("dbhost2", "attributes.id"),
		to("A56", "update", "database-hosts/{dbhost2}", with(host, "name", "Second renamed")),
		to("A57", "delete", "database-hosts/{dbhost2}"),

		to("A63", "create", "mounts", mount).save("mount", "attributes.id"),
		to("A64", "add", "mounts/{mount}/eggs", obj{"eggs": list(Ref("egg_echo"))}),
		to("A65", "add", "mounts/{mount}/nodes", obj{"nodes": list(Ref("node1"))}),
		to("A66", "add", "mounts/{mount}/servers", obj{"servers": list(Ref("beta_id"))}),
		to("A66", "node-not-linked", "mounts/{mount}/servers", obj{"servers": list(Ref("delta_id"))}).want(200, 400, 422),
		to("A58", "list", "mounts"),
		to("A58", "include", "mounts?include=eggs,nodes,servers"),
		to("A59", "one", "mounts/{mount}"),
		to("A60", "list", "mounts/{mount}/eggs"),
		to("A61", "list", "mounts/{mount}/nodes"),
		to("A62", "list", "mounts/{mount}/servers"),
		to("A67", "update", "mounts/{mount}", with(mount, "name", "Maps renamed")),
		to("A68", "in-use", "mounts/{mount}").want(400),
		to("A71", "remove", "mounts/{mount}/servers/{beta_id}"),
		to("A71", "", "mounts/{mount}/servers/{delta_id}"),
		to("A70", "remove", "mounts/{mount}/nodes/{node1}"),
		to("A69", "remove", "mounts/{mount}/eggs/{egg_echo}"),
		to("A68", "delete", "mounts/{mount}"),

		to("A91", "create", "webhooks", hook).save("webhook", "attributes.id"),
		to("A87", "list", "webhooks"),
		to("A90", "one", "webhooks/{webhook}"),
		to("A93", "update", "webhooks/{webhook}", hookNew),
		to("A92", "test", "webhooks/{webhook}/test").want(202),
		to("A94", "delete", "webhooks/{webhook}"),
	}
}

func applicationChanges(d Dialect) []*Step {
	user := obj{"email": "fifth@example.com", "username": "fifth", "external_id": "crm-1005", "password": Ref("user_password")}
	if d == Pterodactyl {
		user["first_name"], user["last_name"] = "Fifth", "Example"
	}
	userNew := with(user, "username", "fifth.renamed")
	delete(userNew, "password")
	nodeNew := with(nodeBody(d, "node1"), "description", "The first node")
	build := obj{
		"allocation": Ref("alloc_c"), "limits": obj{"memory": 160, "swap": 0, "disk": 1200, "io": 500, "cpu": 40, "threads": nil},
		"feature_limits": obj{"databases": 1, "allocations": 1, "backups": 1}, "add_allocations": list(Ref("alloc_spare")),
	}
	if d == Pterodactyl {
		build["oom_disabled"] = true
	} else {
		build["oom_killer"] = false
	}
	buildLess := with(build, "remove_allocations", list(Ref("alloc_spare")))
	delete(buildLess, "add_allocations")
	return join([]*Step{
		to("A04", "create", "users", user).save("fifth", "attributes.id"),
		to("A05", "update", "users/{fifth}", userNew),
		to("A08", "delete", "users/{fifth}"),
		to("A14", "update", "nodes/{node1}", nodeNew),

		to("A27", "details", "servers/{beta_id}/details", obj{"name": "Beta renamed", "user": Ref("owner_id"), "external_id": "srv-1002", "description": "Changed"}),
		to("A28", "build", "servers/{beta_id}/build", build),
		to("A28", "remove-allocation", "servers/{beta_id}/build", buildLess),
		to("A29", "startup", "servers/{beta_id}/startup", obj{"startup": startup, "environment": obj{"GREETING": "hi", "BUILD_NUMBER": "9"}, "egg": Ref("egg_echo"), "image": gameImage, "skip_scripts": false}),

		to("A40", "create", "servers/{beta_id}/databases", obj{"database": "shop", "remote": "%", "host": Ref("dbhost")}).save("adb", "attributes.id"),
		to("A38", "list", "servers/{beta_id}/databases"),
		to("A38", "include", "servers/{beta_id}/databases?include=password,host"),
		to("A39", "one", "servers/{beta_id}/databases/{adb}"),
		to("A39", "include", "servers/{beta_id}/databases/{adb}?include=password,host"),
		to("A25", "with-subusers", "servers/{alpha_id}?include=subusers,databases"),
	}, on(d, Pelican,
		to("A53", "with-databases", "database-hosts?include=databases,nodes"),
	), []*Step{
		to("A41", "reset", "servers/{beta_id}/databases/{adb}/reset-password"),
		to("A25", "with-databases", "servers/{beta_id}?include=databases"),
		to("A42", "delete", "servers/{beta_id}/databases/{adb}"),

		to("A33", "reinstall", "servers/{beta_id}/reinstall"),
		installed("beta"),
	}, on(d, Pterodactyl,
		to("A21", "", "locations", obj{"short": "tmp", "long": "Temporary"}).save("loc_tmp", "attributes.id"),
		to("A22", "update", "locations/{loc_tmp}", obj{"short": "tmp2", "long": "Temporary, renamed"}),
		to("A23", "delete", "locations/{loc_tmp}"),
	), on(d, Pelican, pelicanSteps(d)...))
}

func pelicanSteps(d Dialect) []*Step {
	if d != Pelican {
		return nil
	}
	return append([]*Step{
		to("A89", "", "webhooks/events").save("event", "data.0.event"),
	}, pelicanOnly()...)
}

func errorCases(d Dialect) []*Step {
	const deep = "application/users"
	unknown := &Step{ID: "E-not-found-route", Case: "application", Row: "E-not-found-route", Key: "app", Method: http.MethodGet, Path: "application/does-not-exist", Want: []int{404}}
	unknownClient := &Step{ID: "E-not-found-route", Case: "client", Row: "E-not-found-route", Key: "client_owner", Method: http.MethodGet, Path: "client/does-not-exist", Want: []int{404}}
	method := &Step{ID: "E-method-not-allowed", Case: "application", Row: "E-method-not-allowed", Key: "app", Method: http.MethodDelete, Path: deep, Want: []int{405}}
	methodClient := &Step{ID: "E-method-not-allowed", Case: "client", Row: "E-method-not-allowed", Key: "client_owner", Method: http.MethodDelete, Path: "client/account", Want: []int{405}}
	big := with(serverBody(d, "Too big", "owner_id", ""), "limits", obj{"memory": 900000, "swap": 0, "disk": 256, "io": 500, "cpu": 50, "threads": nil})
	delete(big, "allocation")
	big["deploy"] = obj{"dedicated_ip": false, "port_range": list(), "locations": list(), "tags": list()}
	tasks := make([]*Step, 0, 10)
	for range 10 {
		tasks = append(tasks, to("C47", "", "servers/{alpha}/schedules/{schedule2}/tasks", obj{"action": "command", "payload": "hello", "time_offset": 0}))
	}
	limits := sqlOp("update servers set database_limit = 0, backup_limit = 1, allocation_limit = 2 where id = ?", Ref("alpha_id"))
	back := sqlOp("update servers set database_limit = 2, backup_limit = 3, allocation_limit = 3 where id = ?", Ref("alpha_id"))
	return join([]*Step{
		to("A01", "no-key", "users").key("").want(401).row("E-unauthenticated"),
		to("A01", "unknown-key", "users").key("unknown").want(401).row("E-unauthenticated"),
		to("C01", "no-key", "").key("").want(401).row("E-unauthenticated"),
		to("C01", "malformed-key", "").key("malformed").want(401).row("E-unauthenticated"),
		to("A04", "read-only-key", "users", obj{"email": "x@example.com"}).key("app_read").want(403).row("E-forbidden"),
		to("A09", "key-without-resource", "nodes").key("app_limited").want(403).row("E-forbidden"),
		to("C25", "subuser-without-permission", "servers/{alpha}/databases", obj{"database": "nope", "remote": "%"}).key("client_sub").before(clearLimits).want(403).row("E-forbidden"),
		to("A01", "client-key", "users").key("client_owner").want(403).row("E-wrong-key-kind"),
		to("A01", "client-key-of-admin", "users").key("client_admin").want(200, 403),
		to("C01", "application-key", "").key("app").want(403).row("E-wrong-key-kind"),
		to("A01", "ip-denied", "users").key("app_ip").want(403).row("E-ip-denied"),
		to("C01", "ip-denied", "").key("client_ip").want(403).row("E-ip-denied"),
		to("A02", "not-found", "users/9999").want(404).row("E-not-found-object"),
		to("A25", "not-found", "servers/9999").want(404).row("E-not-found-object"),
		to("C18", "not-found", "servers/00000000").want(404).row("E-not-found-object"),
		to("C18", "of-another-user", "servers/{gamma}").want(404).row("E-not-found-object"),
		unknown, unknownClient, method, methodClient,

		to("A04", "validation", "users", obj{"email": "no-address"}).want(422).row("E-validation"),
		to("A04", "email-taken", "users", obj{"email": "owner@example.com", "username": "owner", "first_name": "A", "last_name": "B"}).want(422).row("E-validation"),
		to("A30", "validation", "servers", obj{"name": "x"}).want(422).row("E-validation"),
		to("C23", "validation", "servers/{alpha}/power", obj{"signal": "explode"}).want(422).row("E-validation"),
		to("C42", "validation", "servers/{alpha}/schedules", obj{"name": "x"}).before(clearLimits).want(422).row("E-validation"),
		to("A04", "malformed-json", "users").raw([]byte(`{"email": `), 400, 422).row("E-malformed-json"),
		to("C22", "malformed-json", "servers/{alpha}/command").raw([]byte(`{"command"`), 400, 422).row("E-malformed-json"),
		to("A01", "unknown-filter", "users?filter[nope]=1").want(400).row("E-unknown-filter"),
		to("A24", "unknown-filter", "servers?filter[nope]=1").want(400).row("E-unknown-filter"),
		to("A01", "unknown-sort", "users?sort=nope").want(400).row("E-unknown-sort"),
		to("A01", "unknown-include", "users?include=nope").want(200, 400),

		to("A30", "no-node", "servers", big).want(400).row("E-no-deployable-node"),
		to("A08", "has-servers", "users/{owner_id}").want(400).row("E-user-has-servers"),
		to("A15", "has-servers", "nodes/{node1}").want(400).row("E-node-in-use"),
		to("A18", "assigned", "nodes/{node1}/allocations/{alloc_a}").want(400).row("E-allocation-in-use"),
		to("C56", "exists", "servers/{alpha}/users", obj{"email": "member@example.com", "permissions": list("file.read")}).before(clearLimits).want(400).row("E-subuser-exists"),
		to("C56", "is-owner", "servers/{alpha}/users", obj{"email": "owner@example.com", "permissions": list("file.read")}).want(400).row("E-subuser-exists"),
		to("C42", "", "servers/{alpha}/schedules", obj{"name": "Full", "is_active": false, "minute": "0", "hour": "0", "day_of_month": "*", "month": "*", "day_of_week": "*"}).before(clearLimits).save("schedule2", "attributes.id"),
	}, tasks, []*Step{
		to("C47", "limit", "servers/{alpha}/schedules/{schedule2}/tasks", obj{"action": "command", "payload": "hello", "time_offset": 0}).want(400).row("E-task-limit"),

		to("C61", "", "servers/{alpha}/backups", obj{"name": "Kept"}).before(clearLimits, limits).save("backup2", "attributes.uuid"),
		to("C62", "", "servers/{alpha}/backups/{backup2}").until("attributes.is_successful", "true"),
		to("C65", "", "servers/{alpha}/backups/{backup2}/lock"),
	}, on(d, Pterodactyl,
		to("C61", "throttled", "servers/{alpha}/backups", obj{"name": "Too soon"}).want(429).row("E-rate-limited"),
	), []*Step{
		to("C61", "limit", "servers/{alpha}/backups", obj{"name": "Too many"}).before(sqlOp("update backups set created_at = NOW() - INTERVAL 1 DAY")).want(400).row("E-backup-limit"),
		to("C51", "limit", "servers/{alpha}/network/allocations").want(400).row("E-allocation-limit"),
		to("C25", "limit", "servers/{alpha}/databases", obj{"database": "extra", "remote": "%"}).want(400, 403).row("E-database-limit").after(back),
		to("C27", "delete", "servers/{alpha}/databases/{db}"),
		to("C59", "delete", "servers/{alpha}/users/{subuser}"),

		to("C28", "daemon-offline", "servers/{delta}/files/list?directory=/").want(500, 502, 504).row("E-daemon-offline"),
		to("C20", "daemon-offline", "servers/{delta}/resources").want(200, 500, 502, 504),
		to("C23", "daemon-offline", "servers/{delta}/power", obj{"signal": "start"}).want(500, 502, 504).row("E-daemon-offline"),
		to("C33", "too-large", files("write?file=/big.bin")).raw(make([]byte, 101<<20), 413).row("E-too-large"),
	}, on(d, Pterodactyl,
		to("A23", "has-nodes", "locations/{loc_fra}").want(400).row("E-location-in-use"),
	), on(d, Pelican,
		to("A51", "in-use", "eggs/{egg_echo}").want(400).row("E-egg-in-use"),
	))
}

// stateCases records the answers of a server that is locked. Beta gets one
// state after the other; every state is taken back.
func stateCases(d Dialect) []*Step {
	list := func(name, row string) *Step {
		return to("C28", name, "servers/{beta}/files/list?directory=/").want(409).row(row)
	}
	status := func(v any) Op { return sqlOp("update servers set status = ? where id = ?", v, Ref("beta_id")) }
	transfer := sqlOp("insert into server_transfers (server_id, old_node, new_node, old_allocation, new_allocation, archived, created_at, updated_at) values (?, ?, ?, ?, ?, 0, NOW(), NOW())",
		Ref("beta_id"), Ref("node1"), Ref("node2"), Ref("alloc_c"), Ref("alloc_n2"))
	return join([]*Step{
		to("A31", "suspend", "servers/{beta_id}/suspend"),
		list("suspended", "E-state-suspended"),
		to("C18", "suspended", "servers/{beta}"),
		to("C20", "suspended", "servers/{beta}/resources").want(200, 409),
		to("A25", "suspended", "servers/{beta_id}"),
		to("A32", "unsuspend", "servers/{beta_id}/unsuspend"),

		list("installing", "E-state-installing").before(status("installing")),
		to("C18", "installing", "servers/{beta}"),
		to("A25", "installing", "servers/{beta_id}"),
		to("C18", "install-failed", "servers/{beta}").before(status("install_failed")),
		to("A25", "install-failed", "servers/{beta_id}"),
		list("restoring", "E-state-restoring").before(status("restoring_backup")),
		to("C18", "restoring", "servers/{beta}").after(status(nil)),

		list("transferring", "E-state-transferring").before(transfer),
		to("C18", "transferring", "servers/{beta}"),
		to("A25", "transferring", "servers/{beta_id}"),
		to("A25", "transferring-include", "servers/{beta_id}?include=transfer").want(200, 500).
			after(sqlOp("update server_transfers set successful = 0 where server_id = ?", Ref("beta_id"))),

		to("A14", "maintenance-on", "nodes/{node1}", with(nodeBody(d, "node1"), "maintenance_mode", true)),
		list("node-maintenance", "E-state-maintenance"),
		to("C18", "node-maintenance", "servers/{beta}"),
		to("A14", "maintenance-off", "nodes/{node1}", with(nodeBody(d, "node1"), "maintenance_mode", false)),
		to("A11", "after-maintenance-off", "nodes/{node1}").
			after(sqlOp("update nodes set maintenance_mode = 0")),
	}, on(d, Pelican,
		// Node 2 has no daemon, and a transfer to it fails before a client
		// can cancel it. The stand-in of the recorder keeps it going.
		to("A34", "transfer", "servers/{beta_id}/transfer", obj{"node_id": Ref("node2"), "allocation_id": Ref("alloc_n2b")}).
			before(sqlOp("update nodes set fqdn = ? where id = ?", targetHost(d), Ref("node2"))),
		to("A35", "cancel", "servers/{beta_id}/transfer/cancel"),
		to("A35", "not-transferring", "servers/{beta_id}/transfer/cancel").want(406).
			after(sqlOp("update nodes set fqdn = ? where id = ?", "node2."+d.String()+".example.com", Ref("node2"))),
	))
}

func removalCases(d Dialect) []*Step {
	return []*Step{
		to("A36", "delete", "servers/{epsilon_id}"),
		to("A36", "daemon-offline", "servers/{delta_id}").want(500, 502, 504).row("E-daemon-offline"),
		to("A37", "force", "servers/{delta_id}/force"),
		to("A18", "delete", "nodes/{node1}/allocations/{alloc_free}"),
		to("A15", "delete", "nodes/{node2}"),
	}
}

// panelCases change the whole panel, so they come last.
func panelCases(d Dialect) []*Step {
	require, relax := sqlOp("insert into settings (`key`, value) values ('settings::pterodactyl:auth:2fa_required', '2')"), sqlOp("delete from settings where `key` = 'settings::pterodactyl:auth:2fa_required'")
	return join(on(d, Pterodactyl,
		to("C01", "two-factor-required", "").before(require).want(400).row("E-two-factor-required"),
		to("A01", "two-factor-required", "users").want(400).row("E-two-factor-required"),
		to("C01", "two-factor-enabled", "").key("client_totp").after(relax),
		// The general limit counts per minute; Pelican is too slow under
		// the CPU limit of the stack to reach it.
		to("C03", "rate-limited", "account").key("client_burst").untilStatus(429).row("E-rate-limited").after(clearLimits),
	), on(d, Pelican,
		to("C01", "two-factor-required", "").before(Op{Env: "APP_2FA_REQUIRED", Value: "2"}).after(Op{Env: "APP_2FA_REQUIRED"}),
	), []*Step{
		to("A09", "internal-error", "nodes").before(sqlOp("rename table nodes to nodes_away")).want(500).row("E-internal").
			after(sqlOp("rename table nodes_away to nodes")),
		to("C42", "rate-limited", "servers/{alpha}/schedules", obj{"name": "Again", "minute": "0", "hour": "0", "day_of_month": "*", "month": "*", "day_of_week": "*"}).
			before(clearLimits).untilStatus(429).row("E-rate-limited"),
		to("C01", "maintenance", "").before(Op{Artisan: "down"}).want(503).row("E-unavailable").after(Op{Artisan: "up"}),
	})
}
