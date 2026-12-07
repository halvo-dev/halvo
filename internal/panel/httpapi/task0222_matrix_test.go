package httpapi_test

import (
	"context"
	"net/http"
	"strings"

	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// task0222Requests is moving a gateway repository off a lost node
// (TASK-0222, SPEC-0006 D115): every call moves a fresh orphaned gateway
// repository of a fresh node that never enrolled (never seen counts as
// lost) to another fresh node, so the matrix's own node, servers and
// repositories stay untouched; it runs on a sudo session of the caller
// (auth_trust: only the root admin passes).
func (w *world) task0222Requests() map[string]func(string, paneltest.User) paneltest.Request {
	fresh := func() string {
		id, _ := w.p.CreateNode("mv-" + strings.ToLower(ids.New(ids.Node)[len("node_")+18:]))
		return id
	}
	return map[string]func(string, paneltest.User) paneltest.Request{
		"moveBackupRepository": func(_ string, u paneltest.User) paneltest.Request {
			origin, dest := fresh(), fresh()
			target, repo := ids.New(ids.BackupTarget), ids.New(ids.BackupRepository)
			ctx := context.Background()
			if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.targets(id,name,kind,root,gateway_url,created_at) VALUES($1,$1,'gateway_disk','/srv/b','https://gateway.invalid',$2)`, target, w.p.Clock.Now()); err != nil {
				w.p.T.Fatal(err)
			}
			if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.repositories(id,origin_server_id,origin_server_name,node_id,target_id,path,state,server_key,credential_user,credential_password,bound_bytes,created_at)
 VALUES($1,$2,'matrix',$3,$4,$1,'ready',$5,$1,$5,1073741824,$6)`, repo, ids.New(ids.Server), origin, target, []byte("encrypted-fixture"), w.p.Clock.Now()); err != nil {
				w.p.T.Fatal(err)
			}
			return paneltest.Request{Method: http.MethodPost, Path: "/api/application/backup-repositories/" + repo + "/move", Cookie: w.mfaSudo(u),
				Body: map[string]any{"node_id": dest}}
		},
	}
}
