package client_test

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/halvo/halvo/gen/compat"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/tokens"
)

// linkNode is the node of Alpha on its stream: it takes every link and
// prepares every download.
type linkNode struct {
	mu     sync.Mutex
	grants []*daemonv1.GrantLinkToken
}

// take returns the links since the last take.
func (n *linkNode) take() []*daemonv1.GrantLinkToken {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.grants
	n.grants = nil
	return out
}

func (w *world) linkNode() *linkNode {
	w.t.Helper()
	d := w.nodes[0]
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := d.Client().Connect(ctx)
	if err == nil {
		err = stream.SendHeaders()
	}
	if err != nil {
		cancel()
		w.t.Fatal(err)
	}
	n := &linkNode{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			m, err := stream.Receive()
			if err != nil {
				return
			}
			cmd := m.GetCommand()
			grant := cmd.GetGrantLinkToken()
			if grant == nil && cmd.GetPrepareBackupDownload() == nil {
				continue
			}
			if grant != nil {
				n.mu.Lock()
				n.grants = append(n.grants, grant)
				n.mu.Unlock()
			}
			res := paneltest.Result(cmd.GetCommandId(), "")
			res.GetCommandResult().CompletedAt = timestamppb.New(w.Clock.Now())
			if stream.Send(res) != nil {
				return
			}
		}
	}()
	w.t.Cleanup(func() {
		cancel()
		_ = stream.Close()
		<-done
	})
	registry, ok := w.App.Registry.(*nodelink.MemRegistry)
	if !ok {
		w.t.Fatal("unexpected registry")
	}
	paneltest.Eventually(w.t, 20*time.Second, "the stream of the node", func() bool { return registry.Connected(d.NodeID) })
	return n
}

// The answers with a link: it leads to the node of the server, the node knows
// it with exactly the server, the user, the operation and the path of the
// request, and its token is in no log.
//
// Task: TASK-0531 AC-01
// Task: TASK-0531 AC-02
func TestLinksAsRecorded(t *testing.T) {
	both(t, func(t *testing.T, d compat.Dialect) {
		w := newBackupWorld(t, d, paneltest.Options{Workers: 2})
		node := w.linkNode()
		native, uuid := w.done("Alpha", "own")
		recorded := regexp.MustCompile(`/backups/([^/]+)/download`).FindStringSubmatch(w.fixture("C63/link").Request.Path)[1]
		w.alsoOwn(recorded, uuid)
		w.only(w.member, "server.files.create", "server.files.read")
		for _, c := range []struct {
			name, path string
			user       paneltest.User
			want       *daemonv1.GrantLinkToken
		}{
			{"C30/link", "/files/download", w.owner, &daemonv1.GrantLinkToken{Operation: daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_DOWNLOAD, Path: "serve.sh"}},
			{"C40/link", "/files/upload", w.owner, &daemonv1.GrantLinkToken{Operation: daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_UPLOAD, Path: ".", Replace: true}},
			{"C40/link", "/files/upload", w.member, &daemonv1.GrantLinkToken{Operation: daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_FILE_UPLOAD, Path: "."}},
			{"C63/link", "/backups/" + native + "/download", w.owner, &daemonv1.GrantLinkToken{Operation: daemonv1.LinkTokenOperation_LINK_TOKEN_OPERATION_BACKUP_DOWNLOAD, BackupId: native}},
		} {
			node.take()
			base := "https://node1." + d.String() + ".example.com:8443/api/links/servers/" + w.servers["Alpha"] + c.path + "?" + tokens.LinkQuery + "="
			f := w.fixture(c.name)
			res := w.send(t, c.user, http.MethodGet, strings.TrimSuffix(f.Request.Path+"?"+f.Request.Query, "?"), nil)
			var got object
			res.JSON(t, &got)
			if res.Status != http.StatusOK {
				t.Fatalf("%s: %d %s", c.name, res.Status, res.Body)
			}
			link := got.attributes().text("url")
			want := object(f.Response.Body.(map[string]any))
			want.attributes()["url"] = regexpOf("^" + regexp.QuoteMeta(base) + `[^&?/]+$`)
			compare(t, c.name, "", map[string]any(got), map[string]any(want))
			if cache := res.Header.Get("Cache-Control"); cache != "no-store" {
				t.Errorf("%s: Cache-Control is %q", c.name, cache)
			}
			token := strings.TrimPrefix(link, base)
			hash := tokens.HashOpaque(secret.New(token))
			grants := node.take()
			if len(grants) != 1 {
				t.Fatalf("%s: the node got %v", c.name, grants)
			}
			if g := grants[0]; !slices.Equal(g.GetTokenSha256(), hash[:]) || g.GetNodeId() != w.nodes[0].NodeID || g.GetServerId() != w.servers["Alpha"] || g.GetUserId() != c.user.ID ||
				g.GetOperation() != c.want.GetOperation() || g.GetPath() != c.want.GetPath() || g.GetBackupId() != c.want.GetBackupId() || g.GetReplace() != c.want.GetReplace() {
				t.Errorf("%s: the node got %v, want %v", c.name, g, c.want)
			}
			if token == "" || strings.Contains(w.Logs.String(), token) {
				t.Errorf("%s: the token is in a log", c.name)
			}
		}

		// Without the permission, or for a path that leaves the server, there
		// is no link.
		node.take()
		links := w.count(`SELECT count(*) FROM linktokens.link_tokens`)
		w.only(w.member, except(everyFile, "server.files.read_content", "server.files.create")...)
		for _, path := range []string{"/files/download?file=/serve.sh", "/files/upload", "/backups/" + uuid + "/download"} {
			refused(t, path, w.send(t, w.member, http.MethodGet, w.path("Alpha")+path, nil), http.StatusForbidden, "AccessDeniedHttpException", forbidden)
		}
		for _, file := range []string{"/../../etc/passwd", "/logs/../x", "/", "//", "/a//b"} {
			res := w.send(t, w.owner, http.MethodGet, w.path("Alpha")+"/files/download?file="+file, nil)
			if res.Status != http.StatusUnprocessableEntity || !strings.Contains(string(res.Body), `"source_field":"file"`) {
				t.Errorf("a link to %q: %d %s", file, res.Status, res.Body)
			}
		}
		if n := w.count(`SELECT count(*) FROM linktokens.link_tokens`); n != links || len(node.take()) > 0 {
			t.Errorf("%d links, want %d", n, links)
		}
	})
}
