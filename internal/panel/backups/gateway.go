package backups

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/sys/unix"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/backups/gatewayctl"
	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/shared/atomicfile"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// panelFile is how the gateway's files are written: 0600, missing parent
// directories created 0700.
var panelFile = atomicfile.Options{Perm: 0o600, MkdirPerm: 0o700}

// GatewayFiles writes the gateway's private configuration then reloads/restarts
// the correct binary. ProbeCredential verifies both acceptance and revocation.
type GatewayFiles struct {
	Directory      string
	StateDirectory string
	// SocketDirectory holds <target_id>/upstream.sock ("" is Directory).
	SocketDirectory string
	Reload          func(context.Context, string, bool) error
	ProbeCredential func(context.Context, Target, string, secret.Secret) (bool, error)
	TargetSecret    func(Target) (secret.Secret, error)
	ProbeTarget     func(context.Context, Target) error

	// upstreams holds, per gateway_s3 target, a digest of the rclone inputs
	// (htpasswd, remote configuration, plan) the running upstream was last
	// restarted with and verified against. D71: rclone reads them only at
	// start, so it is restarted only when they change; a restart drops every
	// in-flight node request (TASK-0243). In memory only: the first sync of a
	// panel process restarts once.
	mu        sync.Mutex
	upstreams map[string][sha256.Size]byte
}

// upstreamCurrent reports whether target's upstream verifiably runs with the
// inputs of digest.
func (g *GatewayFiles) upstreamCurrent(target string, digest [sha256.Size]byte) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	current, ok := g.upstreams[target]
	return ok && current == digest
}

// setUpstream records (ok) or forgets the verified upstream inputs. Forgetting
// happens before every reload, so a failed restart or probe is retried with a
// restart by the next sync even though the files already carry the inputs.
func (g *GatewayFiles) setUpstream(target string, digest [sha256.Size]byte, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !ok {
		delete(g.upstreams, target)
		return
	}
	if g.upstreams == nil {
		g.upstreams = map[string][sha256.Size]byte{}
	}
	g.upstreams[target] = digest
}

// Probe is supplied by the real-backend adapter so the disposable probe repo
// goes through init/cat-config as well as gateway login.
func (g *GatewayFiles) Probe(ctx context.Context, t Target) error {
	if g.ProbeTarget == nil {
		return unavailable()
	}
	return g.ProbeTarget(ctx, t)
}

// Capture obtains a watermark before measuring the backend, never afterwards.
func (g *GatewayFiles) Capture(_ context.Context, t Target) (gatewayproxy.Watermark, error) {
	return gatewayproxy.ReadWatermark(filepath.Join(g.StateDirectory, t.View.Id+".json"))
}

// Refusals reads the local secret-free journal, never the network.
func (g *GatewayFiles) Refusals(_ context.Context, t Target) (gatewayproxy.RefusalJournal, error) {
	if !filepath.IsAbs(g.StateDirectory) || !ids.Valid(ids.BackupTarget, t.View.Id) {
		return gatewayproxy.RefusalJournal{}, unavailable()
	}
	return gatewayproxy.ReadRefusals(filepath.Join(g.StateDirectory, t.View.Id+".json"))
}

// Sync publishes budgets before enabling credentials and checks both passwords.
// Credentials are never handed to a node until this entire operation succeeds.
func (g *GatewayFiles) Sync(ctx context.Context, t Target, credentials []Credential) error {
	if g.ProbeCredential == nil || !filepath.IsAbs(g.Directory) || !filepath.IsAbs(g.StateDirectory) || !ids.Valid(ids.BackupTarget, t.View.Id) {
		return unavailable()
	}
	dir := filepath.Join(g.Directory, t.View.Id)
	var ht strings.Builder
	b := gatewayproxy.Budgets{ConfigurationID: ids.New(ids.Command), RefusalAckJournalID: t.RefusalJournalID, RefusalAckSequence: t.RefusalAckSequence, Revision: t.Revision, UploadedAtStart: t.UploadedAtStart, MaxBytes: t.View.MaxBytes, Repositories: map[string]gatewayproxy.Budget{}}
	if t.View.MinFreeBytes != nil {
		b.MinFreeBytes = *t.View.MinFreeBytes
	}
	if t.View.UsedBytes != nil {
		b.Used = *t.View.UsedBytes
	}
	if t.View.Root != nil && t.View.Kind == openapi.GatewayDisk {
		b.DiskRoot = *t.View.Root
		// SPEC-0012 D57: the root helper creates a missing root when it
		// starts the upstream; the panel creates none. Until then the
		// capacity is read from the nearest existing directory above it.
		if t.View.MinFreeBytes == nil {
			var stat unix.Statfs_t
			if err := unix.Statfs(existingAncestor(b.DiskRoot), &stat); err != nil {
				return unavailable()
			}
			// Divide before multiplication; the capacity's five percent fits
			// a signed byte counter on every supported host filesystem.
			if stat.Bsize < 1 || stat.Blocks/20 > (^uint64(0)>>1)/uint64(stat.Bsize) {
				return unavailable()
			}
			b.MinFreeBytes = int64((stat.Blocks / 20) * uint64(stat.Bsize)) //nolint:gosec // bounded above
		}
	}
	previousHashes := existingGatewayHashes(dir)
	for _, c := range credentials {
		if !ids.Valid(ids.BackupRepository, c.RepositoryID) || c.Password.IsZero() {
			return unavailable()
		}
		hash := previousHashes[c.RepositoryID]
		if len(hash) == 0 || bcrypt.CompareHashAndPassword(hash, c.Password.RevealBytes()) != nil {
			var err error
			hash, err = bcrypt.GenerateFromPassword(c.Password.RevealBytes(), bcrypt.DefaultCost)
			if err != nil {
				return unavailable()
			}
		}
		fmt.Fprintf(&ht, "%s:%s\n", c.RepositoryID, hash)
		b.Repositories[c.RepositoryID] = gatewayproxy.Budget{Bound: c.Bound, Used: c.Used, UploadedAtStart: c.UploadedAtStart}
	}
	budgets, err := json.Marshal(b)
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFile(filepath.Join(dir, "budgets.json"), budgets, panelFile); err != nil {
		return err
	}
	// The upstream's inputs, in a length-prefixed digest (see upstreams).
	inputs := sha256.New()
	addInput := func(data []byte) {
		_, _ = fmt.Fprintf(inputs, "%d:", len(data))
		_, _ = inputs.Write(data)
	}
	if t.View.Kind == openapi.GatewayS3 {
		if t.View.S3 == nil || g.TargetSecret == nil {
			return unavailable()
		}
		key, err := g.TargetSecret(t)
		if err != nil {
			return err
		}
		s3 := t.View.S3
		for _, v := range []string{s3.Endpoint, s3.Region, s3.AccessKeyId, key.Reveal()} {
			if strings.ContainsAny(v, "\r\n\x00") {
				return unavailable()
			}
		}
		var config bytes.Buffer
		fmt.Fprintf(&config, "[halvo]\ntype = s3\nprovider = Other\nendpoint = %s\nregion = %s\naccess_key_id = %s\nforce_path_style = %t\nsecret_access_key = ", s3.Endpoint, s3.Region, s3.AccessKeyId, effectiveS3Path(s3.Endpoint, s3.PathStyle))
		// Secret bytes go directly to the private file payload, never a formatter.
		config.Write(key.RevealBytes())
		config.WriteByte('\n')
		if err := atomicfile.WriteFile(filepath.Join(dir, "rclone.conf"), config.Bytes(), panelFile); err != nil {
			return err
		}
		addInput(config.Bytes())
	}
	if err := atomicfile.WriteFile(filepath.Join(dir, "htpasswd"), []byte(ht.String()), panelFile); err != nil {
		return err
	}
	addInput([]byte(ht.String()))
	socketDir := g.SocketDirectory
	if socketDir == "" {
		socketDir = g.Directory
	}
	plan := GatewayPlan{TargetID: t.View.Id, Kind: "rest-server", BinaryPath: "/usr/lib/halvo/bin/rest-server", Socket: filepath.Join(socketDir, t.View.Id, "upstream.sock"), Htpasswd: filepath.Join(dir, "htpasswd")}
	if t.View.Root != nil {
		plan.Root = *t.View.Root
	}
	for _, c := range credentials {
		if c.Bound > plan.MaxRepoBytes {
			plan.MaxRepoBytes = c.Bound
		}
	}
	if t.View.Kind == openapi.GatewayS3 {
		cfg, err := s3ProxyConfig(t.View.S3.Endpoint, t.View.S3.Bucket, s3Lookup(t.View.S3.PathStyle))
		if err != nil {
			return err
		}
		plan.Kind = "rclone"
		// rest-server's --max-size has no rclone counterpart (the proxy
		// enforces bounds, D86); a bound change must not restart rclone.
		plan.MaxRepoBytes = 0
		plan.BinaryPath = "/usr/lib/halvo/bin/rclone"
		plan.RcloneConfig = filepath.Join(dir, "rclone.conf")
		plan.Remote = "halvo:" + t.View.S3.Bucket
		if t.View.S3.Prefix != "" {
			plan.Remote += "/" + t.View.S3.Prefix
		}
		plan.Endpoint = cfg.Endpoint
		plan.S3Bucket = t.View.S3.Bucket
		plan.S3BucketLookup = cfg.S3BucketLookup
		plan.SavedAddresses = t.SavedAddresses
		plan.AllowPrivateNetwork = t.View.AllowPrivateNetwork
	}
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFile(filepath.Join(dir, "upstream.json"), data, panelFile); err != nil {
		return err
	}
	addInput(data)
	var digest [sha256.Size]byte
	copy(digest[:], inputs.Sum(nil))
	// rest-server re-reads its htpasswd on reload (SIGHUP); rclone ignores
	// SIGHUP (a reload still starts a stopped instance) and is restarted only
	// for new inputs (D71).
	restart := t.View.Kind == openapi.GatewayS3 && !g.upstreamCurrent(t.View.Id, digest)
	g.setUpstream(t.View.Id, digest, false)
	reload := g.Reload
	if reload == nil {
		reload = systemReload
	}
	if err := reload(ctx, t.View.Id, restart); err != nil {
		return unavailable()
	}
	// systemctl/SIGHUP delivery is not proof of application. The unique snapshot
	// identity also covers credential/bound/ack changes at the same measurement
	// revision; a retry must observe this exact configuration before success.
	revision, configuration, err := gatewayproxy.AppliedConfiguration(filepath.Join(g.StateDirectory, t.View.Id+".json"))
	if err != nil || revision != b.Revision || configuration != b.ConfigurationID {
		return unavailable()
	}
	for _, c := range credentials {
		ok, err := g.ProbeCredential(ctx, t, c.RepositoryID, c.Password)
		if err != nil || !ok {
			return unavailable()
		}
		if !c.Previous.IsZero() {
			ok, err := g.ProbeCredential(ctx, t, c.RepositoryID, c.Previous)
			if err != nil || ok {
				return unavailable()
			}
		}
	}
	if t.View.Kind == openapi.GatewayS3 {
		g.setUpstream(t.View.Id, digest, true)
	}
	return nil
}

// existingAncestor is path or its nearest existing parent directory.
func existingAncestor(path string) string {
	for {
		if _, err := os.Stat(path); err == nil {
			return path
		}
		parent := filepath.Dir(path)
		if parent == path {
			return path
		}
		path = parent
	}
}

// Keep a verified unchanged bcrypt hash stable across minute-by-minute budget
// syncs, so those reloads do not invalidate the proxy's authentication cache.
// Malformed/missing previous files are replaced; their contents are never logged.
func existingGatewayHashes(dir string) map[string][]byte {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open("htpasswd")
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	limited := &io.LimitedReader{R: f, N: (2 << 20) + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 256), 256)
	hashes := map[string][]byte{}
	for scanner.Scan() {
		user, hash, ok := strings.Cut(scanner.Text(), ":")
		cost, err := bcrypt.Cost([]byte(hash))
		if !ok || !ids.Valid(ids.BackupRepository, user) || len(hash) != 60 || err != nil || cost != bcrypt.DefaultCost || len(hashes) >= 10000 {
			return nil
		}
		hashes[user] = []byte(hash)
	}
	if scanner.Err() != nil || limited.N <= 0 {
		return nil
	}
	return hashes
}

// gatewayUnits queues the unit operations for the root helper (SPEC-0012
// D55): the panel and the gateway proxy never call systemctl themselves.
// A package variable only so tests of other packages can swap the spool;
// it holds no domain state.
var gatewayUnits = gatewayctl.Client{}

// systemReload is the default Reload: the upstream is reloaded (rest-server
// re-reads its htpasswd on SIGHUP) or, for rclone, restarted (D71), then the
// proxy reloads its budgets; reload starts a stopped instance.
func systemReload(ctx context.Context, target string, restart bool) error {
	if !ids.Valid(ids.BackupTarget, target) {
		return unavailable()
	}
	verb := gatewayctl.VerbReload
	if restart {
		verb = gatewayctl.VerbRestart
	}
	// target is a generated bkt_ identifier, never a free-form value; the
	// helper validates it again and checks it against the database.
	if err := gatewayUnits.Do(ctx, gatewayctl.Request{TargetID: target, Unit: gatewayctl.UnitUpstream, Verb: verb}); err != nil {
		return unavailable()
	}
	if err := gatewayUnits.Do(ctx, gatewayctl.Request{TargetID: target, Unit: gatewayctl.UnitProxy, Verb: gatewayctl.VerbReload}); err != nil {
		return unavailable()
	}
	return nil
}

// RestartGateway proves all requests of an earlier proxy process have ended:
// the proxy asks the root helper to restart its upstream (D55) and waits for
// the result. Units are named from a validated target ID, never an operator
// shell string.
func RestartGateway(ctx context.Context, target string) error {
	if !ids.Valid(ids.BackupTarget, target) {
		return unavailable()
	}
	if err := gatewayUnits.Do(ctx, gatewayctl.Request{TargetID: target, Unit: gatewayctl.UnitUpstream, Verb: gatewayctl.VerbRestart}); err != nil {
		return unavailable()
	}
	return nil
}
