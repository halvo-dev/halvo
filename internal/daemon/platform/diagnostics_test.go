package platform

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/advisory"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const planted = "planted-secret-7f3a"

// plantedConfig has the secret in every text of the configuration, also in
// fields that do not exist yet.
func plantedConfig(t *testing.T) config.Config {
	t.Helper()
	var c config.Config
	v := reflect.ValueOf(&c).Elem()
	texts := 0
	for i := range v.NumField() {
		switch f := v.Field(i); f.Interface().(type) {
		case string:
			f.SetString(planted)
			texts++
		case []string:
			f.Set(reflect.ValueOf([]string{planted, planted}))
			texts++
		case secret.Secret:
			f.Set(reflect.ValueOf(secret.New(planted)))
		case []byte:
			f.SetBytes([]byte(planted))
		}
	}
	if texts < 20 {
		t.Fatal("planted only", texts, "texts")
	}
	auth, err := image.ParseAuth([]byte(`{"auths":{"registry.example.test":{"auth":"` + base64.StdEncoding.EncodeToString([]byte(planted+":"+planted)) + `"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	c.RegistryAuth = auth
	return c
}

// plant fills every text of m with the secret and every list with one entry.
func plant(m protoreflect.Message) {
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		switch {
		case f.IsMap():
		case f.IsList() && f.Message() != nil:
			plant(m.Mutable(f).List().AppendMutable().Message())
		case f.IsList() && f.Kind() == protoreflect.StringKind:
			m.Mutable(f).List().Append(protoreflect.ValueOfString(planted))
		case f.IsList():
		case f.Message() != nil:
			plant(m.Mutable(f).Message())
		case f.Kind() == protoreflect.StringKind:
			m.Set(f, protoreflect.ValueOfString(planted))
		case f.Kind() == protoreflect.BytesKind:
			m.Set(f, protoreflect.ValueOfBytes([]byte(planted)))
		}
	}
}

// Secrets in the configuration, the environment, the node settings, the
// enrollment, the texts of the checks, names of containers and images, versions
// and log lines are not in the bundle.
//
// Task: TASK-0581 AC-02
func TestDiagnosticsDropPlantedSecrets(t *testing.T) {
	t.Setenv("HALVOD_PLANTED", planted)
	t.Setenv("PLANTED", planted)
	settings := &daemonv1.NodeSettings{}
	plant(settings.ProtoReflect())
	log, tail := followedLog(t)
	log.Error("container start failed", "error", "exec: "+planted, "env", planted, "server_id", ids.New(ids.Server))
	d := &diagnostics{
		config: plantedConfig(t), log: tail,
		panel: enroll.State{NodeID: planted, Panel: planted, PanelOrigin: "https://" + planted + ":" + planted + "@panel.example.test/" + planted + "?token=" + planted, PanelFingerprint: planted},
		versions: func(context.Context) advisory.Versions {
			return advisory.Versions{Docker: planted, Containerd: planted, Runc: planted, Kernel: "6.8.0 " + planted}
		},
		checks: func(context.Context) []doctor.Check {
			return []doctor.Check{
				{ID: "orphan_containers", Status: doctor.Warning, Detail: planted, Fix: planted, FirewallManager: planted, FirewallBlockedPorts: []int{8443}},
				{ID: "check " + planted, Status: planted, Detail: planted},
			}
		},
		settings: func(context.Context) (*daemonv1.NodeSettings, error) { return settings, nil },
		containers: func(context.Context) ([]docker.ContainerSummary, int, error) {
			return []docker.ContainerSummary{{ID: planted, Name: planted, Image: "http://" + planted + "@registry/x", State: planted}}, 0, nil
		},
		addresses: func() []*daemonv1.InterfaceAddress {
			return []*daemonv1.InterfaceAddress{{Interface: planted, Address: "192.0.2.1"}, {Interface: "eth0", Address: planted}, {Interface: "eth0", Address: "fe80::1%" + planted}}
		},
	}
	name := regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	for _, endpoints := range []bool{false, true} {
		if endpoints {
			d.config.TLSACMEDomain = "node.example.test" // an endpoint is asked for by its name
		}
		text, redacted := d.collect(t.Context(), &daemonv1.CollectDiagnostics{IncludeEndpoints: endpoints, IncludeLogs: true, LogLines: 500})
		for line := range strings.Lines(text) {
			if strings.Contains(line, planted) {
				t.Errorf("endpoints %t: %s", endpoints, line)
			}
		}
		if len(redacted) > 64 || !slices.IsSorted(redacted) || slices.ContainsFunc(redacted, func(n string) bool { return !name.MatchString(n) }) {
			t.Error(redacted)
		}
		for _, want := range []string{"node_id", "versions", "check_details", "panel_url", "node_addresses", "state_dir", "registry_auth", "allowed_images", "mount_roots", "dns_servers", "panel_origins", "container_names", "container_states", "image_names", "log_values"} {
			if !slices.Contains(redacted, want) && (want != "panel_url" || !endpoints) {
				t.Errorf("endpoints %t: %s is not named as redacted: %q", endpoints, want, redacted)
			}
		}
		if endpoints != strings.Contains(text, "panel: https://panel.example.test\n") || endpoints != strings.Contains(text, "tls_acme_domain: node.example.test\n") {
			t.Errorf("endpoints %t:\n%s", endpoints, text)
		}
	}
}

// ordinary is the bundle of a node with nothing unusual.
func ordinary(t *testing.T) *diagnostics {
	t.Helper()
	log, tail := followedLog(t)
	log.Info("halvod running", "count", 1)
	log.Warn("panel link disconnected", "error", "dial tcp 192.0.2.9:443: connect: connection refused", "retry_in", "2s")
	limit := uint32(0)
	c, err := config.Parse([]string{"run", "--env-file", "", "--tls-cert", "/tls/cert.pem", "--tls-key", "/tls/key.pem", "--sftp-listen", "192.0.2.1:2022"})
	if err != nil {
		t.Fatal(err)
	}
	return &diagnostics{
		config: c, log: tail,
		panel: enroll.State{NodeID: ids.New(ids.Node), PanelOrigin: "https://panel.example.test:8443"},
		versions: func(context.Context) advisory.Versions {
			return advisory.Versions{Docker: "29.1.0", Containerd: "v2.1.5", Runc: "1.3.3", Kernel: "6.8.0-51-generic"}
		},
		checks: func(context.Context) []doctor.Check {
			return []doctor.Check{{ID: "quota", Status: doctor.OK, Detail: "x"}, {ID: "firewall", Status: doctor.Warning, FirewallBlockedPorts: []int{8443}}}
		},
		settings: func(context.Context) (*daemonv1.NodeSettings, error) {
			return &daemonv1.NodeSettings{Pids: 512, SftpReadOnly: true, UploadLimitMib: &limit, DnsServers: []string{"192.0.2.53"}}, nil
		},
		containers: func(context.Context) ([]docker.ContainerSummary, int, error) {
			return []docker.ContainerSummary{{ID: strings.Repeat("ab", 32), Name: "halvo-" + ids.New(ids.Server), Image: "ghcr.io/pelican-eggs/yolks:java_21", State: "exited", Created: time.Unix(0, 0)}}, 4, nil
		},
		addresses: func() []*daemonv1.InterfaceAddress {
			return []*daemonv1.InterfaceAddress{{Interface: "eth0", Address: "192.0.2.1"}}
		},
	}
}

// Task: TASK-0581 AC-02
func TestDiagnosticsShowTheNode(t *testing.T) {
	d := ordinary(t)
	text, redacted := d.collect(t.Context(), &daemonv1.CollectDiagnostics{IncludeLogs: true, LogLines: 1})
	for _, want := range []string{
		"node: " + d.panel.NodeID + "\n", "docker: 29.1.0\n", "containerd: v2.1.5\n", "runc: 1.3.3\n", "kernel: 6.8.0-51-generic\n", "nodelink: v1.",
		"\nquota: ok\n", "\nfirewall: warning\n  blocked port: 8443\n",
		"\npanel: [redacted]\nnode addresses: [redacted]\n",
		"\nstate_dir: default\n", "\nservers_dir: default\n", "\nbackups_dir: default\n", "\ninstall_log_dir: default\n", "\nupdate_dir: default\n", "\nlog_file: default\n",
		"\nallowed_image_prefixes: default\n", "\nrelease_url: default\n", "\ndisk_reserve_bytes: 1073741824\n", "\npull_timeout: 1h0m0s\n", "\nregistry_auth: not set\n", "\nmount_roots: none\n", "\ncertificate: file\n", "\nsftp: true\n",
		"\npids: 512\n", "\nsftp_read_only: true\n", "\nupload_limit_mib: 0\n", "\npull_max_redirects: not set\n", "\ndns_servers: 1 [redacted]\n", "\nmacvlan: not set\n",
		"\nabababababab halvo-srv_", " exited image=ghcr.io/pelican-eggs/yolks:java_21 created=1970-01-01T00:00:00Z\ncontainers of other software: 4\n",
		` WARN "panel link disconnected" error="connection refused" retry_in=2s` + "\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q", want)
		}
	}
	// One line of the log was asked for. The second look found nothing.
	if strings.Contains(text, "halvod running") || !slices.Equal(redacted, []string{"dns_servers", "node_addresses", "panel_url"}) {
		t.Error(redacted)
	}
	if t.Failed() {
		t.Log(text)
	}

	text, redacted = d.collect(t.Context(), &daemonv1.CollectDiagnostics{IncludeEndpoints: true})
	if !strings.Contains(text, "\npanel: https://panel.example.test:8443\nlisten: :8443\nsftp_listen: 192.0.2.1:2022\nbridge: 172.29.0.0/16\nbridge: fd48:616c:766f::/64\neth0: 192.0.2.1\n") || !slices.Equal(redacted, []string{"dns_servers"}) {
		t.Error(redacted, text)
	}
	if strings.Contains(text, "== Log ==") {
		t.Error("the log was not asked for")
	}
}

// A source that fails costs its part and nothing else, and its error is not
// shown.
//
// Task: TASK-0581 AC-02
func TestDiagnosticsWithoutDocker(t *testing.T) {
	d := ordinary(t)
	d.versions = func(context.Context) advisory.Versions { return advisory.Versions{} }
	d.containers = func(context.Context) ([]docker.ContainerSummary, int, error) { return nil, 0, errors.New(planted) }
	d.settings = func(context.Context) (*daemonv1.NodeSettings, error) { return nil, errors.New(planted) }
	text, _ := d.collect(t.Context(), &daemonv1.CollectDiagnostics{})
	for _, want := range []string{"\ndocker: unknown\n", "== Node settings ==\nnot available\n", "== Containers ==\nnot available\n", "\npids", "\nstate_dir: default\n"} {
		if strings.Contains(text, want) == (want == "\npids") {
			t.Errorf("%q\n%s", want, text)
		}
	}
	if strings.Contains(text, planted) {
		t.Error("the bundle holds the text of an error")
	}
}

// Whoever adds a node setting decides here whether the bundle may show it.
//
// Task: TASK-0581 AC-02
func TestDiagnosticsKnowEveryNodeSetting(t *testing.T) {
	fields := (&daemonv1.NodeSettings{}).ProtoReflect().Descriptor().Fields()
	known := slices.Concat(shownSettings, countedSettings)
	for i := range fields.Len() {
		f := fields.Get(i)
		if !slices.Contains(known, f.Name()) {
			t.Errorf("%s is neither in shownSettings nor in countedSettings", f.Name())
		}
		if plain := !f.IsList() && !f.IsMap() && f.Message() == nil && f.Kind() != protoreflect.StringKind && f.Kind() != protoreflect.BytesKind; !plain && slices.Contains(shownSettings, f.Name()) {
			t.Errorf("%s can hold a text and is in shownSettings", f.Name())
		}
	}
	if len(known) != fields.Len() {
		t.Error("a listed setting does not exist")
	}
}

// Task: TASK-0581 AC-02
func TestDiagnosticsFitTheirBound(t *testing.T) {
	d := ordinary(t)
	long := docker.ContainerSummary{ID: strings.Repeat("a", 64), Name: "halvo-" + strings.Repeat("a", 120), Image: "a/" + strings.Repeat("a", 179) + ":1@sha256:" + strings.Repeat("a", 64), State: "restarting"}
	d.containers = func(context.Context) ([]docker.ContainerSummary, int, error) {
		return slices.Repeat([]docker.ContainerSummary{long}, 3*maxBundleContainers), 1 << 20, nil
	}
	for range logTailRecords {
		d.log.add(strings.Repeat("x", logTailLine))
	}
	text, _ := d.collect(t.Context(), &daemonv1.CollectDiagnostics{IncludeLogs: true, IncludeEndpoints: true, LogLines: 500})
	if len(text) > 1<<20-64<<10 || strings.Count(text, " image=docker.io/a/") != maxBundleContainers || !strings.Contains(text, "\nand 1000 more\n") || strings.Count(text, strings.Repeat("x", logTailLine)) != logTailRecords {
		t.Fatal(len(text))
	}
}

// The panel gets a code for each failure; the texts stay in the node's log.
//
// Task: TASK-0581 AC-01
func TestNodeOperator(t *testing.T) {
	var logged strings.Builder
	db := maintenanceStore(t)
	rt := &fakePrune{images: []docker.Image{
		{ID: "sha256:1", Tags: []string{yolks + ":b"}, Size: 5},
		{ID: "sha256:2", Tags: []string{yolks + ":a"}, Size: 7},
		{ID: "sha256:3", Tags: []string{yolks + ":c", yolks + ":d"}, Size: 9},
	}}
	usage := docker.DiskUsage{Containers: -1, Images: 1 << 40, BuildCache: 3, ImagesTotal: 1 << 40, ImagesActive: 2}
	var failed error
	o := nodeOperator{usage: func(context.Context) (docker.DiskUsage, error) { return usage, failed }, pruner: imagePruner{rt: rt, set: pullSet(t), db: db}, bundle: ordinary(t), logger: slog.New(slog.NewTextHandler(&logged, nil))}

	u, err := o.DiskUsage(t.Context())
	if err != nil || u.GetContainersBytes() != 0 || u.GetImagesBytes() != 1<<40 || u.GetBuildCacheBytes() != 3 || u.GetImagesTotal() != 1<<32-1 || u.GetImagesActive() != 2 {
		t.Fatal(u, err)
	}
	failed = errors.New("docker")
	if _, err = o.DiskUsage(t.Context()); err == nil {
		t.Fatal("no error")
	}
	for _, dryRun := range []bool{true, false} {
		p, err := o.PruneImages(t.Context(), dryRun)
		if err != nil || p.GetDryRun() != dryRun || p.GetImagesRemoved() != 2 || p.GetReclaimedBytes() != 12 || strings.Join(p.GetImages(), " ") != yolks+":a "+yolks+":b" {
			t.Fatal(p, err)
		}
	}
	if !strings.Contains(logged.String(), `msg="unused image not removed" image="`+yolks+":c, "+yolks+":d") {
		t.Fatal(logged.String())
	}
	ctx, cancel := context.WithCancel(t.Context())
	if text, _, err := o.Diagnostics(ctx, &daemonv1.CollectDiagnostics{}); err != nil || text == "" {
		t.Fatal(err)
	}
	cancel()
	if _, _, err := o.Diagnostics(ctx, &daemonv1.CollectDiagnostics{}); err == nil {
		t.Fatal("a canceled bundle was handed out")
	}
}
