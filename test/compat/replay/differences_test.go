package replay_test

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/test/compat/record"
)

// difference is a place where Halvo answers something else than the recorded
// panel on purpose. One that no answer has is an error as well, so the list
// never says more than what is true.
type difference struct {
	in     record.Dialect // both without one
	cases  string         // <route>/<case>, with * as in path.Match, separated by spaces
	at     string         // the end of the path in the fixture, * is one part; the whole answer without one
	from   string         // the recorded value as JSON, a regular expression; any without one
	to     string         // the same for the one of Halvo
	reason string         // with the part of SPEC-0016 or the task that decides it
	// every is for a rule or an object that many routes share. A difference of
	// one route needs a route that is mapped with difference in the contract.
	every bool
}

func (d difference) covers(dialect record.Dialect, c change) bool {
	return (d.in == 0 || d.in == dialect) && (d.at == "" || matches(d.at, c.at)) && whole(d.from, show(c.recorded)) && whole(d.to, show(c.halvo)) &&
		slices.ContainsFunc(strings.Fields(d.cases), func(p string) bool { ok, _ := path.Match(p, c.name); return ok })
}

func whole(pattern, text string) bool {
	return pattern == "" || regexp.MustCompile(`^(?:`+pattern+`)$`).MatchString(text)
}

// unexpected returns the changes that are not in the list. The routes without
// an answer here have none of the expected ones either.
func unexpected(t testing.TB, d record.Dialect, without []string, all []change) []change {
	t.Helper()
	return unexpectedIn(t, differences, d, without, all)
}

func unexpectedIn(t testing.TB, differences []difference, d record.Dialect, without []string, all []change) []change {
	t.Helper()
	mapping := map[string]compat.Mapping{}
	for _, r := range compat.Routes() {
		mapping[r.ID] = r.Mapping
	}
	used := make([]bool, len(differences))
	all = slices.DeleteFunc(all, func(c change) bool {
		found := false
		for i, e := range differences {
			if !e.covers(d, c) {
				continue
			}
			used[i], found = true, true
			if route := path.Dir(c.name); !e.every && mapping[route] == compat.Mapped {
				t.Errorf("%s is a route without a difference in the contract, but %s: %s", c.name, c, e.reason)
			}
		}
		return found
	})
	for i, e := range differences {
		replayed := slices.ContainsFunc(strings.Fields(e.cases), func(p string) bool { return !slices.Contains(without, path.Dir(p)) })
		if !used[i] && replayed && (e.in == 0 || e.in == d) {
			t.Errorf("no answer has the difference %q of %q in %s", e.at, e.cases, d)
		}
	}
	return all
}

// adapted are the recorded requests that Halvo refuses with 422 and the change
// that makes them one it takes. The request is the beginning of its method
// and its path below /api/application/.
var adapted = []struct{ request, from, to, reason string }{
	{"POST nodes", `"scheme":"http"`, `"scheme":"https"`, "TASK-0529: http only for a node on the machine of the panel, the token of the node is in every request"},
	{"PATCH nodes/", `"scheme":"http"`, `"scheme":"https"`, "TASK-0529: http only for a node on the machine of the panel, the token of the node is in every request"},
	{"POST roles", `"permissions":["view server","view user"]`, `"permissions":["viewList server","view server","viewList user","view user"]`, "Third round, \"With\": a role that shows servers and users lists them as well"},
	{"POST eggs/import", `"variables":[]`, `"variables":[{"name":"Greeting","description":"","env_variable":"GREETING","default_value":"hello","user_viewable":true,"user_editable":true,"rules":["required","string"]}]`, "TASK-0529: an egg whose startup names an unknown variable is refused, and the recorded one has {{GREETING}} without it"},
	{"POST servers", `"memory":900000`, `"memory":60000`, "Where Halvo does not follow the recording: limits.memory of the contract ends at 65536 MiB; the changed request is still more than a node has"},
}

const scheduleMonth = "Where Halvo does not follow the recording: a schedule without month is a fault (500) of the other panel, so month is one more required field, in front of the last one"

var differences = []difference{
	// Every answer.
	{cases: "*/*", at: "headers.x-ratelimit-limit", reason: "D9: a key has one limit, the native one; the other panels have further ones for some routes and leave the header out of some errors", every: true},
	{cases: "*/*", at: "errors.*.meta", from: `\(absent\)`, to: `\{"halvo_code":"[a-z_]+"\}`, reason: "D23: the native code of an error", every: true},
	{cases: "*/*", at: "errors.*.meta.halvo_code", from: `\(absent\)`, to: `"[a-z_]+"`, reason: "D23: the native code of an error", every: true},

	// Requests without a key of the two formats.
	{cases: "C01/no-key C01/malformed-key", at: ".response", from: `"401 AuthenticationException"`, to: `"404 not_found"`, reason: "D1: only the beginning of a key leads to this API, everything else to the native one, which has no such path", every: true},
	{cases: "A01/no-key", at: "body.errors", to: `\(absent\)`, reason: "D1: the native API answers", every: true},
	{cases: "A01/no-key", at: "body.code", from: `\(absent\)`, reason: "D1: the native API answers", every: true},
	{cases: "A01/no-key", at: "body.detail", from: `\(absent\)`, reason: "D1: the native API answers", every: true},
	{cases: "A01/no-key", at: "body.status", from: `\(absent\)`, reason: "D1: the native API answers", every: true},
	{cases: "A01/no-key", at: "body.title", from: `\(absent\)`, reason: "D1: the native API answers", every: true},
	{cases: "A01/no-key", at: "body.type", from: `\(absent\)`, reason: "D1: the native API answers", every: true},
	{cases: "A01/no-key", at: "headers.content-type", to: `"application/problem\+json"`, reason: "D1: the native API answers", every: true},

	// What no key may do.
	{cases: "C11/list C12/create C13/delete", at: ".response", from: `"20[0-9].*"`, to: `"403 AccessDeniedHttpException"`, reason: "D12: a key does not manage keys"},
	{cases: "A01/client-key-of-admin", at: ".response", from: `"200 list"`, to: `"403 AccessDeniedHttpException"`, reason: "D6: the key of an account never reaches the application API", every: true},
	{cases: "A15/*", at: ".response", from: `"(204|400 HasActiveServersException)"`, to: `"403 AccessDeniedHttpException"`, reason: "Decisions after the review, A15: the native operation is closed to every key"},
	{in: record.Pelican, cases: "C01/two-factor-required", at: ".response", from: `"200 list"`, to: `"400 TwoFactorAuthRequiredException"`, reason: "Where Halvo does not follow the recording: the rule of Halvo for keys"},

	// The console: the panel is between the client and the node.
	{cases: "C19/credentials", at: "data.socket", from: `"ws://node1\.(pterodactyl|pelican)\.example\.com:8080/api/servers/.*/ws"`, to: `"wss?://[^/]+/compat/ws/servers/.*"`, reason: "D28: the console goes through the panel"},

	// Permissions of an application key.
	{in: record.Pterodactyl, cases: "A09/key-without-resource", at: ".response", from: `"403 AccessDeniedHttpException"`, to: `"200 list"`, reason: "Permissions, resources: nodes, allocations and locations are one native permission"},
	{in: record.Pterodactyl, cases: "A25/include-not-permitted", at: "relationships.node.*", reason: "Permissions, resources: nodes, allocations and locations are one native permission"},
	{in: record.Pterodactyl, cases: "A20/include-not-permitted", at: "relationships.nodes.*", reason: "Permissions, resources: nodes, allocations and locations are one native permission"},

	// Errors.
	{in: record.Pelican, cases: "A36/daemon-offline C23/daemon-offline C28/daemon-offline", at: "errors.*.code", from: `"ConnectionException"`, to: `"HttpException"`, reason: "Where Halvo does not follow the recording: an error 500 names nothing internal", every: true},
	{cases: "C29/not-found", at: "errors.*.code", from: `"(DaemonConnection|FileNotFound)Exception"`, to: `"HttpException"`, reason: "Where Halvo does not follow the recording: an error 500 names nothing internal", every: true},
	{in: record.Pterodactyl, cases: "C29/not-found", at: "errors.*.detail", from: `"There was an error while communicating.*"`, to: `"An unexpected error was encountered.*"`, reason: "Where Halvo does not follow the recording: an error 500 names nothing internal", every: true},
	{cases: "A09/internal-error", at: "errors.*.code", from: `"QueryException"`, to: `"HttpException"`, reason: "Where Halvo does not follow the recording: an error 500 names nothing internal", every: true},
	{cases: "C18/not-found", at: "errors.*.detail", to: `"The requested resource does not exist on this server."`, reason: "Where Halvo does not follow the recording: one text, whether the server exists or not"},
	{in: record.Pelican, cases: "C22/offline", at: ".response", from: `"204"`, to: `"502 HttpException"`, reason: "Where Halvo does not follow the recording: nothing was sent"},
	{in: record.Pterodactyl, cases: "C33/too-large", at: "response.body_text", from: `"<html>.*`, to: `\(absent\)`, reason: "Where Halvo does not follow the recording: the recorded answer is the page of a web server"},
	{in: record.Pterodactyl, cases: "C33/too-large", at: "response.body", from: `\(absent\)`, to: `\{"errors":\[\{"code":"PostTooLargeException".*`, reason: "Where Halvo does not follow the recording: the recorded answer is the page of a web server"},
	{in: record.Pterodactyl, cases: "C33/too-large", at: "headers.content-type", to: `"application/json"`, reason: "Where Halvo does not follow the recording: the recorded answer is the page of a web server"},
	{in: record.Pelican, cases: "A35/not-transferring", at: "response.body", from: `\(absent\)`, to: `\{"errors":\[\{"code":"HttpException".*`, reason: "Where Halvo does not follow the recording: every error is JSON"},
	{in: record.Pelican, cases: "A35/not-transferring", at: "headers.content-type", to: `"application/json"`, reason: "Where Halvo does not follow the recording: every error is JSON"},

	{cases: "C01/maintenance", at: "headers.retry-after", from: `\(absent\)`, reason: "Where Halvo does not follow the recording: a client knows when to ask again", every: true},

	// Users and roles.
	{cases: "*/*", at: "attributes.image", from: `"https://gravatar.com/avatar/[0-9a-f]+"`, to: `""`, reason: "D34: no address of another service", every: true},
	{cases: "C18/include C5[5-8]/*", at: "attributes.username", from: `"member"`, to: `"member@example.com"`, reason: "D15, D34: the user of a server is a membership, not an account", every: true},
	{in: record.Pelican, cases: "A01/include", at: "roles.data.*", from: `\{"attributes":\{.*"name":"Root Admin".*`, to: `\(absent\)`, reason: "D34: the root admin is a mark of the account, not a role", every: true},
	{in: record.Pelican, cases: "A02/with-role", at: "roles.data.*", from: `\(absent\)`, to: `.*"name":"Support team".*`, reason: "Where Halvo does not follow the recording: A06/api-created-role has worked", every: true},
	{in: record.Pelican, cases: "A06/api-created-role", at: ".response", from: `"500 RoleDoesNotExist"`, to: `"200 user"`, reason: "Where Halvo does not follow the recording: a role of the API is one like any other"},
	{in: record.Pelican, cases: "A76/api-created-role A76/delete-in-use", at: ".response", from: `"(500 Error|204)"`, to: `"400 DisplayException"`, reason: "Where Halvo does not follow the recording: a role in use stays"},
	{in: record.Pelican, cases: "A75/permissions", at: ".response", from: `"200 role"`, to: `"422 ValidationException"`, reason: "Third round, names in a role: a name needs the two read names of its model"},
	{in: record.Pelican, cases: "A72/include A73/include", at: "permissions.data", from: `\[\]`, reason: "Where Halvo does not follow the recording: the permissions of a request count, and there is no role without one"},
	{in: record.Pelican, cases: "A73/permissions A73/permissions-kept", at: "data.*", from: `.*"name":"(delete panelLog|(viewList|create|update|delete) plugin)".*`, to: `\(absent\)`, reason: "Names of permissions: nothing native stands behind them"},
	{in: record.Pelican, cases: "A73/permissions A73/permissions-kept", at: "data.order", reason: "Where Halvo does not follow the recording: the order of the contract"},
	{in: record.Pelican, cases: "*/*", at: "permissions.-", from: `\(absent\)`, to: `"mount.read"`, reason: "Names of permissions: it is implicit in the membership", every: true},
	{in: record.Pelican, cases: "C18/*", at: "user_permissions.-", from: `\(absent\)`, to: `"mount.read"`, reason: "Names of permissions: it is implicit in the membership", every: true},
	{in: record.Pterodactyl, cases: "C02/list", at: "permissions.*.description", reason: "C02: the descriptions are those of Halvo"},
	{in: record.Pterodactyl, cases: "C02/list", at: "keys.*", reason: "C02: the descriptions are those of Halvo"},

	// Servers.
	{cases: "*/*", at: "attributes.invocation", from: `"sh ./serve.sh 255(67|68|70) (hello|hi)"`, to: `"sh ./serve.sh 25565 (hello|hi|\[hidden\])"`, reason: "Where Halvo does not follow the recording: the port inside of the container; a suspended server shows no values", every: true},
	{cases: "C18/suspended", at: "relationships.variables.*", reason: "Where Halvo does not follow the recording: the native startup is closed while the server is suspended"},
	{in: record.Pterodactyl, cases: "A25/include-transfer A25/transferring-include", at: ".response", from: `"500 TypeError"`, to: `"200 server"`, reason: "Where Halvo does not follow the recording: a fault of the other panel"},
	{in: record.Pelican, cases: "A66/node-not-linked", at: ".response", from: `"200 mount"`, to: `"400 DisplayException"`, reason: "Where Halvo does not follow the recording: S-01"},

	// Databases and backups.
	{cases: "C24/* C25/create C26/rotate", at: "attributes.name", from: `"s1_world"`, to: `"s[a-z0-9]{8}_world"`, reason: "Where Halvo does not follow the recording: the native names, which nobody can guess", every: true},
	{cases: "A*/*", at: "attributes.database", from: `"s[12]_(world|shop)"`, to: `"s[a-z0-9]{8}_(world|shop)"`, reason: "Where Halvo does not follow the recording: the native names, which nobody can guess", every: true},
	{cases: "*/*", at: "attributes.username", from: `"<database user>"`, to: `"u[a-z0-9]{8}_[a-z0-9]{10}"`, reason: "the native names have another form than the pattern of the recorder", every: true},
	{cases: "C6*/*", at: "attributes.checksum", from: `"sha1:<SHA-1>"`, to: `"sha256:[0-9a-f]{64}"`, reason: "C62: the checksum of TASK-0550", every: true},
	{cases: "C30/link C40/link C63/link", at: "attributes.url", from: `"http://node1.*"`, to: `"https://node1[a-z.]+:8080/api/links/servers/srv_.*"`, reason: "D27: the address is one of the node"},

	// Nodes.
	{cases: "*/*", at: "attributes.scheme", from: `"http"`, to: `"https"`, reason: "D31, TASK-0529: only a node on the machine of the panel has no TLS", every: true},
	{cases: "*/*", at: "attributes.daemon_base", to: `"/var/lib/halvod"`, reason: "D31: it is fixed", every: true},
	{cases: "A13/create", at: "attributes.memory", from: "4096", to: "0", reason: "D31: what the node measured, and it has not reported yet"},
	{cases: "A13/create", at: "attributes.disk", from: "20480", to: "0", reason: "D31: what the node measured, and it has not reported yet"},
	{cases: "*/*", at: "attributes.upload_size", from: "100", to: "1048576", reason: "Where Halvo does not follow the recording: not stored at the creation; no limit of the node is the highest value", every: true},
	{in: record.Pelican, cases: "A13/create", at: "attributes.description", from: `\(absent\)`, to: "null", reason: "Where Halvo does not follow the recording: one shape for a node"},
	{in: record.Pelican, cases: "A13/create", at: "attributes.daemon_config", from: `\(absent\)`, to: "null", reason: "Where Halvo does not follow the recording: one shape for a node"},
	{in: record.Pelican, cases: "A13/create", at: "attributes.daemon_sftp_alias", from: `\(absent\)`, to: "null", reason: "Where Halvo does not follow the recording: one shape for a node"},
	{in: record.Pelican, cases: "A11/after-maintenance-off", at: "attributes.maintenance_mode", from: "true", to: "false", reason: "Where Halvo does not follow the recording: it is switched off"},
	{in: record.Pterodactyl, cases: "A10/deployable", at: "attributes.sum_memory", to: `\(absent\)`, reason: "Shapes: a left-over of a query", every: true},
	{in: record.Pterodactyl, cases: "A10/deployable", at: "attributes.sum_disk", to: `\(absent\)`, reason: "Shapes: a left-over of a query", every: true},
	{in: record.Pelican, cases: "A10/deployable", at: "attributes.servers_sum_memory", to: `\(absent\)`, reason: "Shapes: a left-over of a query", every: true},
	{in: record.Pelican, cases: "A10/deployable", at: "attributes.servers_sum_disk", to: `\(absent\)`, reason: "Shapes: a left-over of a query", every: true},
	{in: record.Pelican, cases: "A10/deployable", at: "attributes.servers_sum_cpu", to: `\(absent\)`, reason: "Shapes: a left-over of a query", every: true},
	{cases: "A14/*", at: "attributes.mounts", from: `\[\]`, to: `\(absent\)`, reason: "Shapes: a left-over of a query", every: true},
	{in: record.Pelican, cases: "A58/include A61/list", at: "attributes.pivot", to: `\(absent\)`, reason: "Shapes: a left-over of a query", every: true},

	// Nests and eggs.
	{in: record.Pterodactyl, cases: "A*/*", at: "attributes.author", from: `"author@example.com"`, to: `""`, reason: "D16: a nest is a tag", every: true},
	{in: record.Pterodactyl, cases: "A*/*", at: "attributes.description", from: `"Recorded nest (games|voice)"`, to: "null", reason: "D16: a nest is a tag", every: true},
	{in: record.Pelican, cases: "A47/include A48/include A49/*", at: "*.order", from: `"BUILD_NUMBER, GREETING"`, to: `"GREETING, BUILD_NUMBER"`, reason: "Where Halvo does not follow the recording: the order of the egg, which the field sort has as well", every: true},
	{in: record.Pelican, cases: "A49/*", at: "*._comment", reason: "Where Halvo does not follow the recording: the export names Halvo"},
	{in: record.Pelican, cases: "A49/*", at: "*.icon", from: "null", to: `\(absent\)`, reason: "Where Halvo does not follow the recording: the field of an icon is image"},
	{in: record.Pelican, cases: "A49/*", at: "*.image", from: `\(absent\)`, to: "null", reason: "Where Halvo does not follow the recording: the field of an icon is image"},
	{in: record.Pelican, cases: "A52/delete", at: ".response", from: `"204"`, to: `"404 NotFoundHttpException"`, reason: "Where Halvo does not follow the recording: an egg has a UUID of its own, not the one of its file"},
	{in: record.Pelican, cases: "*/*", at: "server.properties.find.port", from: `"\{\{server.build.default.port\}\}"`, to: `"\{\{server.allocations.default.port\}\}"`, reason: "Where Halvo does not follow the recording: the newer of the two names of this value, which both panels know", every: true},
	{in: record.Pelican, cases: "A49/export-json", at: "config.files", from: `.*server.build.default.port.*`, to: `.*server.allocations.default.port.*`, reason: "Where Halvo does not follow the recording: the newer of the two names of this value, which both panels know", every: true},

	{in: record.Pelican, cases: "A49/export", at: "body_text.config.files", from: `\{.*`, to: `"\{.*`, reason: "Where Halvo does not follow the recording: a text keeps its type in every reader"},
	{in: record.Pelican, cases: "A49/export", at: "body_text.config.startup", from: `\{"done":"ready"\}`, to: `"\{\\"done\\":\\"ready\\"\}"`, reason: "Where Halvo does not follow the recording: a text keeps its type in every reader"},
	{in: record.Pelican, cases: "A49/export", at: "body_text.config.logs", from: `\{\}`, to: `"\{\}"`, reason: "Where Halvo does not follow the recording: a text keeps its type in every reader"},
	{in: record.Pelican, cases: "A49/export", at: "variables.BUILD_NUMBER.default_value", from: "7", to: `"7"`, reason: "Where Halvo does not follow the recording: a text keeps its type in every reader"},

	// Mounts and webhooks.
	{in: record.Pelican, cases: "A69/remove A70/remove", at: ".response", from: `"204"`, to: `"409 ConflictHttpException"`, reason: "Where Halvo does not follow the recording: without its last node or egg a mount would be open to all of them"},
	{in: record.Pelican, cases: "A58/include A62/list", at: "data.*", from: `\{"attributes":\{"allocation":.*`, to: `\(absent\)`, reason: "Where Halvo does not follow the recording: A66/node-not-linked was refused", every: true},
	{in: record.Pelican, cases: "A8[7-9]/* A9*/*", at: "*.endpoint", from: `"https://hooks.example.com/recording"`, to: `"https://hooks.example.com/…"`, reason: "Decisions after the review: the masked address"},
	{in: record.Pelican, cases: "A88/types", at: "body.data.*", from: `\(absent\)`, to: `\{"has_preview":false,"id":"discord","label":"Discord"\}`, reason: "A88: Halvo has two types"},
	{in: record.Pelican, cases: "A89/events", at: "body.data.*", from: `\(absent\)`, reason: "A89: the events of Halvo"},
	{in: record.Pelican, cases: "A89/events", at: "data.*.event", reason: "A89: the events of Halvo"},
	{in: record.Pelican, cases: "A89/events", at: "data.*.label", reason: "A89: the events of Halvo"},
	{in: record.Pelican, cases: "A8*/* A9*/*", at: "events.-", reason: "A89: the events of Halvo"},
	{in: record.Pelican, cases: "A92/test", at: "body.dispatched", from: "true", to: "false", reason: "Where Halvo does not follow the recording: it says whether the receiver has answered, and here nobody does"},

	// Schedules.
	{in: record.Pterodactyl, cases: "C42/validation", at: "errors.*.detail", from: `"The day of week field is required."`, to: `"The month field is required."`, reason: scheduleMonth},
	{in: record.Pterodactyl, cases: "C42/validation", at: "errors.*.meta.source_field", from: `"day_of_week"`, to: `"month"`, reason: scheduleMonth},
	{in: record.Pterodactyl, cases: "C42/validation", at: "errors.*", from: `\(absent\)`, to: `\{"code":"ValidationException","detail":"The day of week field is required.".*`, reason: scheduleMonth},

	// Activity.
	{cases: "C10/* C21/*", at: "properties.*", reason: "D38: an event is the native one"},
	{in: record.Pelican, cases: "C10/* C21/*", at: "attributes.properties", reason: "D38: an event is the native one"},
	{cases: "C10/* C21/*", at: "attributes.has_additional_metadata", reason: "D38: an event is the native one"},
	{cases: "C21/*", at: "attributes.ip", from: `"192.0.2.3[01]"`, to: "null", reason: "Where Halvo does not follow the recording: the addresses in the history of a server need admin.activity.ips"},
	{cases: "C21/*", at: "data.*", to: `\(absent\)`, reason: "D38: Halvo notes no such event"},
	{cases: "C10/*", at: "data.*", from: `\(absent\)`, to: `.*"event":"auth:(success|sudo)".*`, reason: "D38: an event is the native one"},
	{in: record.Pterodactyl, cases: "C10/*", at: "data.*", from: `.*"event":"user:user.create".*`, to: `\(absent\)`, reason: "D38: an event is the native one"},
	{cases: "C10/*", at: "data.*", from: `.*"event":"user:api-key.delete".*`, to: `\(absent\)`, reason: "D12: no key deletes a key"},
	{cases: "C10/*", at: "attributes.is_api", from: "true", to: "false", reason: "D12: a key is made in a session"},
}
