//go:build halvo_restic

package backups_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/backups"
	"github.com/halvo/halvo/internal/panel/backups/gatewayproxy"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/restic"
	"github.com/halvo/halvo/internal/shared/secret"
)

// nodeClient is a node with exactly its own access: the gateway credential and
// the repository password, never S3 credentials or the panel's full access.
type nodeClient struct {
	t          *testing.T
	g          *realGateway
	repository string
	credential secret.Secret
}

func (n nodeClient) do(method, path string, body []byte) (int, []byte) {
	n.t.Helper()
	return n.request(method, path, body, "")
}

func (n nodeClient) request(method, path string, body []byte, accept string) (int, []byte) {
	n.t.Helper()
	req, err := http.NewRequestWithContext(n.t.Context(), method, n.g.server.URL+"/restic/"+n.repository+path, bytes.NewReader(body))
	if err != nil {
		n.t.Fatal(err)
	}
	req.SetBasicAuth(n.repository, n.credential.Reveal())
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	res, err := n.g.server.Client().Do(req)
	if err != nil {
		n.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		n.t.Fatal(err)
	}
	return res.StatusCode, data
}

// list uses the REST v2 listing that restic itself requests.
func (n nodeClient) list(kind string) []string {
	n.t.Helper()
	status, data := n.request(http.MethodGet, "/"+kind+"/", nil, "application/vnd.x.restic.rest.v2")
	var entries []struct {
		Name string `json:"name"`
	}
	if status != http.StatusOK || json.Unmarshal(data, &entries) != nil {
		n.t.Fatalf("list %s: %d", kind, status)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name)
	}
	return names
}

// probingRunner lets the node try an upload while the panel verifies, and
// records the guard's restic calls with their outcome.
type probingRunner struct {
	backups.SharedRunner
	during func()
	calls  *[]string
}

func (p probingRunner) record(call string, err error) {
	if err != nil {
		call += "=" + err.Error()
	}
	*p.calls = append(*p.calls, call)
}

func (p probingRunner) Check(ctx context.Context, repo backups.Repo, subset string) error {
	if subset == restic.CheckStructure && p.during != nil {
		p.during()
	}
	err := p.SharedRunner.Check(ctx, repo, subset)
	p.record("check:"+subset, err)
	return err
}

func (p probingRunner) DuplicateBlobs(ctx context.Context, repo backups.Repo) (bool, error) {
	duplicate, err := p.SharedRunner.DuplicateBlobs(ctx, repo)
	p.record(fmt.Sprintf("duplicates:%t", duplicate), err)
	return duplicate, err
}

func (p probingRunner) Prune(ctx context.Context, repo backups.Repo) error {
	err := p.SharedRunner.Prune(ctx, repo)
	p.record("prune", err)
	return err
}

// T-K01, priority h: a node that only holds its gateway credential and the
// repository password plants a forged index and forged packs, so every blob of
// the panel's known snapshot is listed a second time in a same-size pack whose
// bytes are not that blob. Pinned restic prune keeps either copy and then
// deletes the other pack (observed with 0.19.1: 5 of 6 runs lost the file),
// and restic check without --read-data reports no error. The panel's guarded
// prune must refuse, flag the repository and keep the known data restorable;
// node uploads are refused (423) while the panel verifies. Both gateway kinds.
func TestPinnedPruneGuardRefusesNodeForgedIndex(t *testing.T) {
	for _, kind := range []string{"rest-server", "rclone"} {
		t.Run(kind, func(t *testing.T) {
			w := setup(t)
			g := newRealGateway(t, kind, w.target)
			w.s.DiskRootBases = append(w.s.DiskRootBases, g.dir) // SPEC-0012 D57
			ctx := t.Context()
			input := backups.TargetInput{Name: "guarded", Kind: g.target.View.Kind, Root: g.target.View.Root, GatewayURL: g.target.View.GatewayUrl, CAPEM: &g.target.CA, S3: g.target.View.S3, IsDefault: true}
			if kind == "rclone" {
				input.Secret = secret.New("fixture-secret")
			}
			if _, err := w.s.SaveTarget(ctx, w.subj, w.target, input); err != nil {
				t.Fatal(err)
			}
			var calls []string
			probe := &probingRunner{SharedRunner: backups.SharedRunner{BinaryPath: pinned(t, "restic")}, calls: &calls}
			w.s.Runner = probe
			w.s.Gateway = nil
			w.s.Backend = nil
			w.s.Clock = clock.System{}
			options := g.network
			options.GatewayDirectory = g.dir
			options.GatewayStateDirectory = g.dir
			options.ResticPath = pinned(t, "restic")
			w.s.ConfigureRuntime(options)
			files := w.s.Gateway.(*backups.GatewayFiles)
			files.Reload = g.files.Reload
			files.ProbeCredential = backups.CredentialProbe(true)

			r := w.repository(t)
			if err := w.s.Work(ctx, backups.JobArgs{Operation: "init", RepositoryID: r.ID}); err != nil {
				t.Fatal(err)
			}
			target, err := w.s.Target(ctx, nil, w.target)
			if err != nil {
				t.Fatal(err)
			}
			node := nodeClient{t: t, g: g, repository: r.ID, credential: secret.New("node-gateway-credential")}
			// The node's credential is the repository's own, so every later
			// gateway_sync (measurement, budgets) keeps publishing it.
			sealed, err := keys.Seal(w.s.Master, "repository/"+r.ID+"/credential", node.credential)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.p.Pool.Exec(ctx, `UPDATE backups.repositories SET credential_password=$2,credential_previous=NULL WHERE id=$1`, r.ID, sealed); err != nil {
				t.Fatal(err)
			}
			if err := files.Sync(ctx, target, []backups.Credential{{RepositoryID: r.ID, Password: node.credential, Bound: 1 << 30}}); err != nil {
				t.Fatalf("node credential: %v", err)
			}
			access, err := w.s.TransferPrepareAccess(ctx, r.ID)
			if err != nil {
				t.Fatal(err)
			}
			password := secret.New(access.GetPassword())
			native, err := restic.New(restic.Config{BinaryPath: pinned(t, "restic"), Timeout: 2 * time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			remote := restic.Repo{Location: "rest:" + g.server.URL + "/restic/" + r.ID, User: secret.New(r.ID), Pass: node.credential, Password: password, CACert: []byte(g.target.CA)}

			// The node's legitimate backup, recorded by the panel as known.
			source := filepath.Join(t.TempDir(), "world.dat")
			payload := make([]byte, 300<<10)
			if _, err := rand.Read(payload); err != nil {
				t.Fatal(err)
			}
			if os.WriteFile(source, payload, 0o600) != nil {
				t.Fatal("source")
			}
			summary, err := native.Backup(ctx, remote, restic.BackupOptions{Paths: []string{source}, AttemptTag: "halvo:attempt=guarded"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.p.Pool.Exec(ctx, `INSERT INTO backups.backups(id,repository_id,server_id,name,state,snapshot_id,created_at) VALUES($1,$2,$3,'known','succeeded',$4,now())`, ids.New(ids.Backup), r.ID, w.server, summary.SnapshotID); err != nil {
				t.Fatal(err)
			}
			restorable := func() bool {
				full, err := w.s.FullAccess(ctx, r)
				if err != nil {
					t.Fatal(err)
				}
				defer full.Close()
				var out bytes.Buffer
				repo := restic.Repo{Location: full.Location, Password: full.Password, CACert: full.CACert, Proxy: full.Proxy.Reveal(), S3AccessKey: full.S3AccessKey, S3SecretKey: full.S3SecretKey, S3Region: full.S3Region, S3BucketLookup: full.S3BucketLookup}
				return native.Dump(ctx, repo, summary.SnapshotID, source, &out) == nil && bytes.Equal(out.Bytes(), payload)
			}
			marker, _ := gatewayproxy.FreezePath(filepath.Join(g.dir, w.target), r.ID)
			lockPath := func(b []byte) string { return "/locks/" + hashID(b) }

			// 1. A clean repository passes the guard; the node is frozen meanwhile.
			frozenStatus := 0
			probe.during = func() {
				body := []byte("a lock of the node during the verification")
				frozenStatus, _ = node.do(http.MethodPost, lockPath(body), body)
			}
			if err := w.s.Work(ctx, backups.JobArgs{Operation: "prune", RepositoryID: r.ID}); err != nil {
				t.Fatalf("clean guarded prune: %v %q", err, calls)
			}
			if !slices.Equal(calls, []string{"check:", "duplicates:false", "prune"}) {
				t.Fatalf("clean guard calls %q", calls)
			}
			if frozenStatus != http.StatusLocked {
				t.Fatalf("node upload during verification: %d", frozenStatus)
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("freeze marker survived the prune")
			}
			// Accepted again after the thaw; the node removes its probe lock.
			thawed := []byte("a lock of the node after the end of the freeze")
			if status, _ := node.do(http.MethodPost, lockPath(thawed), thawed); status != http.StatusOK {
				t.Fatalf("node upload after thaw: %d", status)
			}
			if status, _ := node.do(http.MethodDelete, lockPath(thawed), nil); status != http.StatusOK {
				t.Fatalf("node lock removal: %d", status)
			}
			probe.during = nil
			if !restorable() {
				t.Fatal("clean prune broke the known snapshot")
			}

			// 2. The node forges: it reads the repository through the gateway,
			// corrupts one ciphertext byte of every pack (the header at the end
			// stays valid, the size is unchanged, the content hash and so the
			// name change), lets restic rebuild an index from those headers and
			// uploads the forged packs and index with its own credential.
			original := node.list("data")
			local := t.TempDir()
			for _, dir := range []string{"data", "index", "keys", "locks", "snapshots"} {
				if err := os.MkdirAll(filepath.Join(local, dir), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			fetch := func(path, to string) []byte {
				status, data := node.do(http.MethodGet, path, nil)
				if status != http.StatusOK {
					t.Fatalf("node read %s: %d", path, status)
				}
				if to != "" {
					if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(to, data, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return data
			}
			fetch("/config", filepath.Join(local, "config"))
			for _, kind := range []string{"keys", "index"} {
				for _, name := range node.list(kind) {
					fetch("/"+kind+"/"+name, filepath.Join(local, kind, name))
				}
			}
			for _, name := range original {
				data := fetch("/data/"+name, "")
				data[0] ^= 0xff
				forged := hashID(data)
				if err := os.MkdirAll(filepath.Join(local, "data", forged[:2]), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(local, "data", forged[:2], forged), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			repair := exec.CommandContext(ctx, pinned(t, "restic"), "--no-cache", "-q", "-r", local, "repair", "index", "--read-all-packs") //nolint:gosec // the pinned restic binary on the test's t.TempDir repository
			repair.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "RESTIC_PASSWORD=" + password.Reveal()}
			if out, err := repair.CombinedOutput(); err != nil {
				t.Fatalf("forging the index: %v %s", err, out)
			}
			planted := 0
			present := map[string]bool{}
			for _, kind := range []string{"data", "index"} {
				for _, name := range node.list(kind) {
					present[kind+"/"+name] = true
				}
			}
			if err := filepath.WalkDir(local, func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				rel, _ := filepath.Rel(local, path)
				kind, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
				if kind != "index" && kind != "data" {
					return nil
				}
				if present[kind+"/"+d.Name()] {
					return nil
				}
				data, err := os.ReadFile(path) //nolint:gosec // a path from WalkDir over the test's t.TempDir repository
				if err != nil {
					return err
				}
				if status, _ := node.do(http.MethodPost, "/"+kind+"/"+d.Name(), data); status != http.StatusOK {
					t.Fatalf("node upload %s/%s: %d", kind, d.Name(), status)
				}
				planted++
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if planted <= len(original) {
				t.Fatalf("planted %d objects for %d packs", planted, len(original))
			}

			// 3. The panel's prune refuses, flags and keeps everything.
			calls = nil
			if err := w.s.Work(ctx, backups.JobArgs{Operation: "prune", RepositoryID: r.ID}); err != nil {
				t.Fatalf("refusal is settled, not a job failure: %v %q", err, calls)
			}
			// restic check without --read-data passes the forged repository;
			// only reading every pack exposes it, and prune never runs.
			if !slices.Equal(calls, []string{"check:", "duplicates:true", "check:all=restic: backup_failed"}) {
				t.Fatalf("forged guard calls %q", calls)
			}
			var reason *string
			if err := w.p.Pool.QueryRow(ctx, `SELECT integrity_refusal FROM backups.repositories WHERE id=$1`, r.ID).Scan(&reason); err != nil {
				t.Fatal(err)
			}
			if reason == nil || *reason != backups.IntegrityReadDataFailed {
				t.Fatalf("repository not flagged: %v", reason)
			}
			after := node.list("data")
			for _, name := range original {
				if !slices.Contains(after, name) {
					t.Fatalf("known pack %s deleted", name)
				}
			}
			if !restorable() {
				t.Fatal("known snapshot lost")
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("freeze marker survived the refusal")
			}
		})
	}
}
