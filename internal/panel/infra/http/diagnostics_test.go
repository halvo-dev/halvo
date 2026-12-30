package http_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/ids"
)

const (
	diskUsagePath   = "/docker/disk-usage"
	imagePrunePath  = "/docker/image-prune"
	diagnosticsPath = "/diagnostics"
	downloadPath    = "/diagnostics/download"
)

// runsWorld is a panel that negotiates v1.13 with one connected node; the
// product constants stay as they are until every v1.13 feature is built.
type runsWorld struct {
	t     *testing.T
	p     *paneltest.Panel
	admin string // with sudo
	node  *paneltest.Daemon
	link  *paneltest.Stream
}

func newRunsWorld(t *testing.T) *runsWorld { return newRunsWorldWith(t, paneltest.Options{}) }

func newRunsWorldWith(t *testing.T, o paneltest.Options) *runsWorld {
	t.Helper()
	node, link := infra.SupportedContractVersions, nodelink.SupportedContractVersions
	infra.SupportedContractVersions = append([]string{infra.NodeOperationsContractVersion}, node...)
	nodelink.SupportedContractVersions = infra.SupportedContractVersions
	t.Cleanup(func() { infra.SupportedContractVersions, nodelink.SupportedContractVersions = node, link })
	p := paneltest.New(t, o)
	w := &runsWorld{t: t, p: p, admin: p.SudoLogin(p.CreateUser("admin", true))}
	w.node, w.link = w.connect("node", infra.NodeOperationsContractVersion)
	return w
}

func (w *runsWorld) connect(name, contract string) (*paneltest.Daemon, *paneltest.Stream) {
	w.t.Helper()
	d := w.p.EnrollNode(name)
	d.Contract = contract
	d.MustHello(w.t)
	link := d.Connect(w.t)
	w.attached(d)
	return d, link
}

func (w *runsWorld) attached(d *paneltest.Daemon) {
	w.t.Helper()
	paneltest.Eventually(w.t, 20*time.Second, "the stream is attached", func() bool {
		return w.p.App.Registry.ConnectedEpoch(d.NodeID, int64(d.Epoch)) //nolint:gosec // small
	})
}

func (w *runsWorld) do(method, nodeID, path string, body any) paneltest.Response {
	return w.p.Do(paneltest.Request{Method: method, Path: "/api/application/nodes/" + nodeID + path, Cookie: w.admin, Body: body})
}

func (w *runsWorld) want(res paneltest.Response, status int, code apierrors.Code) {
	w.t.Helper()
	if res.Status != status || res.Code() != string(code) {
		w.t.Errorf("%d %s, want %d %s", res.Status, res.Body, status, code)
	}
}

// run reads the body of a run and checks its status.
func (w *runsWorld) run(res paneltest.Response, status int) map[string]any {
	w.t.Helper()
	if res.Status != status {
		w.t.Fatalf("%d %s, want %d", res.Status, res.Body, status)
	}
	var out map[string]any
	res.JSON(w.t, &out)
	return out
}

func (w *runsWorld) get(path string) map[string]any {
	w.t.Helper()
	return w.run(w.do(http.MethodGet, w.node.NodeID, path, nil), http.StatusOK)
}

func (w *runsWorld) start(path string, body any) map[string]any {
	w.t.Helper()
	return w.run(w.do(http.MethodPost, w.node.NodeID, path, body), http.StatusAccepted)
}

func (w *runsWorld) command() *daemonv1.Command {
	w.t.Helper()
	msg, err := w.link.NextIgnoringNodeSettings(w.t)
	if err != nil {
		w.t.Fatal(err)
	}
	cmd := msg.GetCommand()
	if !cmd.GetExpiresAt().AsTime().After(w.p.Clock.Now()) {
		w.t.Fatalf("the node gets %v", msg)
	}
	return cmd
}

func (w *runsWorld) answer(res *daemonv1.CommandResult) {
	w.t.Helper()
	if err := w.link.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: res}}); err != nil {
		w.t.Fatal(err)
	}
}

// ended waits for the end of the latest run.
func (w *runsWorld) ended(path string) (run map[string]any) {
	w.t.Helper()
	paneltest.Eventually(w.t, 20*time.Second, "the run has ended", func() bool {
		run = w.get(path)
		return run["state"] != "pending"
	})
	return run
}

func (w *runsWorld) finishedAt() string { return w.p.Clock.Now().UTC().Format(time.RFC3339Nano) }

func equal(t *testing.T, what string, got, want map[string]any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %v\nwant %v", what, got, want)
	}
}

func success(cmd *daemonv1.Command) *daemonv1.CommandResult {
	return &daemonv1.CommandResult{CommandId: cmd.GetCommandId(), Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_SUCCEEDED}
}

// An admin measures the Docker disk usage: one pending run at a time, the
// node's answer as its result. Nothing is recorded.
//
// Task: TASK-0581 AC-01
func TestNodeDockerDiskUsage(t *testing.T) {
	w := newRunsWorld(t)
	before := activitytest.LastID(t, w.p.Pool)
	w.want(w.do(http.MethodGet, w.node.NodeID, diskUsagePath, nil), http.StatusNotFound, apierrors.NotFound)

	started := w.finishedAt()
	pending := map[string]any{"state": "pending", "error_type": nil, "created_at": started, "finished_at": nil, "result": nil}
	equal(t, "started", w.start(diskUsagePath, nil), pending)
	w.p.Clock.Advance(time.Second)
	equal(t, "started again", w.start(diskUsagePath, nil), pending)
	equal(t, "pending", w.get(diskUsagePath), pending)

	cmd := w.command()
	if cmd.GetReadDockerDiskUsage() == nil {
		t.Fatalf("the node gets %v", cmd)
	}
	res := success(cmd)
	res.ReadDockerDiskUsage = &daemonv1.ReadDockerDiskUsageOutcome{ContainersBytes: 10, ImagesTotal: 4, ImagesActive: 3, ImagesBytes: 5 << 40, BuildCacheBytes: 6, MeasuredAt: timestamppb.New(w.p.Clock.Now())}
	w.answer(res)
	equal(t, "succeeded", w.ended(diskUsagePath), map[string]any{"state": "succeeded", "error_type": nil, "created_at": started, "finished_at": w.finishedAt(),
		"result": map[string]any{"containers_bytes": 10.0, "images_total": 4.0, "images_active": 3.0, "images_bytes": float64(5 << 40), "build_cache_bytes": 6.0, "measured_at": w.finishedAt()}})

	// The second start sent nothing: the next command is that of a new run.
	started = w.finishedAt()
	w.start(diskUsagePath, nil)
	if next := w.command(); next.GetReadDockerDiskUsage() == nil || next.GetCommandId() == cmd.GetCommandId() {
		t.Errorf("the next command is %v", next)
	} else {
		w.answer(&daemonv1.CommandResult{CommandId: next.GetCommandId(), Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, ErrorCode: "runtime_failed"})
	}
	equal(t, "failed", w.ended(diskUsagePath), map[string]any{"state": "failed", "error_type": "urn:halvo:problem:runtime_failed", "created_at": started, "finished_at": w.finishedAt(), "result": nil})
	if after := activitytest.LastID(t, w.p.Pool); after != before {
		t.Errorf("%d events were recorded", after-before)
	}
}

// An admin prunes the images of the node, or asks what a prune would remove.
//
// Task: TASK-0581 AC-01
func TestNodeImagePrune(t *testing.T) {
	w := newRunsWorld(t)
	w.want(w.do(http.MethodGet, w.node.NodeID, imagePrunePath, nil), http.StatusNotFound, apierrors.NotFound)
	for _, body := range []map[string]any{{"dry_run": "yes"}, {"dry_run": nil}, {"dry_run": 1}, {"dryrun": true}, {"dry_run": true, "all": true}} {
		w.want(w.do(http.MethodPost, w.node.NodeID, imagePrunePath, body), http.StatusUnprocessableEntity, apierrors.ValidationFailed)
	}
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminNodeImagePrune)

	started := w.finishedAt()
	pending := map[string]any{"dry_run": true, "state": "pending", "error_type": nil, "created_at": started, "finished_at": nil, "result": nil}
	equal(t, "started", w.start(imagePrunePath, map[string]any{"dry_run": true}), pending)
	equal(t, "started again", w.start(imagePrunePath, map[string]any{"dry_run": true}), pending)
	w.want(w.do(http.MethodPost, w.node.NodeID, imagePrunePath, map[string]any{}), http.StatusConflict, apierrors.Conflict)
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminNodeImagePrune, activitytest.HasSubject("node", w.node.NodeID), activitytest.Prop("dry_run", true))

	cmd := w.command()
	if p := cmd.GetPruneImages(); p == nil || !p.GetDryRun() {
		t.Fatalf("the node gets %v", cmd)
	}
	res := success(cmd)
	res.PruneImages = &daemonv1.PruneImagesOutcome{DryRun: true, ImagesRemoved: 2, ReclaimedBytes: 1 << 30, Images: []string{"a:1", "b:2"}}
	w.answer(res)
	equal(t, "succeeded", w.ended(imagePrunePath), map[string]any{"dry_run": true, "state": "succeeded", "error_type": nil, "created_at": started, "finished_at": w.finishedAt(),
		"result": map[string]any{"dry_run": true, "images_removed": 2.0, "reclaimed_bytes": float64(1 << 30), "images": []any{"a:1", "b:2"}}})

	// Without dry_run the images are removed; nothing removed is an empty list.
	w.start(imagePrunePath, map[string]any{})
	cmd = w.command()
	if p := cmd.GetPruneImages(); p == nil || p.GetDryRun() {
		t.Fatalf("the node gets %v", cmd)
	}
	res = success(cmd)
	res.PruneImages = &daemonv1.PruneImagesOutcome{}
	w.answer(res)
	if run := w.ended(imagePrunePath); !reflect.DeepEqual(run["result"], map[string]any{"dry_run": false, "images_removed": 0.0, "reclaimed_bytes": 0.0, "images": []any{}}) {
		t.Errorf("the prune: %v", run)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminNodeImagePrune, activitytest.Prop("dry_run", false))
}

// sendBundle answers cmd with text in two chunks.
func (w *runsWorld) sendBundle(cmd *daemonv1.Command, text string, redacted ...string) {
	w.t.Helper()
	half := len(text) / 2
	for _, c := range []*daemonv1.DiagnosticsChunk{{Data: []byte(text[:half])}, {Offset: uint64(half), Data: []byte(text[half:])}} {
		c.CommandId = cmd.GetCommandId()
		if err := w.link.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_DiagnosticsChunk{DiagnosticsChunk: c}}); err != nil {
			w.t.Fatal(err)
		}
	}
	sum := sha256.Sum256([]byte(text))
	res := success(cmd)
	res.CollectDiagnostics = &daemonv1.CollectDiagnosticsOutcome{SizeBytes: uint64(len(text)), Sha256: hex.EncodeToString(sum[:]), Redacted: redacted}
	w.answer(res)
}

// An admin with a sudo ticket collects a bundle, reads and downloads it. The
// latest bundle stays available while a newer one is collected, and is gone
// after an hour.
//
// Task: TASK-0581 AC-02
func TestNodeDiagnostics(t *testing.T) {
	const text = "== Versions ==\ndaemon: 1.0.0 – ü\n"
	w := newRunsWorld(t)
	for _, path := range []string{diagnosticsPath, downloadPath} {
		w.want(w.do(http.MethodGet, w.node.NodeID, path, nil), http.StatusNotFound, apierrors.NotFound)
	}
	for _, body := range []map[string]any{{"include_logs": "no"}, {"include_endpoints": nil}, {"log_lines": 0}, {"log_lines": 501}, {"log_lines": 1.5}, {"log_lines": nil}, {"lines": 5}} {
		w.want(w.do(http.MethodPost, w.node.NodeID, diagnosticsPath, body), http.StatusUnprocessableEntity, apierrors.ValidationFailed)
	}
	noSudo := w.p.Login(w.p.CreateUser("other", true))
	w.want(w.p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/application/nodes/" + w.node.NodeID + diagnosticsPath, Cookie: noSudo, Body: map[string]any{}}), http.StatusForbidden, apierrors.SudoRequired)
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminNodeDiagnosticsCreate)

	started := w.finishedAt()
	pending := map[string]any{"include_endpoints": false, "include_logs": true, "log_lines": 200.0, "state": "pending", "error_type": nil, "created_at": started, "finished_at": nil, "result": nil}
	equal(t, "started", w.start(diagnosticsPath, map[string]any{}), pending)
	equal(t, "started again", w.start(diagnosticsPath, map[string]any{"include_logs": true, "log_lines": 200}), pending)
	for _, body := range []map[string]any{{"log_lines": 100}, {"include_logs": false}, {"include_endpoints": true}} {
		w.want(w.do(http.MethodPost, w.node.NodeID, diagnosticsPath, body), http.StatusConflict, apierrors.Conflict)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminNodeDiagnosticsCreate, activitytest.HasSubject("node", w.node.NodeID),
		activitytest.Prop("include_endpoints", false), activitytest.Prop("include_logs", true))
	cmd := w.command()
	if c := cmd.GetCollectDiagnostics(); c == nil || c.GetIncludeEndpoints() || !c.GetIncludeLogs() || c.GetLogLines() != 200 {
		t.Fatalf("the node gets %v", cmd)
	}
	w.sendBundle(cmd, text, "panel_url")
	sum := sha256.Sum256([]byte(text))
	done := map[string]any{"include_endpoints": false, "include_logs": true, "log_lines": 200.0, "state": "succeeded", "error_type": nil, "created_at": started, "finished_at": w.finishedAt(),
		"result": map[string]any{"content": text, "bytes": float64(len(text)), "sha256": hex.EncodeToString(sum[:]), "redacted": []any{"panel_url"}}}
	equal(t, "succeeded", w.ended(diagnosticsPath), done)

	// A newer run without a log: the number of lines is not compared, and the
	// earlier bundle can still be downloaded.
	w.start(diagnosticsPath, map[string]any{"include_endpoints": true, "include_logs": false, "log_lines": 7})
	w.start(diagnosticsPath, map[string]any{"include_endpoints": true, "include_logs": false})
	if c := w.command().GetCollectDiagnostics(); c == nil || !c.GetIncludeEndpoints() || c.GetIncludeLogs() || c.GetLogLines() != 0 {
		t.Errorf("the node gets %v", c)
	}
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminNodeDiagnosticsDownload)
	file := w.do(http.MethodGet, w.node.NodeID, downloadPath, nil)
	for name, want := range map[string]string{"Content-Type": "text/plain; charset=utf-8", "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff",
		"Content-Disposition": `attachment; filename="diagnostics-` + w.node.NodeID + `.txt"`} {
		if got := file.Header.Get(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if file.Status != http.StatusOK || string(file.Body) != text {
		t.Errorf("the download: %d %q", file.Status, file.Body)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.AdminNodeDiagnosticsDownload, activitytest.HasSubject("node", w.node.NodeID), activitytest.Prop("bytes", len(text)))

	// Nothing of the text is stored in the database or the log.
	if strings.Contains(w.p.Snapshot(), "daemon: 1.0.0") || strings.Contains(w.p.Logs.String(), "daemon: 1.0.0") {
		t.Error("the text of the bundle was stored")
	}

	w.p.Clock.Advance(infra.DiagnosticsTTL)
	w.want(w.do(http.MethodGet, w.node.NodeID, downloadPath, nil), http.StatusNotFound, apierrors.NotFound)
	if run := w.get(diagnosticsPath); run["state"] != "failed" || run["error_type"] != "urn:halvo:problem:command_expired" {
		t.Errorf("the run without an answer: %v", run)
	}
	w.want(w.do(http.MethodGet, w.node.NodeID, "/diagnostics/upload-preview", nil), http.StatusNotFound, apierrors.NotFound)
}

// The latest bundle of a node goes to the paste target as the preview shows it:
// with a second redaction. The upload is no download.
//
// Task: TASK-0543 AC-02
func TestNodeDiagnosticsUpload(t *testing.T) {
	var sent []string
	web := paneltest.NewFakeWeb(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.FormValue("c"))
		_, _ = rw.Write([]byte(`{"url":"https://paste.example.com/p/1"}`))
	}))
	w := newRunsWorldWith(t, paneltest.Options{Integrations: web.Config})
	if _, err := w.p.App.Settings.Update(t.Context(), genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{
		"integrations.paste.enabled": {Value: true}, "integrations.paste.url": {Value: "https://" + web.PublicHost()},
	}); err != nil {
		t.Fatal(err)
	}
	w.start(diagnosticsPath, map[string]any{})
	w.sendBundle(w.command(), "== Versions ==\ndsn: postgres://halvo:planted-password@db/halvo\n")
	w.ended(diagnosticsPath)
	preview := w.get("/diagnostics/upload-preview")
	res := w.do(http.MethodPost, w.node.NodeID, "/diagnostics/upload", map[string]any{"content_sha256": preview["sha256"]})
	const want = "== Versions ==\ndsn: postgres://halvo:[redacted]@db/halvo\n"
	if res.Status != http.StatusOK || preview["content"] != want || len(sent) != 1 || sent[0] != want {
		t.Errorf("%d %s, preview %q, sent %q", res.Status, res.Body, preview["content"], sent)
	}
	activitytest.AssertNotRecorded(t, w.p.Pool, genactivity.AdminNodeDiagnosticsDownload)
}

// A run needs a node that is connected and speaks v1.13. A refused start
// records nothing, sends nothing and leaves the latest run as it was.
//
// Task: TASK-0581 AC-01
func TestNodeOperationsNeedAConnectedNode(t *testing.T) {
	w := newRunsWorld(t)
	starts := []string{diskUsagePath, imagePrunePath, diagnosticsPath}
	pendingNode, _ := w.p.CreateNode("waiting")
	outdated, oldLink := w.connect("outdated", "v1.12")
	silent := w.p.EnrollNode("silent")
	silent.Contract = infra.NodeOperationsContractVersion
	silent.MustHello(t)
	w.start(diskUsagePath, nil)
	res := success(w.command())
	res.ReadDockerDiskUsage = &daemonv1.ReadDockerDiskUsageOutcome{MeasuredAt: timestamppb.New(w.p.Clock.Now())}
	w.answer(res)
	latest := w.ended(diskUsagePath)
	w.link.Close()
	paneltest.Eventually(t, 20*time.Second, "the stream is detached", func() bool { return !w.p.App.Registry.ConnectedEpoch(w.node.NodeID, 1) })

	before := activitytest.LastID(t, w.p.Pool)
	for _, path := range starts {
		for what, node := range map[string]string{"never enrolled": pendingNode, "without a stream": silent.NodeID, "disconnected": w.node.NodeID} {
			t.Log(path, what)
			w.want(w.do(http.MethodPost, node, path, map[string]any{}), http.StatusConflict, apierrors.NodeOffline)
		}
		got := w.do(http.MethodPost, outdated.NodeID, path, map[string]any{})
		w.want(got, http.StatusServiceUnavailable, apierrors.FeatureUnavailable)
		if body := w.run(got, http.StatusServiceUnavailable); body["reason"] != "node_outdated" {
			t.Errorf("%s of an outdated node: %v", path, body)
		}
		w.want(w.do(http.MethodPost, ids.New(ids.Node), path, map[string]any{}), http.StatusNotFound, apierrors.NotFound)
		for _, node := range []string{pendingNode, silent.NodeID, outdated.NodeID, ids.New(ids.Node)} {
			w.want(w.do(http.MethodGet, node, path, nil), http.StatusNotFound, apierrors.NotFound)
		}
	}
	if after := activitytest.LastID(t, w.p.Pool); after != before {
		t.Errorf("%d events were recorded", after-before)
	}
	equal(t, "the latest run", w.get(diskUsagePath), latest)

	// Nothing went to the outdated node: the next message is the ack of a
	// message sent now.
	if err := oldLink.Send(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_OperationEvent{OperationEvent: &daemonv1.OperationEvent{Epoch: outdated.Epoch, Seq: 1}}}); err != nil {
		t.Fatal(err)
	}
	if msg, err := oldLink.NextIgnoringNodeSettings(t); err != nil || msg.GetOperationEventAck() == nil {
		t.Errorf("the outdated node gets %v %v", msg, err)
	}
}

// complete runs every operation on w.node and returns the runs by path.
func (w *runsWorld) complete(text string) map[string]map[string]any {
	w.t.Helper()
	w.start(diskUsagePath, nil)
	res := success(w.command())
	res.ReadDockerDiskUsage = &daemonv1.ReadDockerDiskUsageOutcome{ImagesBytes: uint64(len(text)), MeasuredAt: timestamppb.New(w.p.Clock.Now())}
	w.answer(res)
	w.start(imagePrunePath, map[string]any{"dry_run": true})
	res = success(w.command())
	res.PruneImages = &daemonv1.PruneImagesOutcome{DryRun: true, ImagesRemoved: 1, Images: []string{text}}
	w.answer(res)
	w.start(diagnosticsPath, map[string]any{})
	w.sendBundle(w.command(), text)
	return map[string]map[string]any{diskUsagePath: w.ended(diskUsagePath), imagePrunePath: w.ended(imagePrunePath), diagnosticsPath: w.ended(diagnosticsPath)}
}

// A role for one node gets each of the seven operations there and none of them
// on another node, where the same operations have runs: that node does not
// exist for it (S-01). A refused start changes and records nothing.
//
// Task: TASK-0581 AC-01, AC-02
func TestNodeOperationsStayWithinTheNodesOfARole(t *testing.T) {
	w := newRunsWorld(t)
	foreign := *w
	foreign.node, foreign.link = w.connect("foreign", infra.NodeOperationsContractVersion)
	own, others := w.complete("own"), foreign.complete("foreign")

	root := authz.Subject{UserID: w.p.CreateUser("root", true).ID, RootAdmin: true}
	member := func(name string, keys ...string) string {
		scope := authz.OnNodes(w.node.NodeID)
		role, err := w.p.App.Roles.Create(t.Context(), root, authz.RoleInput{Name: &name, Permissions: &keys, Nodes: &scope})
		if err != nil {
			t.Fatal(err)
		}
		user := w.p.CreateUser(name, false)
		if _, err := w.p.App.Roles.AssignRoles(t.Context(), root, user.ID, []string{role.ID}); err != nil {
			t.Fatal(err)
		}
		return w.p.SudoLogin(user)
	}
	manager := member("manager", string(permissions.AdminNodesRead), string(permissions.AdminNodesManage))
	reader := member("reader", string(permissions.AdminNodesRead))
	do := func(cookie, method, nodeID, path string) paneltest.Response {
		var body any
		if method == http.MethodPost {
			body = map[string]any{}
		}
		return w.p.Do(paneltest.Request{Method: method, Path: "/api/application/nodes/" + nodeID + path, Cookie: cookie, Body: body})
	}

	before := activitytest.LastID(t, w.p.Pool)
	for _, path := range []string{diskUsagePath, imagePrunePath, diagnosticsPath, downloadPath} {
		t.Log(path)
		if path != downloadPath {
			equal(t, "the run on the own node", w.run(do(manager, http.MethodGet, w.node.NodeID, path), http.StatusOK), own[path])
			w.want(do(manager, http.MethodPost, foreign.node.NodeID, path), http.StatusNotFound, apierrors.NotFound)
		}
		w.want(do(manager, http.MethodGet, foreign.node.NodeID, path), http.StatusNotFound, apierrors.NotFound)
	}
	for _, path := range []string{diskUsagePath, imagePrunePath} {
		equal(t, "the run for a reader", w.run(do(reader, http.MethodGet, w.node.NodeID, path), http.StatusOK), own[path])
		w.want(do(reader, http.MethodGet, foreign.node.NodeID, path), http.StatusNotFound, apierrors.NotFound)
	}
	for _, path := range []string{diagnosticsPath, downloadPath} { // the reader manages no node at all
		w.want(do(reader, http.MethodGet, w.node.NodeID, path), http.StatusForbidden, apierrors.Forbidden)
		w.want(do(reader, http.MethodGet, foreign.node.NodeID, path), http.StatusForbidden, apierrors.Forbidden)
	}
	for _, path := range []string{diskUsagePath, imagePrunePath, diagnosticsPath} {
		equal(t, "the run on the foreign node", foreign.get(path), others[path])
	}
	if after := activitytest.LastID(t, w.p.Pool); after != before {
		t.Errorf("%d events were recorded", after-before)
	}

	if file := do(manager, http.MethodGet, w.node.NodeID, downloadPath); file.Status != http.StatusOK || string(file.Body) != "own" {
		t.Errorf("the download: %d %q", file.Status, file.Body)
	}
	for _, path := range []string{diskUsagePath, imagePrunePath, diagnosticsPath} {
		if run := w.run(do(manager, http.MethodPost, w.node.NodeID, path), http.StatusAccepted); run["state"] != "pending" {
			t.Errorf("%s: %v", path, run)
		}
	}
}
