package doctor_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/doctor"
	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/tlsacme"
	"github.com/halvo/halvo/internal/shared/units"
)

func find(r doctor.Report, id string) doctor.Check {
	for _, c := range r.Checks {
		if c.ID == id && c.Node == "" {
			return c
		}
	}
	return doctor.Check{}
}

// SPEC-0012 D23, D45(10): the mail delivery status, the update state, the
// maintenance marker, the channel index freshness and the redaction of
// tokens and JWTs in every detail.
func TestDoctorChecksAndRedaction(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	pub := filepath.Join(dir, "public")
	if err := os.MkdirAll(pub, 0o750); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(pub, "maintenance"), nil, 0o600)
	_ = os.WriteFile(filepath.Join(pub, "state.json"), publicState("rollback_failed", false), 0o600)
	state := filepath.Join(dir, "index-state.json")
	_ = os.WriteFile(state, []byte(`{"schema":1,"channels":{"stable":{"issued_at":"2026-09-01T00:00:00Z","index_sha256":"`+strings.Repeat("a", 64)+`"}}}`), 0o600)
	jwt := "eyJhbGciOiJFZERTQSJ9.eyJzdWIiOiJ4In0.c2lnbmF0dXJl"
	opaque := "halvo_enroll_" + strings.Repeat("a", 52) + "_abcdefg"
	paused := now.Add(time.Minute)
	in := doctor.Inputs{
		Now: func() time.Time { return now }, UpdatePublicDir: pub, IndexStateFile: state,
		Keys: func() [2]string { return [2]string{"0123456789ABCDEF", ""} },
		Mail: func(context.Context) (mail.Status, bool, error) {
			return mail.Status{Failures: 2, Stage: "auth", Code: 535, Detail: "535 bad token " + jwt + " " + opaque, PausedUntil: &paused}, true, nil
		},
	}
	r := doctor.Run(context.Background(), in)
	smtp := find(r, "smtp")
	if smtp.Status != doctor.Warning || strings.Contains(smtp.Detail, jwt) || strings.Contains(smtp.Detail, opaque) || !strings.Contains(smtp.Detail, "[redacted]") || !strings.Contains(smtp.Detail, "stage auth, reply 535") {
		t.Fatalf("smtp: %+v", smtp)
	}
	for id, status := range map[string]string{"maintenance": doctor.Warning, "update": doctor.Failed, "channel_index": doctor.Warning,
		"release_keys": doctor.OK, "database": doctor.Failed, "service": doctor.Unknown} {
		if c := find(r, id); c.Status != status {
			t.Errorf("%s: %+v, want %s", id, c, status)
		}
	}
	if r.Status != doctor.Failed || r.ExitCode() != 2 {
		t.Fatalf("overall %s exit %d", r.Status, r.ExitCode())
	}
	if doctor.EmbeddedVersion() < 93 {
		t.Fatalf("embedded migration version %d", doctor.EmbeddedVersion())
	}
}

// Review N2: node-reported check IDs, statuses and names reach root's
// terminal without control or format characters, bounded in length.
func TestDoctorNodeTextIsTerminalSafe(t *testing.T) {
	for in, want := range map[string]string{
		"container_runtime":      "container_runtime",
		"evil\x1b]0;owned\x07":   "evil?]0;owned?",
		"rtl\u202eoverride":      "rtl?override",
		strings.Repeat("x", 100): strings.Repeat("x", 64),
		"Grüße":                  "Grüße",
	} {
		if got := doctor.TerminalSafe(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func publicState(state string, resolved bool) []byte {
	finished := `"2026-11-26T11:00:00Z"`
	if state == "running" {
		finished = "null"
	}
	return []byte(`{"schema":1,"source":"https://releases.halvo.invalid","run":{"run_id":"upd_01m8cgah5cepx81wx0begrj196",
		"from_version":"1.1.0","to_version":"1.2.0","channel":"stable","state":"` + state + `","step":"migrate","failed_step":"migrate",
		"error_code":"update_preflight_failed","detail":"","migrations_ran":true,"schema_before":93,"marker_created":true,
		"resolved":` + map[bool]string{true: "true", false: "false"}[resolved] + `,"dump":"","cached":"",
		"started_at":"2026-11-26T10:00:00Z","updated_at":"2026-11-26T11:00:00Z","finished_at":` + finished + `}}`)
}

// SPEC-0012 D29, D50 (TASK-0114 forward note): the update check reads the
// helper's public state copy; an unresolved rollback_failed fails and names
// `halvo update rollback` / `halvo update resolve`, a resolved one warns, a
// rolled back run warns, a running or succeeded one is ok; the index state
// falls back to the panel's own file when the helper's is not readable.
func TestDoctorUpdateState(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		state    string
		resolved bool
		want     string
		text     string
	}{
		{"rollback_failed", false, doctor.Failed, "sudo halvo update resolve"},
		{"rollback_failed", true, doctor.Warning, "marked resolved"},
		{"rolled_back", false, doctor.Warning, "previous version is running"},
		{"running", false, doctor.OK, "running (migrate)"},
		{"succeeded", false, doctor.OK, "to 1.2.0: succeeded"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "state.json"), publicState(c.state, c.resolved), 0o600); err != nil {
			t.Fatal(err)
		}
		r := doctor.Run(context.Background(), doctor.Inputs{Now: func() time.Time { return now }, UpdatePublicDir: dir,
			IndexStateFile: filepath.Join(dir, "none"), PanelIndexStateFile: filepath.Join(dir, "none")})
		u := find(r, "update")
		if u.Status != c.want || !strings.Contains(u.Detail, c.text) {
			t.Errorf("%s resolved=%v: %+v", c.state, c.resolved, u)
		}
		if c.state == "rollback_failed" && !c.resolved && !strings.Contains(u.Detail, "sudo halvo update rollback") {
			t.Errorf("rollback_failed without the rollback command: %s", u.Detail)
		}
	}
	// A malformed state is unknown, never ok.
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"version":"1.2.0","phase":"rollback_failed"}`), 0o600)
	panel := filepath.Join(dir, "panel-index-state.json")
	_ = os.WriteFile(panel, []byte(`{"schema":1,"channels":{"beta":{"issued_at":"2026-11-25T00:00:00Z","index_sha256":"`+strings.Repeat("b", 64)+`"}}}`), 0o600)
	r := doctor.Run(context.Background(), doctor.Inputs{Now: func() time.Time { return now }, UpdatePublicDir: dir,
		IndexStateFile: filepath.Join(dir, "missing"), PanelIndexStateFile: panel})
	if u := find(r, "update"); u.Status != doctor.Unknown {
		t.Errorf("malformed state: %+v", u)
	}
	if c := find(r, "channel_index"); c.Status != doctor.OK || !strings.Contains(c.Detail, "beta issued 2026-11-25") {
		t.Errorf("panel index state fallback: %+v", c)
	}
}

// Task: TASK-0347 AC-02
func TestDoctorDistinguishesHeldUpdateFromFailedRollback(t *testing.T) {
	for _, c := range []struct {
		step     string
		resolved bool
		status   string
		text     string
	}{
		{"check", false, doctor.Failed, "update held after the health check: the panel stays in maintenance until you decide"},
		{"check", true, doctor.Warning, "update held, marked resolved"},
		{"rollback", false, doctor.Failed, "rollback failed"},
		{"rollback", true, doctor.Warning, "rollback failed"},
	} {
		t.Run(c.step+"/resolved="+map[bool]string{true: "true", false: "false"}[c.resolved], func(t *testing.T) {
			dir := t.TempDir()
			data := strings.ReplaceAll(string(publicState("rollback_failed", c.resolved)), `"migrate"`, `"check"`)
			data = strings.Replace(data, `"step":"check"`, `"step":"`+c.step+`"`, 1)
			if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			u := find(doctor.Run(context.Background(), doctor.Inputs{UpdatePublicDir: dir}), "update")
			if u.Status != c.status || !strings.Contains(u.Detail, c.text) {
				t.Fatalf("got %+v, want %s containing %q", u, c.status, c.text)
			}
			if c.step == "check" && !c.resolved {
				if got := (doctor.Report{Status: u.Status}).ExitCode(); got != 2 {
					t.Errorf("held update exit code = %d, want 2", got)
				}
				for _, unwanted := range []string{"needs your decision at check", "(update_preflight_failed)"} {
					if strings.Contains(u.Detail, unwanted) {
						t.Errorf("held update includes internal diagnostic %q: %s", unwanted, u.Detail)
					}
				}
			}
			if c.step == "check" && strings.Contains(u.Detail, "rollback failed") {
				t.Fatalf("held update reported as a failed rollback: %s", u.Detail)
			}
			if c.step == "check" && !c.resolved {
				for _, command := range []string{"`sudo halvo update resolve`", "`sudo halvo update rollback --restore-database`"} {
					if !strings.Contains(u.Detail, command) {
						t.Errorf("missing %s: %s", command, u.Detail)
					}
				}
			}
		})
	}
}

// SPEC-0013 D25(18), SPEC-0014 D40 (TASK-0124): the disk check renders
// the free space through internal/shared/units in the instance's
// app.units (binary by default).
func TestDiskUnits(t *testing.T) {
	statfs := func(string) (uint64, uint64, error) { return 3 << 30, 10 << 30, nil }
	for sys, want := range map[units.System]string{"": "(3 GiB)", units.Binary: "(3 GiB)", units.Decimal: "(3.2 GB)"} {
		r := doctor.Run(context.Background(), doctor.Inputs{Now: time.Now, Statfs: statfs, DataDir: "/var/lib/halvo", Units: sys})
		if c := find(r, "disk"); c.Status != doctor.OK || !strings.HasSuffix(c.Detail, want) {
			t.Errorf("%q: %+v, want suffix %s", sys, c, want)
		}
	}
}

// SPEC-0012 D23, D54 (S-14): `halvo doctor` names each node's matched
// runtime advisories with component, installed and fixed version, or the
// list state, terminal-safe.
func TestDoctorRuntimeAdvisoryDetail(t *testing.T) {
	raw := []byte(`[{"id":"CVE-2025-31133","severity":"high","matches":[{"component":"runc","installed":"1.2.5","fixed":"1.2.8"}]},
		{"id":"CVE-2025-52881\u001b[2J","severity":"high","matches":[{"component":"runc","installed":"1.2.5","fixed":"1.2.8"}]}]`)
	verified, missing := "verified", "missing"
	got := doctor.RuntimeAdvisoryDetail(raw, &verified)
	if !strings.Contains(got, "CVE-2025-31133 (high, runc 1.2.5 < 1.2.8)") || strings.Contains(got, "\x1b") || !strings.Contains(got, "warn only") {
		t.Fatalf("detail %q", got)
	}
	if got := doctor.RuntimeAdvisoryDetail([]byte(`[]`), &missing); got != "; advisory list missing (warn only)" {
		t.Fatalf("missing list: %q", got)
	}
	if got := doctor.RuntimeAdvisoryDetail([]byte(`[]`), &verified); got != "" {
		t.Fatalf("clean node: %q", got)
	}
}

// TASK-0323 AC-04: after a public URL change the self-signed directory
// holds the kept certificate and an additional one; doctor lists both
// (names, fingerprint, expiry) without failing, and warns only on expiry.
func TestDoctorReportsEverySelfSignedCertificate(t *testing.T) {
	dir := t.TempDir()
	acmeDir, tlsDir := filepath.Join(dir, "acme"), filepath.Join(dir, "tls")
	old, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"192.0.2.10"}})
	if err != nil {
		t.Fatal(err)
	}
	m, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"staging.example.net"}})
	if err != nil {
		t.Fatal(err)
	}
	extra := m.SelfSignedFingerprintFor("staging.example.net")
	run := func(now time.Time) doctor.Check {
		return find(doctor.Run(context.Background(), doctor.Inputs{Now: func() time.Time { return now }, SelfSignedDir: tlsDir,
			UpdatePublicDir: filepath.Join(dir, "public"), IndexStateFile: filepath.Join(dir, "none.json"), PanelIndexStateFile: filepath.Join(dir, "none.json")}), "self_signed")
	}
	c := run(time.Now())
	for _, want := range []string{"self-signed.crt for localhost, 192.0.2.10, sha256 " + old.Fingerprint(),
		"self-signed-2.crt for localhost, staging.example.net, sha256 " + extra, "expires 20"} {
		if !strings.Contains(c.Detail, want) {
			t.Fatalf("detail %q lacks %q", c.Detail, want)
		}
	}
	if c.Status != doctor.OK {
		t.Fatalf("status %+v", c)
	}
	if c := run(time.Now().Add(11 * 365 * 24 * time.Hour)); c.Status != doctor.Warning || !strings.Contains(c.Detail, "(expired)") {
		t.Fatalf("expired: %+v", c)
	}
	if c := find(doctor.Run(context.Background(), doctor.Inputs{SelfSignedDir: filepath.Join(dir, "missing"),
		UpdatePublicDir: filepath.Join(dir, "public"), IndexStateFile: filepath.Join(dir, "none.json"), PanelIndexStateFile: filepath.Join(dir, "none.json")}), "self_signed"); c.ID != "" {
		t.Fatalf("reported without certificates: %+v", c)
	}
}

// 01 §4: PostgreSQL 17 is the oldest supported version.
func TestDoctorPostgresVersion(t *testing.T) {
	for v, want := range map[string]doctor.Check{
		"16.10": {ID: "database", Status: doctor.Warning, Detail: "PostgreSQL 16.10 is older than the supported 17"},
		"17.0":  {ID: "database", Status: doctor.OK, Detail: "PostgreSQL 17.0"},
		"18.7 (Ubuntu 18.7-1.pgdg24.04+5)": {ID: "database", Status: doctor.OK,
			Detail: "PostgreSQL 18.7 (Ubuntu 18.7-1.pgdg24.04+5)"},
	} {
		if got := doctor.PostgresVersion(v); got != want {
			t.Errorf("%s: %+v, want %+v", v, got, want)
		}
	}
}
