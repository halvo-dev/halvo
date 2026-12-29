package linktokens_test

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/linktokens"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

const nodeURL = "https://node.example.test:8443"

// negotiateV113 negotiates v1.13, which no release does yet.
func negotiateV113(t *testing.T) {
	t.Helper()
	node, link := infra.SupportedContractVersions, nodelink.SupportedContractVersions
	infra.SupportedContractVersions = append([]string{infra.DeleteFilesContractVersion}, node...)
	nodelink.SupportedContractVersions = infra.SupportedContractVersions
	t.Cleanup(func() { infra.SupportedContractVersions, nodelink.SupportedContractVersions = node, link })
}

// answerFunc is what the fake node answers to a command: "" is a success, a
// code a failure, and false no answer.
type answerFunc func(cmd *daemonv1.Command) (code string, ok bool)

func takesAll(*daemonv1.Command) (string, bool) { return "", true }

// world is a panel with a ready server of a user without admin rights on a
// connected v1.13 node.
type world struct {
	p      *paneltest.Panel
	s      *linktokens.Service
	d      *paneltest.Daemon
	owner  paneltest.User
	admin  string
	server string

	mu     sync.Mutex
	answer answerFunc
	seen   []*daemonv1.Command
}

// newWorld starts the panel; with workers the delivery job and the stream of
// the node run, without them the test drives the delivery itself.
func newWorld(t *testing.T, workers bool) *world {
	t.Helper()
	negotiateV113(t)
	o := paneltest.Options{}
	if workers {
		o.Workers = 2
	}
	p := paneltest.New(t, o)
	w := &world{p: p, s: p.App.LinkTokens, owner: p.CreateUser("link-owner", false), admin: p.Login(p.CreateUser("link-admin", true)), answer: takesAll}
	w.d = p.EnrollNode("links")
	w.d.Contract = infra.DeleteFilesContractVersion
	w.exec(t, `UPDATE infra.nodes SET public_url = $2 WHERE id = $1`, w.d.NodeID, nodeURL+"/")
	w.d.MustHello(t)
	w.server = w.newServer(t)
	if workers {
		w.connect(t)
	}
	return w
}

func (w *world) newServer(t *testing.T) string {
	t.Helper()
	id, _ := w.p.CreateServer(w.admin, w.d.NodeID, w.owner.ID)
	w.exec(t, `UPDATE servers.servers SET provisioning = 'ready', install_state = 'skipped', runtime_state = 'offline', backup_limit = 5 WHERE id = $1`, id)
	return id
}

func (w *world) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := w.p.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (w *world) str(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var s string
	if err := w.p.Pool.QueryRow(t.Context(), sql, args...).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// connect is the node: it answers the commands of links and downloads.
func (w *world) connect(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := w.d.Client().Connect(ctx)
	if err == nil {
		err = stream.SendHeaders()
	}
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			m, err := stream.Receive()
			if err != nil {
				return
			}
			cmd := m.GetCommand()
			if cmd.GetGrantLinkToken() == nil && cmd.GetPrepareBackupDownload() == nil {
				continue
			}
			w.mu.Lock()
			w.seen = append(w.seen, cmd)
			answer := w.answer
			w.mu.Unlock()
			if code, ok := answer(cmd); ok {
				res := paneltest.Result(cmd.GetCommandId(), code)
				res.GetCommandResult().CompletedAt = timestamppb.New(w.p.Clock.Now())
				if err := stream.Send(res); err != nil {
					return
				}
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = stream.Close()
		<-done
	})
	registry, ok := w.p.App.Registry.(*nodelink.MemRegistry)
	if !ok {
		t.Fatal("unexpected registry")
	}
	paneltest.Eventually(t, 20*time.Second, "the stream of the node", func() bool { return registry.Connected(w.d.NodeID) })
}

func (w *world) answers(a answerFunc) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.answer = a
}

// grants are the link tokens the node got, oldest first.
func (w *world) grants() []*daemonv1.GrantLinkToken {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []*daemonv1.GrantLinkToken
	for _, c := range w.seen {
		if g := c.GetGrantLinkToken(); g != nil {
			out = append(out, g)
		}
	}
	return out
}

// as is a request of u with a session.
func (w *world) as(t *testing.T, u paneltest.User) (context.Context, authz.Subject) {
	t.Helper()
	sess, _, err := w.p.App.Auth.Authenticate(t.Context(), secret.New(w.p.Login(u)))
	if err != nil {
		t.Fatal(err)
	}
	return auth.WithSession(t.Context(), sess), paneltest.Subject(u)
}

func (w *world) subuser(t *testing.T, name string, perms ...string) paneltest.User {
	t.Helper()
	u := w.p.CreateUser(name, false)
	w.exec(t, `INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, $4, now(), now())`,
		ids.New(ids.Subuser), w.server, u.ID, perms)
	return u
}

func (w *world) rows(t *testing.T) string {
	t.Helper()
	return w.str(t, `SELECT count(*)::text FROM linktokens.link_tokens`)
}

// states are the links by state, for example "2 active 1 ended".
func (w *world) states(t *testing.T) string {
	t.Helper()
	return w.str(t, `SELECT coalesce(string_agg(n || ' ' || state, ' ' ORDER BY state), '') FROM (SELECT state, count(*) AS n FROM linktokens.link_tokens GROUP BY state) x`)
}

// backup is a finished backup of the server in a repository of the node.
func (w *world) backup(t *testing.T) string {
	t.Helper()
	s := w.p.App.Backups
	if _, err := s.SaveTarget(t.Context(), paneltest.Subject(w.p.CreateUser("backup-admin", true)), "", backups.TargetInput{Name: "local", Kind: openapi.NodeLocal, IsDefault: true}); err != nil {
		t.Fatal(err)
	}
	var repo string
	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		r, err := s.EnsureRepositoryTx(t.Context(), tx, w.server)
		if err != nil {
			return err
		}
		repo = r.ID
		if _, err = tx.Exec(t.Context(), `UPDATE backups.repositories SET state = 'ready', credential_ready = true WHERE id = $1`, repo); err != nil {
			return err
		}
		// The repository counts as created: the job that creates it would hold it.
		_, err = tx.Exec(t.Context(), `DELETE FROM river_job WHERE args->>'repository_id' = $1`, repo)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	id := ids.New(ids.Backup)
	w.exec(t, `INSERT INTO backups.backups (id, repository_id, server_id, name, state, snapshot_id, description, created_at) VALUES ($1, $2, $3, 'link', 'succeeded', $4, $5, $6)`,
		id, repo, w.server, strings.Repeat("a", 64), []byte(`{"format":"halvo.server-description/v1"}`), w.p.Clock.Now())
	return id
}

func fileDownload(path string) linktokens.Target {
	return linktokens.Target{Operation: linktokens.FileDownload, Path: path}
}

func fileUpload(dir string) linktokens.Target {
	return linktokens.Target{Operation: linktokens.FileUpload, Path: dir}
}

func backupDownload(id string) linktokens.Target {
	return linktokens.Target{Operation: linktokens.BackupDownload, BackupID: id}
}

// tokenOf checks that link opens operation of the contract on the node and
// returns its token.
func tokenOf(t *testing.T, link linktokens.Link, operation, server, backup string) string {
	t.Helper()
	endpoints := datapath.LinkEndpoints()
	i := slices.IndexFunc(endpoints, func(e datapath.Endpoint) bool { return e.OperationID == operation })
	if i < 0 {
		t.Fatalf("no link endpoint %s", operation)
	}
	want := nodeURL + strings.NewReplacer("{server_id}", server, "{backup_id}", backup).Replace(endpoints[i].Path)
	base, query, _ := strings.Cut(link.URL.Reveal(), "?")
	values, err := url.ParseQuery(query)
	if err != nil || base != want || len(values) != 1 || len(values[endpoints[i].CredentialQuery]) != 1 {
		t.Fatalf("%s: unexpected link to %s with %d parameters, %v", operation, base, len(values), err)
	}
	if _, _, err := tokens.ParseLinkQuery(query); err != nil {
		t.Fatal(err)
	}
	return values.Get(endpoints[i].CredentialQuery)
}

// databaseText is every row of every table as text.
func databaseText(t *testing.T, p *paneltest.Panel) string {
	t.Helper()
	rows, err := p.Pool.Query(t.Context(), `SELECT quote_ident(schemaname) || '.' || quote_ident(tablename) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema')`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) < 50 {
		t.Fatalf("%d tables, %v", len(tables), err)
	}
	var b strings.Builder
	for _, table := range tables {
		var text string
		if err := p.Pool.QueryRow(t.Context(), `SELECT coalesce(string_agg(x::text, E'\n'), '') FROM `+table+` x`).Scan(&text); err != nil {
			t.Fatal(err)
		}
		b.WriteString(text + "\n")
	}
	return b.String()
}

// A link opens exactly its operation on the node of the server. The node gets
// what the user may do and the hash of the token; the token itself is in the
// returned URL and nowhere else: not in the database, a queued job, a command
// or a log line.
//
// Task: TASK-0615 AC-01 AC-03 AC-05
func TestTASK0615MintLinks(t *testing.T) {
	w := newWorld(t, true)
	backup := w.backup(t)
	creator := w.subuser(t, "link-creator", "server.files.read", "server.files.create")
	now := w.p.Clock.Now()
	var secrets, hashes []string
	for _, tc := range []struct {
		name, operation string
		user            paneltest.User
		target          linktokens.Target
		want            *daemonv1.GrantLinkToken
	}{
		{"file", "linkDownloadFile", w.owner, fileDownload("logs/latest.log"),
			&daemonv1.GrantLinkToken{Operation: daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_DOWNLOAD, Path: "logs/latest.log"}},
		{"upload that may replace", "linkUploadFiles", w.owner, fileUpload("plugins"),
			&daemonv1.GrantLinkToken{Operation: daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_UPLOAD, Path: "plugins", Replace: true}},
		{"upload that may only create", "linkUploadFiles", creator, fileUpload("."),
			&daemonv1.GrantLinkToken{Operation: daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_UPLOAD, Path: "."}},
		{"backup", "linkDownloadBackup", w.owner, backupDownload(backup),
			&daemonv1.GrantLinkToken{Operation: daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_BACKUP_DOWNLOAD, BackupId: backup}},
	} {
		ctx, subj := w.as(t, tc.user)
		link, err := w.s.Mint(ctx, subj, w.server, tc.target)
		if err != nil {
			t.Fatalf("%s: %v\n%s", tc.name, err, w.p.Logs.String())
		}
		token := tokenOf(t, link, tc.operation, w.server, backup)
		hash := tokens.HashOpaque(secret.New(token))
		grants := w.grants()
		got := grants[len(grants)-1]
		if string(got.GetTokenSha256()) != string(hash[:]) || got.GetNodeId() != w.d.NodeID || got.GetServerId() != w.server || got.GetUserId() != tc.user.ID ||
			got.GetOperation() != tc.want.GetOperation() || got.GetPath() != tc.want.GetPath() || got.GetReplace() != tc.want.GetReplace() || got.GetBackupId() != tc.want.GetBackupId() ||
			got.GetAuthVersion() != 1 || got.GetGrantGeneration() < 1 || !got.GetExpiresAt().AsTime().Equal(link.ExpiresAt.Truncate(time.Microsecond)) {
			t.Fatalf("%s: the node got %v", tc.name, got)
		}
		limit := now.Add(tokens.LinkLifetime)
		if tc.target.Operation == linktokens.BackupDownload {
			limit = now.Add(tokens.DataPathLifetime)
			prepared := w.prepared(t)
			if got.GetDownloadJti() == "" || got.GetDownloadJti() != prepared.GetTokenJti() || prepared.GetResumableExport() || prepared.GetExpiresAt().AsTime().Before(got.GetExpiresAt().AsTime()) {
				t.Fatalf("the link does not open the prepared download: %v, %v", got, prepared)
			}
		} else if got.GetDownloadJti() != "" {
			t.Fatalf("%s: names a download", tc.name)
		}
		if !link.ExpiresAt.Equal(limit) {
			t.Fatalf("%s: expires at %s, want %s", tc.name, link.ExpiresAt, limit)
		}
		if s := fmt.Sprintf("%v %+v %#v", link, link, link); strings.Contains(s, token) {
			t.Fatalf("%s: a printed link shows its token", tc.name)
		}
		random := strings.Split(token, "_")
		secrets = append(secrets, token, random[len(random)-2], hex.EncodeToString([]byte(token)))
		hashes = append(hashes, hex.EncodeToString(hash[:]))
	}

	w.mu.Lock()
	places := map[string]string{"log": w.p.Logs.String(), "database": databaseText(t, w.p), "commands": fmt.Sprint(w.seen)}
	w.mu.Unlock()
	for place, text := range places {
		for i, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("the %s holds the token of link %d", place, i/3)
			}
		}
	}
	for i, h := range hashes {
		if strings.Count(places["database"], h) != 1 {
			t.Errorf("the database holds the hash of link %d %d times", i, strings.Count(places["database"], h))
		}
	}
}

func (w *world) prepared(t *testing.T) *daemonv1.PrepareBackupDownload {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range slices.Backward(w.seen) {
		if p := c.GetPrepareBackupDownload(); p != nil {
			return p
		}
	}
	t.Fatal("no download was prepared")
	return nil
}

// A link is refused where the native request is, with its error, and before the
// node is looked at. A node on an older minor answers feature_unavailable.
// Nothing is stored or sent, and no backup download is prepared.
//
// Task: TASK-0615 AC-06
func TestTASK0615MintRefuses(t *testing.T) {
	w := newWorld(t, false)
	backup := w.backup(t)
	stranger := w.p.CreateUser("link-stranger", false)
	lister := w.subuser(t, "link-lister", "server.files.read", "server.files.update", "server.backups.read")
	node := func(set string) func(*testing.T) {
		return func(t *testing.T) { w.exec(t, `UPDATE infra.nodes SET `+set+` WHERE id = $1`, w.d.NodeID) }
	}
	all := []linktokens.Target{fileDownload("a.txt"), fileUpload("."), backupDownload(backup)}
	for _, tc := range []struct {
		name    string
		user    paneltest.User
		server  string
		setup   func(*testing.T)
		targets []linktokens.Target
		want    apierrors.Code
	}{
		{"no access", stranger, w.server, nil, all, apierrors.NotFound},
		{"no server", w.owner, ids.New(ids.Server), nil, all, apierrors.NotFound},
		{"no permission", lister, w.server, nil, all, apierrors.Forbidden},
		{"no backup", w.owner, w.server, nil, []linktokens.Target{backupDownload(ids.New(ids.Backup)), backupDownload("../x")}, apierrors.NotFound},
		{"bad path", w.owner, w.server, nil, []linktokens.Target{fileDownload(""), fileDownload("."), fileDownload("../a"), fileUpload("/etc"), fileUpload(""),
			{Operation: linktokens.FileDownload, Path: "a", BackupID: backup}, {Operation: linktokens.BackupDownload, Path: "a", BackupID: backup}, {Path: "a"}}, apierrors.ValidationFailed},
		{"maintenance", w.owner, w.server, node(`maintenance_mode = true`), all, apierrors.NodeMaintenance},
		{"old node", w.owner, w.server, node(`maintenance_mode = false, contract_version = 'v1.12'`), all, apierrors.FeatureUnavailable},
		{"no access, old node", stranger, w.server, nil, all, apierrors.NotFound},
		{"no permission, old node", lister, w.server, nil, all, apierrors.Forbidden},
		{"offline", w.owner, w.server, node(`contract_version = 'v1.13', last_seen_at = NULL`), all, apierrors.NodeOffline},
	} {
		if tc.setup != nil {
			tc.setup(t)
		}
		ctx, subj := w.as(t, tc.user)
		for _, target := range tc.targets {
			if _, err := w.s.Mint(ctx, subj, tc.server, target); problem.CodeOf(err) != tc.want {
				t.Errorf("%s, %s: %v, want %s", tc.name, target.Operation, err, tc.want)
			}
		}
	}
	if got := w.rows(t) + w.str(t, `SELECT ' ' || (SELECT count(*) FROM backups.downloads) || ' ' || (SELECT count(*) FROM river_job WHERE kind = 'linktokens.deliver')`); got != "0 0 0" {
		t.Errorf("refused requests left %s rows", got)
	}
}

// The same request without a session of the user makes no link.
//
// Task: TASK-0615 AC-06
func TestAttackMintNeedsTheCredentialOfTheUser(t *testing.T) {
	w := newWorld(t, false)
	_, owner := w.as(t, w.owner)
	other, _ := w.as(t, w.p.CreateUser("link-other", false))
	for name, ctx := range map[string]context.Context{"none": t.Context(), "another user": other} {
		if _, err := w.s.Mint(ctx, owner, w.server, fileDownload("a.txt")); problem.CodeOf(err) != apierrors.Unauthorized {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The paths a link takes are those the node takes (internal/daemon/fs).
//
// Task: TASK-0615 AC-03
func TestTASK0615ValidPath(t *testing.T) {
	long, deep := strings.Repeat("n", 255), strings.Repeat("d/", 63)+"f"
	for p, want := range map[string]bool{
		"a": true, "a/b.txt": true, ".hidden": true, "ä b": true, long: true, deep: true,
		"": false, ".": false, "..": false, "/a": false, "a/": false, "a//b": false, "a/./b": false, "a/../b": false, `a\b`: false, "a\x00": false, "a\xff": false,
		long + "n": false, "d/" + deep: false, ".halvo-tmp/x": false, strings.Repeat(strings.Repeat("n", 200)+"/", 21) + "f": false,
	} {
		if linktokens.ValidPath(p) != want {
			t.Errorf("%.40q: want %v", p, want)
		}
	}
}

// A revocation while the node has not answered yet ends the pending link:
// its delivery ends and a late answer revives nothing. The request looks again
// with the new permissions: who kept the access gets a link with the new
// versions, who lost it the native error.
//
// Task: TASK-0615 AC-04
func TestAttackRevocationDropsPendingLinks(t *testing.T) {
	w := newWorld(t, true)
	member := w.subuser(t, "link-member", "server.files.read", "server.files.read_content")
	revokeThenWait := func(sql string, args ...any) {
		first := true
		w.answers(func(*daemonv1.Command) (string, bool) {
			if !first {
				return "", true
			}
			first = false
			if _, err := w.p.Pool.Exec(context.Background(), sql, args...); err != nil {
				t.Error(err)
			}
			return "", false
		})
	}

	ctx, subj := w.as(t, w.owner)
	revokeThenWait(`UPDATE servers.servers SET grant_generation = grant_generation + 1 WHERE id = $1`, w.server)
	if _, err := w.s.Mint(ctx, subj, w.server, fileDownload("a.txt")); err != nil {
		t.Fatal(err)
	}
	g := w.grants()
	if len(g) != 2 || g[1].GetGrantGeneration() != g[0].GetGrantGeneration()+1 || string(g[0].GetTokenSha256()) == string(g[1].GetTokenSha256()) || w.states(t) != "1 active 1 ended" {
		t.Fatalf("the node got %v, %s", g, w.states(t))
	}
	w.mu.Lock()
	late := w.seen[0].GetCommandId()
	w.mu.Unlock()
	if _, err := w.p.App.NodeLink.Process(t.Context(), w.d.NodeID, 1, paneltest.Result(late, "")); err != nil {
		t.Fatal(err)
	}
	if state := w.str(t, `SELECT state FROM linktokens.link_tokens WHERE command_id = $1`, late); state != "ended" {
		t.Fatal("a late answer revived a revoked link")
	}

	ctx, subj = w.as(t, member)
	revokeThenWait(`WITH gone AS (DELETE FROM authz.subusers WHERE user_id = $2) UPDATE servers.servers SET grant_generation = grant_generation + 1 WHERE id = $1`, w.server, member.ID)
	if _, err := w.s.Mint(ctx, subj, w.server, fileDownload("a.txt")); problem.CodeOf(err) != apierrors.NotFound {
		t.Fatalf("a removed member: %v", err)
	}
	if n := len(w.grants()); n != 3 || w.states(t) != "3 ended" {
		t.Fatalf("the node got %d links, %s", n, w.states(t))
	}
}

// Every event of S-03 changes a version or deletes the user or the server, and
// each of these ends the links concerned and no other. The rows stay, because
// the node may hold the links.
//
// Task: TASK-0615 AC-04
func TestTASK0615TriggersEndTheLinksOfARevokedAccess(t *testing.T) {
	w := newWorld(t, false)
	fill := func() {
		w.exec(t, `DELETE FROM linktokens.link_tokens`)
		for i, r := range [][2]string{{"srv_a", "usr_a"}, {"srv_a", "usr_b"}, {"srv_b", "usr_a"}} {
			w.insert(t, fmt.Sprint("cmd_", i), strings.ReplaceAll(r[0], "srv_a", w.server), strings.ReplaceAll(r[1], "usr_a", w.owner.ID), "active", 1, time.Minute)
		}
	}
	left := func() string {
		return w.str(t, `SELECT coalesce(string_agg(command_id, ' ' ORDER BY command_id), '') FROM linktokens.link_tokens WHERE state <> 'ended'`)
	}
	for _, tc := range []struct{ name, sql, id, want string }{
		{"unrelated change of the user", `UPDATE auth.users SET email_verified = NOT email_verified WHERE id = $1`, w.owner.ID, "cmd_0 cmd_1 cmd_2"},
		{"revoked user", `UPDATE auth.users SET auth_version = auth_version + 1 WHERE id = $1`, w.owner.ID, "cmd_1"},
		{"unrelated change of the server", `UPDATE servers.servers SET backup_limit = 1 WHERE id = $1`, w.server, "cmd_0 cmd_1 cmd_2"},
		{"revoked server", `UPDATE servers.servers SET grant_generation = grant_generation + 1 WHERE id = $1`, w.server, "cmd_2"},
	} {
		fill()
		w.exec(t, tc.sql, tc.id)
		if got := left(); got != tc.want || w.rows(t) != "3" {
			t.Errorf("%s: %q stayed open, want %q; %s rows", tc.name, got, tc.want, w.rows(t))
		}
	}

	// A row somebody else holds does not hold back the revocation.
	fill()
	if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `SELECT 1 FROM linktokens.link_tokens WHERE command_id = 'cmd_0' FOR UPDATE`); err != nil {
			return err
		}
		return db.InTx(t.Context(), w.p.Pool, func(other pgx.Tx) error {
			_, err := other.Exec(t.Context(), `SET LOCAL lock_timeout = '5s'`)
			if err == nil {
				_, err = other.Exec(t.Context(), `UPDATE auth.users SET auth_version = auth_version + 1 WHERE id = $1`, w.owner.ID)
			}
			return err
		})
	}); err != nil {
		t.Fatal(err)
	}
	if got := left(); got != "cmd_0 cmd_1" {
		t.Errorf("%q stayed", got)
	}
}

// A link whose permission was checked with other versions than those of the
// locked user and server is not stored.
//
// Task: TASK-0615 AC-04
func TestAttackStaleCheckStoresNoLink(t *testing.T) {
	w := newWorld(t, false)
	w.exec(t, `UPDATE servers.servers SET grant_generation = 5 WHERE id = $1`, w.server)
	ctx, subj := w.as(t, w.owner)
	for _, tc := range []struct {
		name             string
		user, generation int64
	}{
		{"older server", 1, 4},
		{"newer server", 1, 6},
		{"older user", 0, 5},
		{"newer user", 2, 5},
	} {
		if err := w.s.Insert(ctx, subj, w.server, tc.user, tc.generation); problem.CodeOf(err) != apierrors.Conflict || w.rows(t) != "0" {
			t.Errorf("%s: %v, %s rows", tc.name, err, w.rows(t))
		}
	}
	if err := w.s.Insert(ctx, subj, w.server, 1, 5); err != nil || w.rows(t) != "1" {
		t.Errorf("current: %v, %s rows", err, w.rows(t))
	}
}

// insert stores a link made age ago, with the lifetime of a file link.
func (w *world) insert(t *testing.T, id, server, user, state string, generation int64, age time.Duration) {
	t.Helper()
	at := w.p.Clock.Now().Add(-age)
	w.exec(t, `INSERT INTO linktokens.link_tokens (command_id, token_sha256, node_id, epoch, server_id, user_id, owner_id, operation, path, replace, backup_id, download_jti, auth_version, grant_generation, state, created_at, expires_at)
 VALUES ($1, sha256($1::text::bytea), $2, $3, $4, $5, $6, 'file_download', 'a.txt', false, '', '', 1, $7, $8, $9, $10)`,
		id, w.d.NodeID, w.d.Epoch, server, user, w.owner.ID, generation, state, at, at.Add(tokens.LinkLifetime))
}

type sender struct {
	epoch int64
	cmds  []*daemonv1.Command
	err   error
}

func (s *sender) SendEpoch(_ context.Context, _ string, epoch int64, cmd *daemonv1.Command) error {
	s.epoch, s.cmds = epoch, append(s.cmds, cmd)
	return s.err
}

// A pending link is sent until the node answers, also to a node that was not
// connected, and never once its user, its server or its node changed or nobody
// waits for it any more, whatever became of the triggers.
//
// Task: TASK-0615 AC-04
func TestAttackDeliverSendsOnlyCurrentLinks(t *testing.T) {
	w := newWorld(t, false)
	generation := int64(1)
	if err := w.p.Pool.QueryRow(t.Context(), `SELECT grant_generation FROM servers.servers WHERE id = $1`, w.server).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, state, change string
		age                 time.Duration
		sent, done          bool
		after               string
	}{
		{name: "current", state: "pending", sent: true, after: "1 pending"},
		{name: "answered", state: "active", done: true, after: "1 active"},
		{name: "older user", state: "pending", change: `UPDATE linktokens.link_tokens SET auth_version = 9`, done: true, after: "1 ended"},
		{name: "older server", state: "pending", change: `UPDATE linktokens.link_tokens SET grant_generation = 9`, done: true, after: "1 ended"},
		{name: "enrolled again", state: "pending", change: `UPDATE linktokens.link_tokens SET epoch = epoch + 1`, done: true, after: "1 ended"},
		{name: "another node", state: "pending", change: `UPDATE linktokens.link_tokens SET node_id = 'node_other'`, done: true, after: "1 ended"},
		{name: "given up", state: "pending", age: 10 * time.Second, done: true, after: "1 ended"},
	} {
		w.exec(t, `DELETE FROM linktokens.link_tokens`)
		id := ids.New(ids.Command)
		w.insert(t, id, w.server, w.owner.ID, tc.state, generation, tc.age)
		if tc.change != "" {
			w.exec(t, tc.change)
		}
		out := &sender{err: errors.New("not connected")}
		w.s.Sender = out
		done, err := w.s.Deliver(t.Context(), id)
		if err != nil || done != tc.done || (len(out.cmds) == 1) != tc.sent || w.states(t) != tc.after {
			t.Errorf("%s: done %v, %d sent, %s, %v", tc.name, done, len(out.cmds), w.states(t), err)
		}
		if tc.sent && (out.cmds[0].GetCommandId() != id || fmt.Sprint(out.epoch) != fmt.Sprint(w.d.Epoch)) {
			t.Errorf("%s: sent %v to enrollment %d", tc.name, out.cmds[0], out.epoch)
		}
	}
	if done, err := w.s.Deliver(t.Context(), ids.New(ids.Command)); !done || err != nil {
		t.Errorf("a removed link: %v %v", done, err)
	}
}

// Only the node and the enrollment a link was sent to answer for it, and only
// once.
//
// Task: TASK-0615 AC-03
func TestAttackOnlyTheNodeOfTheLinkAnswers(t *testing.T) {
	w := newWorld(t, false)
	other := w.p.EnrollNode("links-other")
	other.Contract = infra.DeleteFilesContractVersion
	other.MustHello(t)
	id := ids.New(ids.Command)
	w.insert(t, id, w.server, w.owner.ID, "pending", 1, 0)
	state := func() string {
		return w.str(t, `SELECT state || coalesce(' ' || error_code, '') FROM linktokens.link_tokens WHERE command_id = $1`, id)
	}
	apply := func(node string, epoch int64, code string) (found bool) {
		t.Helper()
		if err := db.InTx(t.Context(), w.p.Pool, func(tx pgx.Tx) (err error) {
			found, err = w.s.ApplyResultTx(t.Context(), tx, node, epoch, paneltest.ResultMsg(id, code))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if apply(other.NodeID, 1, "") || apply(w.d.NodeID, 2, "") || state() != "pending" {
		t.Fatalf("another node answered: %s", state())
	}
	if _, err := w.p.App.NodeLink.Process(t.Context(), other.NodeID, 1, paneltest.Result(id, "")); err != nil || state() != "pending" {
		t.Fatalf("another node answered: %s, %v", state(), err)
	}
	if !apply(w.d.NodeID, 1, "made_up_code") || state() != "refused internal" {
		t.Fatalf("an unknown code: %s", state())
	}
	if !apply(w.d.NodeID, 1, "") || state() != "refused internal" {
		t.Fatalf("a repeated answer: %s", state())
	}
}

// A node that refuses or does not answer gives no link, and nothing stays to be
// delivered or used. What stays counts until it expires.
//
// Task: TASK-0615 AC-02
func TestTASK0615NoLinkWithoutTheNode(t *testing.T) {
	w := newWorld(t, true)
	backup := w.backup(t)
	ctx, subj := w.as(t, w.owner)
	refuse := func(link, prepare string) answerFunc {
		return func(cmd *daemonv1.Command) (string, bool) {
			code := prepare
			if cmd.GetGrantLinkToken() != nil {
				code = link
			}
			return code, code != "silent"
		}
	}
	for _, tc := range []struct {
		name   string
		answer answerFunc
		target linktokens.Target
		want   apierrors.Code
		after  string
	}{
		{"full node", refuse("rate_limited", ""), fileDownload("a"), apierrors.RateLimited, "1 refused"},
		{"server elsewhere", refuse("not_found", ""), fileUpload("."), apierrors.ServerNotReady, "1 refused"},
		{"other refusal", refuse("validation_failed", ""), fileDownload("a"), apierrors.OperationInterrupted, "1 refused"},
		{"no answer", refuse("silent", ""), fileDownload("a"), apierrors.NodeOffline, "1 ended"},
		{"backup not prepared", refuse("", "backup_interrupted"), backupDownload(backup), apierrors.BackupInterrupted, ""},
		{"backup link refused", refuse("validation_failed", ""), backupDownload(backup), apierrors.OperationInterrupted, "1 refused"},
	} {
		w.s.SetWaits(20*time.Second, 20*time.Second)
		if tc.want == apierrors.NodeOffline {
			w.s.SetWaits(300*time.Millisecond, 20*time.Second)
		}
		w.answers(tc.answer)
		w.exec(t, `DELETE FROM linktokens.link_tokens`)
		link, err := w.s.Mint(ctx, subj, w.server, tc.target)
		if problem.CodeOf(err) != tc.want || link.URL.Reveal() != "" {
			t.Errorf("%s: %v, want %s", tc.name, err, tc.want)
		}
		if got := w.states(t); got != tc.after {
			t.Errorf("%s: %q stayed, want %q", tc.name, got, tc.after)
		}
	}
	if n := w.str(t, `SELECT count(*)::text FROM backups.downloads WHERE state <> 'failed' OR token_envelope IS NOT NULL AND error_code = 'operation_canceled'`); n != "0" {
		t.Errorf("%s prepared downloads stayed", n)
	}
}

// heldInserter keeps the transactions that queue a delivery open.
type heldInserter struct {
	linktokens.Inserter
	arrived chan struct{}
	release chan struct{}
}

func (i heldInserter) InsertTx(ctx context.Context, tx pgx.Tx, args river.JobArgs, opts *river.InsertOpts) error {
	i.arrived <- struct{}{}
	<-i.release
	return i.Inserter.InsertTx(ctx, tx, args, opts)
}

// A second request waits for the one that takes the last place: of a server,
// of one user there, or of the owner of several servers on the node.
//
// Task: TASK-0615 AC-02 (S-09, S-11)
func TestAttackLastPlaceIsTakenOnce(t *testing.T) {
	w := newWorld(t, false)
	ctx, subj := w.as(t, w.owner)
	other := w.newServer(t)
	w.exec(t, `UPDATE servers.servers SET grant_generation = 2`)
	inserter := w.s.Inserter
	for _, tc := range []struct {
		name, server, user string // of the links that are there
		limit              int
		second             string // the server of the second request
	}{
		{"server", w.server, "usr_other", linktokens.MaxPerServer, w.server},
		{"user of a server", w.server, w.owner.ID, linktokens.MaxPerMember, w.server},
		{"owner", "srv_gone", "usr_other", linktokens.MaxPerOwner, other},
	} {
		w.exec(t, `DELETE FROM linktokens.link_tokens`)
		w.insert(t, "seed", tc.server, tc.user, "ended", 2, 0)
		w.fill(t, tc.limit-1)
		held := heldInserter{Inserter: inserter, arrived: make(chan struct{}, 2), release: make(chan struct{})}
		w.s.Inserter = held
		first, second := make(chan error, 1), make(chan error, 1)
		go func() { first <- w.s.Insert(ctx, subj, w.server, 1, 2) }()
		select {
		case <-held.arrived:
		case err := <-first:
			t.Fatalf("%s: the first request: %v", tc.name, err)
		}
		go func() { second <- w.s.Insert(ctx, subj, tc.second, 1, 2) }()
		paneltest.Eventually(t, 20*time.Second, "the second request", func() bool {
			return len(held.arrived) == 1 || w.str(t, `SELECT count(*)::text FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == "1"
		})
		close(held.release)
		if err := <-first; err != nil {
			t.Errorf("%s: the first request: %v", tc.name, err)
		}
		if err := <-second; problem.CodeOf(err) != apierrors.RateLimited {
			t.Errorf("%s: the second request: %v", tc.name, err)
		}
		if got := w.rows(t); got != fmt.Sprint(tc.limit) {
			t.Errorf("%s: %s links", tc.name, got)
		}
	}
}

// The node may hold a link whatever became of it on the panel, so one that was
// given up or revoked keeps its place until it expires: no user can put more
// links on a node than the limits say.
//
// Task: TASK-0615 AC-02 AC-04 (S-09, S-11)
func TestAttackGivenUpAndRevokedLinksKeepTheirPlace(t *testing.T) {
	w := newWorld(t, true)
	base, subj := w.as(t, w.owner)
	const rounds = 3
	for range rounds { // the client goes away once the node has the link
		ctx, cancel := context.WithCancel(base)
		w.answers(func(*daemonv1.Command) (string, bool) { cancel(); return "", true })
		if _, err := w.s.Mint(ctx, subj, w.server, fileDownload("a")); err == nil {
			t.Fatal("a link for a client that is gone")
		}
		cancel()
	}
	w.answers(takesAll)
	for range rounds { // a change of a subuser
		if _, err := w.s.Mint(base, subj, w.server, fileDownload("a")); err != nil {
			t.Fatal(err)
		}
		w.exec(t, `UPDATE servers.servers SET grant_generation = grant_generation + 1 WHERE id = $1`, w.server)
	}
	if held := len(w.grants()); held != 2*rounds || w.states(t) != fmt.Sprint(held, " ended") {
		t.Fatalf("the node took %d links, the panel counts %s", held, w.states(t))
	}
	w.exec(t, `UPDATE linktokens.link_tokens SET command_id = 'seed' WHERE command_id = (SELECT min(command_id) FROM linktokens.link_tokens)`)
	w.fill(t, linktokens.MaxPerMember-2*rounds+1)
	if _, err := w.s.Mint(base, subj, w.server, fileDownload("a")); problem.CodeOf(err) != apierrors.RateLimited {
		t.Errorf("a full share of ended links: %v", err)
	}
	if n := len(w.grants()); n != 2*rounds {
		t.Errorf("the node got %d links", n)
	}
	w.exec(t, `UPDATE linktokens.link_tokens SET created_at = created_at - interval '15 minutes', expires_at = expires_at - interval '15 minutes'`)
	if _, err := w.s.Mint(base, subj, w.server, fileDownload("a")); err != nil {
		t.Errorf("after they expired: %v", err)
	}
}

// One owner gets a quarter of the places of a node, over all of the servers and
// all of the users there, and takes none from another owner or another node.
// One user of a server gets a quarter of its places and takes none from its
// owner.
//
// Task: TASK-0615 AC-02 (S-09)
func TestAttackSharesOfAnOwnerAndAMember(t *testing.T) {
	w := newWorld(t, false)
	ctx, subj := w.as(t, w.owner)
	w.exec(t, `UPDATE servers.servers SET grant_generation = 2`)
	insert := func(ctx context.Context, subj authz.Subject, server string) apierrors.Code {
		if err := w.s.Insert(ctx, subj, server, 1, 2); err != nil {
			return problem.CodeOf(err)
		}
		return ""
	}
	if linktokens.MaxPerOwner*4 != tokens.LinksPerNode || linktokens.MaxPerMember*4 != linktokens.MaxPerServer {
		t.Fatal("the shares are no quarters")
	}

	member := w.subuser(t, "link-greedy", "server.files.read", "server.files.read_content")
	w.exec(t, `UPDATE servers.servers SET grant_generation = 2`)
	memberCtx, memberSubj := w.as(t, member)
	w.insert(t, "seed", w.server, member.ID, "active", 2, 0)
	w.fill(t, linktokens.MaxPerMember)
	if got := insert(memberCtx, memberSubj, w.server); got != apierrors.RateLimited {
		t.Errorf("a member over the share: %q", got)
	}
	if got := insert(ctx, subj, w.server); got != "" {
		t.Errorf("the owner beside a full member: %q", got)
	}

	// 17 servers with links of nine users each, all of one owner.
	w.exec(t, `DELETE FROM linktokens.link_tokens`)
	w.insert(t, "seed", "srv_x", "usr_x", "active", 2, 0)
	w.fill(t, linktokens.MaxPerOwner)
	w.exec(t, `UPDATE linktokens.link_tokens SET server_id = 'srv_' || abs(hashtext(command_id)) % 17, user_id = 'usr_' || abs(hashtext(command_id)) % 9`)
	if got := insert(ctx, subj, w.server); got != apierrors.RateLimited {
		t.Errorf("an owner over the share: %q", got)
	}
	neighbor := w.p.CreateUser("link-neighbor", false)
	w.exec(t, `UPDATE servers.servers SET owner_id = $2 WHERE id = $1`, w.server, neighbor.ID)
	neighborCtx, neighborSubj := w.as(t, neighbor)
	if got := insert(neighborCtx, neighborSubj, w.server); got != "" {
		t.Errorf("another owner on the same node: %q", got)
	}
	w.exec(t, `UPDATE servers.servers SET owner_id = $2 WHERE id = $1`, w.server, w.owner.ID)
	w.exec(t, `UPDATE linktokens.link_tokens SET node_id = 'node_other'`)
	if got := insert(ctx, subj, w.server); got != "" {
		t.Errorf("links of the owner on another node count: %q", got)
	}
}

// fill copies the link "seed" until there are n.
func (w *world) fill(t *testing.T, n int) {
	t.Helper()
	w.exec(t, `INSERT INTO linktokens.link_tokens SELECT 'fill_' || n, sha256(('fill_' || n)::bytea), node_id, epoch, server_id, user_id, owner_id, operation, path, replace, backup_id, download_jti, auth_version, grant_generation, state, error_code, created_at, expires_at
 FROM linktokens.link_tokens, generate_series(2, $1::int) n WHERE command_id = 'seed'`, n)
}

// The limit of a server holds for whole requests at the same moment, and expired
// links do not count. The limit of a user counts all servers.
//
// Task: TASK-0615 AC-02
func TestTASK0615Limits(t *testing.T) {
	w := newWorld(t, true)
	ctx, subj := w.as(t, w.owner)
	other := w.newServer(t)
	fill := func(n int, server, user string, age time.Duration) {
		w.insert(t, "seed", server, user, "active", 1, age)
		w.fill(t, n)
	}
	mint := func(server string) error {
		_, err := w.s.Mint(ctx, subj, server, fileDownload("a"))
		return err
	}

	fill(linktokens.MaxPerServer-1, w.server, "usr_other", 0)
	const parallel = 4
	results := make(chan error, parallel)
	for range parallel {
		go func() { results <- mint(w.server) }()
	}
	made := 0
	for range parallel {
		switch err := <-results; {
		case err == nil:
			made++
		case problem.CodeOf(err) != apierrors.RateLimited:
			t.Error(err)
		}
	}
	if made != 1 {
		t.Errorf("%d links took the last place", made)
	}
	if err := mint(other); err != nil {
		t.Errorf("another server: %v", err)
	}

	w.exec(t, `DELETE FROM linktokens.link_tokens`)
	fill(linktokens.MaxPerServer, w.server, "usr_other", tokens.LinkLifetime)
	if err := mint(w.server); err != nil {
		t.Errorf("expired links count: %v", err)
	}
	if err := w.p.App.Prune(t.Context(), w.p.Pool, w.p.Clock); err != nil || w.rows(t) != "1" {
		t.Errorf("%s rows after the prune, %v", w.rows(t), err)
	}

	w.exec(t, `DELETE FROM linktokens.link_tokens`)
	fill(linktokens.MaxPerUser, "srv_other", w.owner.ID, 0)
	if err := mint(w.server); problem.CodeOf(err) != apierrors.RateLimited {
		t.Errorf("a user with links to many servers: %v", err)
	}
}
