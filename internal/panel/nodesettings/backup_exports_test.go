package nodesettings_test

import (
	"math"
	"net/http"
	"slices"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

var exportFields = []string{"backup_export_max_bytes", "backup_archive_digest"}

// exportNode is a node whose Hello speaks v1.13, which no release negotiates
// yet, and may say that it builds exports.
func exportNode(t *testing.T) (p *paneltest.Panel, admin string, d *paneltest.Daemon, hello func(contract string, exports bool) *daemonv1.NodeSettings) {
	t.Helper()
	node, link := infra.SupportedContractVersions, nodelink.SupportedContractVersions
	infra.SupportedContractVersions = append([]string{infra.DeleteFilesContractVersion}, node...)
	nodelink.SupportedContractVersions = infra.SupportedContractVersions
	t.Cleanup(func() { infra.SupportedContractVersions, nodelink.SupportedContractVersions = node, link })
	p = paneltest.New(t, paneltest.Options{})
	admin = p.Login(p.CreateUser("export-admin", true))
	d = p.EnrollNode("exports")
	return p, admin, d, func(contract string, exports bool) *daemonv1.NodeSettings {
		t.Helper()
		res, err := d.Client().Hello(t.Context(), &daemonv1.HelloRequest{SupportsPanelOrigins: true, Version: "test", ContractVersion: contract,
			EnrollmentEpoch: d.Epoch, System: paneltest.System(), SupportsBackupExports: exports})
		if err != nil {
			t.Fatal(err)
		}
		return res.GetNodeSettings()
	}
}

func exportView(t *testing.T, res paneltest.Response) *openapi.NodeSettings {
	t.Helper()
	var node openapi.Node
	if res.Status != http.StatusOK {
		t.Fatalf("node: %d %s", res.Status, res.Body)
	}
	res.JSON(t, &node)
	if node.Settings == nil || node.Settings.BackupArchiveDigest == nil {
		t.Fatalf("node without the export settings: %s", res.Body)
	}
	return node.Settings
}

// Both settings are stored, shown, recorded and pushed. Null keeps a value, and
// an unchanged one costs no revision. A node that nobody configured has its own
// budget and computes the digest on download.
//
// Task: TASK-0637 AC-01
func TestBackupExportSettingsUpdateAndDelivery(t *testing.T) {
	p, admin, d, hello := exportNode(t)
	registry, ok := p.App.Registry.(*nodelink.MemRegistry)
	if !ok {
		t.Fatal("unexpected registry")
	}
	defaults := func(s *daemonv1.NodeSettings) bool {
		return s != nil && s.BackupExportMaxBytes == nil && s.GetBackupArchiveDigest() == daemonv1.BackupArchiveDigest_BACKUP_ARCHIVE_DIGEST_UNSPECIFIED
	}
	if s := hello(infra.DeleteFilesContractVersion, true); !defaults(s) {
		t.Fatalf("a new node has overrides: %v", s)
	}
	conn := registry.Attach(d.NodeID, 1)
	defer registry.Detach(conn)
	if s := exportView(t, getNode(p, d.NodeID, admin)); s.BackupExportMaxBytes != nil || *s.BackupArchiveDigest != openapi.BackupArchiveDigestOnDownload {
		t.Fatalf("defaults: %v %v", s.BackupExportMaxBytes, *s.BackupArchiveDigest)
	}
	before := revision(t, p, d.NodeID)
	check := func(when string, s *openapi.NodeSettings, bytes int64, digest openapi.BackupArchiveDigest) {
		t.Helper()
		if s.BackupExportMaxBytes == nil || *s.BackupExportMaxBytes != bytes || *s.BackupArchiveDigest != digest || s.UnappliedFields != nil && len(*s.UnappliedFields) != 0 {
			t.Fatalf("%s: %v %v %v", when, s.BackupExportMaxBytes, *s.BackupArchiveDigest, s.UnappliedFields)
		}
	}
	check("stored", exportView(t, uploadSFTPPatch(p, d.NodeID, admin, map[string]any{"backup_export_max_bytes": 5 << 30, "backup_archive_digest": "after_backup"})), 5<<30, openapi.BackupArchiveDigestAfterBackup)
	rev := revision(t, p, d.NodeID)
	if rev <= before {
		t.Fatalf("settings revision %d → %d", before, rev)
	}
	activitytest.AssertRecorded(t, p.Pool, genactivity.AdminNodeUpdate, activitytest.Prop("changed", exportFields))
	wire := func(when string, s *daemonv1.NodeSettings, bytes uint64) {
		t.Helper()
		if s == nil || s.BackupExportMaxBytes == nil || s.GetBackupExportMaxBytes() != bytes || s.GetBackupArchiveDigest() != daemonv1.BackupArchiveDigest_BACKUP_ARCHIVE_DIGEST_AFTER_BACKUP {
			t.Fatalf("%s: %v", when, s)
		}
	}
	select {
	case cmd := <-conn.Out():
		wire("push", cmd.GetApplyNodeSettings().GetNodeSettings(), 5<<30)
	default:
		t.Fatal("no ApplyNodeSettings push")
	}
	check("null and unchanged", exportView(t, uploadSFTPPatch(p, d.NodeID, admin, map[string]any{"backup_export_max_bytes": nil, "backup_archive_digest": "after_backup"})), 5<<30, openapi.BackupArchiveDigestAfterBackup)
	if got := revision(t, p, d.NodeID); got != rev {
		t.Fatalf("null and unchanged values changed the revision to %d", got)
	}
	// Zero turns exports off, which is not the default.
	check("zero", exportView(t, uploadSFTPPatch(p, d.NodeID, admin, map[string]any{"backup_export_max_bytes": 0})), 0, openapi.BackupArchiveDigestAfterBackup)
	wire("hello", hello(infra.DeleteFilesContractVersion, true), 0)
	check("largest", exportView(t, uploadSFTPPatch(p, d.NodeID, admin, map[string]any{"backup_export_max_bytes": int64(math.MaxInt64)})), math.MaxInt64, openapi.BackupArchiveDigestAfterBackup)
}

// Malformed values, a user without the permission and a node that cannot apply
// the settings are refused, and nothing of the request is stored.
//
// Task: TASK-0637 AC-01 AC-03 (S-01)
func TestBackupExportSettingsRefusals(t *testing.T) {
	p, admin, d, hello := exportNode(t)
	regular := p.Login(p.CreateUser("export-user", false))
	refuse := func(when, cookie string, patch map[string]any, status int, reason string) {
		t.Helper()
		before := revision(t, p, d.NodeID)
		patch["disk_overallocation_percent"] = 100
		res := uploadSFTPPatch(p, d.NodeID, cookie, patch)
		var body struct{ Reason string }
		if res.Status == status && reason != "" {
			res.JSON(t, &body)
		}
		if res.Status != status || body.Reason != reason {
			t.Errorf("%s: want %d %q, got %d: %s", when, status, reason, res.Status, res.Body)
		}
		if got := revision(t, p, d.NodeID); got != before {
			t.Errorf("%s: refused request changed the revision to %d", when, got)
		}
	}
	patches := func() []map[string]any {
		return []map[string]any{{"backup_export_max_bytes": 1 << 30}, {"backup_export_max_bytes": 0}, {"backup_archive_digest": "after_backup"}}
	}
	for _, patch := range patches() {
		refuse("before the first Hello", admin, patch, http.StatusServiceUnavailable, "node_outdated")
	}
	hello(infra.UploadSFTPContractVersion, false)
	for _, patch := range patches() {
		refuse("v1.12", admin, patch, http.StatusServiceUnavailable, "node_outdated")
	}
	hello(infra.DeleteFilesContractVersion, false)
	for _, patch := range patches() {
		refuse("no exports", admin, patch, http.StatusServiceUnavailable, "feature_unavailable")
	}
	hello(infra.DeleteFilesContractVersion, true)
	refuse("regular user", regular, map[string]any{"backup_archive_digest": "after_backup"}, http.StatusForbidden, "")
	for name, value := range map[string][]any{"backup_export_max_bytes": {-1, 1.5, "1", true, 1e30}, "backup_archive_digest": {"", "always", 1, false}} {
		for _, v := range value {
			refuse(name, admin, map[string]any{name: v}, http.StatusUnprocessableEntity, "")
		}
	}
	// The default needs no support by the node.
	hello(infra.UploadSFTPContractVersion, false)
	exportView(t, uploadSFTPPatch(p, d.NodeID, admin, map[string]any{"backup_archive_digest": "on_download"}))
}

// A daemon that does not know the settings gets a snapshot without them, and
// the panel names both as not applied, with the reason.
//
// Task: TASK-0637 AC-03
func TestBackupExportSettingsNotApplied(t *testing.T) {
	p, admin, d, hello := exportNode(t)
	hello(infra.DeleteFilesContractVersion, true)
	exportView(t, uploadSFTPPatch(p, d.NodeID, admin, map[string]any{"backup_export_max_bytes": 0, "backup_archive_digest": "after_backup"}))
	for _, c := range []struct {
		contract string
		exports  bool
		reason   openapi.UnappliedNodeSettingReason
	}{
		{infra.UploadSFTPContractVersion, false, openapi.UnappliedNodeOutdated},
		{infra.PreviousContractVersion, false, openapi.UnappliedNodeOutdated},
		{infra.DeleteFilesContractVersion, false, openapi.UnappliedFeatureUnavailable},
		{infra.DeleteFilesContractVersion, true, ""},
	} {
		wire := hello(c.contract, c.exports)
		sent := wire.BackupExportMaxBytes != nil || wire.GetBackupArchiveDigest() != 0
		if wire == nil || sent != (c.contract == infra.DeleteFilesContractVersion) {
			t.Errorf("%s: %v", c.contract, wire)
		}
		want := []openapi.UnappliedNodeSetting{}
		if c.reason != "" {
			for _, name := range exportFields {
				want = append(want, openapi.UnappliedNodeSetting{Field: openapi.UnappliedNodeSettingField(name), Reason: c.reason})
			}
		}
		got := []openapi.UnappliedNodeSetting{}
		if fields := exportView(t, getNode(p, d.NodeID, admin)).UnappliedFields; fields != nil {
			got = *fields
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s, exports %t: unapplied %v, want %v", c.contract, c.exports, got, want)
		}
	}
}
