// Package doctor implements `halvo doctor [--json]` (SPEC-0012 D23, D43,
// D45(1), D45(10), D-SYS-09, D-SYS-17; TASK-0116): one diagnostics report
// of the panel installation and of every node's last `halvod doctor` result
// (Node.checks, SPEC-0004 D29), for the operator and for support.
//
// Every detail passes the log redaction (tokens, JWTs and credentials in
// URLs become [redacted]); the report never contains a secret value.
package doctor

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/halvo/halvo/internal/panel/mail"
	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/platform/updates"
	"github.com/halvo/halvo/internal/panel/tlsacme"
	"github.com/halvo/halvo/internal/shared/logredact"
	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/units"
)

// Statuses, worst last.
const (
	OK      = "ok"
	Unknown = "unknown"
	Warning = "warning"
	Failed  = "failed"
)

// Default paths (SPEC-0012 D29, D38(8), D39).
const (
	DefaultUpdatePublicDir = updates.PublicDir
	// DefaultIndexStateFiles are the helper's index state (root only, D50)
	// and the panel's check job's own (TASK-0114); the newest readable one
	// is reported.
	DefaultIndexStateFile      = "/var/lib/halvo-update/private/index-state.json"
	DefaultPanelIndexStateFile = "/var/lib/halvo/update-index/index-state.json"
	IndexStaleAfter            = 30 * 24 * time.Hour
	CertWarnBefore             = 14 * 24 * time.Hour
)

// Check is one result.
type Check struct {
	ID     string `json:"id"`
	Node   string `json:"node,omitempty"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// Report is the doctor output.
type Report struct {
	GeneratedAt time.Time `json:"generated_at"`
	Status      string    `json:"status"`
	Checks      []Check   `json:"checks"`
}

// Inputs are the sources of the checks; nil functions report unknown.
type Inputs struct {
	Now func() time.Time
	// Pool is the database (nil with DBErr when it is unreachable).
	Pool  *pgxpool.Pool
	DBErr error
	// Service reports the panel unit state (systemctl is-active).
	Service func(ctx context.Context) (string, error)
	// Mail reads the delivery status (mail.Delivery.Status, D45(10)).
	Mail func(ctx context.Context) (mail.Status, bool, error)
	// Statfs returns the free and total bytes of path.
	Statfs  func(path string) (free, total uint64, err error)
	DataDir string
	// Certificate is the PEM certificate the panel serves (files, the ACME
	// cache or the self-signed one) and its kind; empty without TLS.
	Certificate     []byte
	CertificateKind string
	// Domain is the setup domain (ACME), "" without one.
	Domain string
	// SelfSignedDir holds the panel's self-signed certificates (HALVO_TLS_DIR;
	// "" is tlsacme.DefaultSelfSignedDir); each is reported (TASK-0323).
	SelfSignedDir   string
	UpdatePublicDir string
	IndexStateFile  string
	// PanelIndexStateFile is read when IndexStateFile is missing or not
	// readable (a doctor run without root).
	PanelIndexStateFile string
	// Keys returns the built-in release key IDs.
	Keys func() [2]string
	// Units is the instance's app.units (SPEC-0013 D25(18), SPEC-0014
	// D40); "" is binary. CLI output is English (SPEC-0013 D15).
	Units units.System
}

// Run collects every check.
func Run(ctx context.Context, in Inputs) Report {
	if in.Now == nil {
		in.Now = time.Now
	}
	if in.UpdatePublicDir == "" {
		in.UpdatePublicDir = DefaultUpdatePublicDir
	}
	if in.IndexStateFile == "" {
		in.IndexStateFile = DefaultIndexStateFile
	}
	if in.PanelIndexStateFile == "" {
		in.PanelIndexStateFile = DefaultPanelIndexStateFile
	}
	if in.Keys == nil {
		in.Keys = release.BuiltinKeyIDs
	}
	if in.SelfSignedDir == "" {
		in.SelfSignedDir = tlsacme.DefaultSelfSignedDir
	}
	r := Report{GeneratedAt: in.Now().UTC()}
	add := func(c Check) { r.Checks = append(r.Checks, c) }
	add(service(ctx, in))
	add(database(ctx, in))
	add(schema(ctx, in))
	add(logins(ctx, in))
	add(disk(in))
	add(certificate(in))
	if c, ok := selfSigned(in); ok {
		add(c)
	}
	add(acmeCheck(in))
	add(smtp(ctx, in))
	add(updateState(in))
	add(maintenance(in))
	add(releaseKeys(in))
	add(channelIndex(in))
	for _, c := range nodes(ctx, in) {
		add(c)
	}
	red := logredact.New()
	r.Status = OK
	for i := range r.Checks {
		r.Checks[i].Detail = Redact(red, r.Checks[i].Detail)
		r.Status = worst(r.Status, r.Checks[i].Status)
	}
	return r
}

var jwtPattern = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*`)
var opaquePattern = regexp.MustCompile(`halvo_[a-z]{2,16}_[0-9a-z]{20,}(_[0-9a-z]{7})?`)

// Redact removes tokens and JWTs from s: the log redaction plus the
// Halvo opaque token and JWT shapes.
func Redact(red *logredact.Redactor, s string) string {
	s = jwtPattern.ReplaceAllString(s, "[redacted]")
	s = opaquePattern.ReplaceAllString(s, "[redacted]")
	if red != nil {
		s = red.String(s)
	}
	return s
}

func rank(s string) int {
	switch s {
	case OK:
		return 0
	case Unknown:
		return 1
	case Warning:
		return 2
	default:
		return 3
	}
}

func worst(a, b string) string {
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// ExitCode is 0 for ok (unknown included), 1 for a warning, 2 for a failure
// (as `halvo health`).
func (r Report) ExitCode() int {
	switch r.Status {
	case Failed:
		return 2
	case Warning:
		return 1
	}
	return 0
}

// WriteText prints the report for a terminal.
func (r Report) WriteText(w io.Writer) {
	for _, c := range r.Checks {
		id := c.ID
		if c.Node != "" {
			id = "node " + c.Node + ": " + c.ID
		}
		_, _ = fmt.Fprintf(w, "%-8s %-40s %s\n", strings.ToUpper(c.Status), id, c.Detail)
	}
	_, _ = fmt.Fprintf(w, "overall: %s\n", r.Status)
}

// WriteJSON prints the report as JSON (support).
func (r Report) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func service(ctx context.Context, in Inputs) Check {
	c := Check{ID: "service", Status: Unknown, Detail: "systemd is not available"}
	if in.Service == nil {
		return c
	}
	state, err := in.Service(ctx)
	if err != nil {
		return Check{ID: "service", Status: Unknown, Detail: "cannot read the unit state"}
	}
	if state == "active" {
		return Check{ID: "service", Status: OK, Detail: "halvo.service is active"}
	}
	return Check{ID: "service", Status: Failed, Detail: "halvo.service is " + state}
}

func database(ctx context.Context, in Inputs) Check {
	if in.Pool == nil {
		return Check{ID: "database", Status: Failed, Detail: "the database is unreachable"}
	}
	var v string
	if err := in.Pool.QueryRow(ctx, `SHOW server_version`).Scan(&v); err != nil {
		return Check{ID: "database", Status: Failed, Detail: "the database is unreachable"}
	}
	return postgresVersion(v)
}

// minPostgres is the oldest supported PostgreSQL major version (01 §4).
const minPostgres = 17

// postgresVersion rates the server_version v of the panel database.
func postgresVersion(v string) Check {
	major, _ := strconv.Atoi(strings.SplitN(v, ".", 2)[0])
	if major > 0 && major < minPostgres {
		return Check{ID: "database", Status: Warning, Detail: fmt.Sprintf("PostgreSQL %s is older than the supported %d", v, minPostgres)}
	}
	return Check{ID: "database", Status: OK, Detail: "PostgreSQL " + v}
}

// EmbeddedVersion is the highest migration version in the binary.
func EmbeddedVersion() int64 {
	var hi int64
	_ = fs.WalkDir(migrations.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".sql") {
			return nil
		}
		num, _, ok := strings.Cut(filepath.Base(path), "_")
		if !ok {
			return nil
		}
		if n, err := strconv.ParseInt(num, 10, 64); err == nil && n > hi {
			hi = n
		}
		return nil
	})
	return hi
}

func schema(ctx context.Context, in Inputs) Check {
	if in.Pool == nil {
		return Check{ID: "migrations", Status: Unknown, Detail: "the database is unreachable"}
	}
	var applied int64
	if err := in.Pool.QueryRow(ctx, `SELECT COALESCE(max(version_id), 0) FROM platform_goose_version WHERE is_applied`).Scan(&applied); err != nil {
		return Check{ID: "migrations", Status: Failed, Detail: "the schema version cannot be read"}
	}
	embedded := EmbeddedVersion()
	switch {
	case applied < embedded:
		return Check{ID: "migrations", Status: Failed, Detail: fmt.Sprintf("schema %d, binary %d: run halvo migrate", applied, embedded)}
	case applied > embedded:
		return Check{ID: "migrations", Status: Failed, Detail: fmt.Sprintf("schema %d is newer than the binary (%d): schema_too_new", applied, embedded)}
	}
	return Check{ID: "migrations", Status: OK, Detail: fmt.Sprintf("schema %d", applied)}
}

// logins is the D43 check: a single database login keeps the residual
// append-only escalation of SPEC-0008 D62 (T-B11).
func logins(ctx context.Context, in Inputs) Check {
	if in.Pool == nil {
		return Check{ID: "database_logins", Status: Unknown, Detail: "the database is unreachable"}
	}
	residual, err := migrations.AppendOnlyResidual(ctx, in.Pool)
	if err != nil {
		return Check{ID: "database_logins", Status: Unknown, Detail: "the login roles cannot be read"}
	}
	if residual != "" {
		return Check{ID: "database_logins", Status: Warning, Detail: "single-login mode: " + migrations.ResidualWarning(residual)}
	}
	return Check{ID: "database_logins", Status: OK, Detail: "separate owner and runtime logins"}
}

func disk(in Inputs) Check {
	if in.Statfs == nil || in.DataDir == "" {
		return Check{ID: "disk", Status: Unknown, Detail: "no data directory"}
	}
	free, total, err := in.Statfs(in.DataDir)
	if err != nil || total == 0 {
		return Check{ID: "disk", Status: Unknown, Detail: "cannot read the file system of " + in.DataDir}
	}
	pct := float64(free) * 100 / float64(total)
	detail := fmt.Sprintf("%s: %.1f %% free (%s)", in.DataDir, pct, units.FormatBytes(int64(min(free, math.MaxInt64)), in.Units, "en"))
	switch {
	case pct < 2 || free < 256<<20:
		return Check{ID: "disk", Status: Failed, Detail: detail}
	case pct < 10 || free < 2<<30:
		return Check{ID: "disk", Status: Warning, Detail: detail}
	}
	return Check{ID: "disk", Status: OK, Detail: detail}
}

func certificate(in Inputs) Check {
	if len(in.Certificate) == 0 {
		return Check{ID: "certificate", Status: Warning, Detail: "no TLS certificate found; the panel serves plain HTTP or behind a proxy"}
	}
	block, _ := pem.Decode(in.Certificate)
	if block == nil {
		return Check{ID: "certificate", Status: Failed, Detail: "the certificate is not PEM"}
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return Check{ID: "certificate", Status: Failed, Detail: "the certificate cannot be parsed"}
	}
	now := in.Now()
	detail := fmt.Sprintf("%s certificate, expires %s", in.CertificateKind, cert.NotAfter.UTC().Format(time.DateOnly))
	switch {
	case !now.Before(cert.NotAfter):
		return Check{ID: "certificate", Status: Failed, Detail: detail + " (expired)"}
	case cert.NotAfter.Sub(now) < CertWarnBefore:
		return Check{ID: "certificate", Status: Warning, Detail: detail}
	case in.CertificateKind == "self-signed":
		return Check{ID: "certificate", Status: Warning, Detail: detail + "; browsers warn until a domain with ACME is configured"}
	}
	return Check{ID: "certificate", Status: OK, Detail: detail}
}

// selfSigned lists every self-signed certificate of the directory (the main
// one and the additional ones for later public hosts, TASK-0323) with its
// names, fingerprint and expiry; ok is false when there is none. Several
// certificates are normal after a public URL change and never fail the
// report.
func selfSigned(in Inputs) (Check, bool) {
	infos, err := tlsacme.SelfSignedCertificates(in.SelfSignedDir)
	if err != nil {
		return Check{ID: "self_signed", Status: Unknown, Detail: "cannot read the self-signed certificates in " + in.SelfSignedDir}, true
	}
	if len(infos) == 0 {
		return Check{}, false
	}
	now := in.Now()
	status := OK
	parts := make([]string, 0, len(infos))
	for _, c := range infos {
		part := fmt.Sprintf("%s for %s, sha256 %s, expires %s", c.File, strings.Join(c.Hosts, ", "), c.Fingerprint, c.NotAfter.UTC().Format(time.DateOnly))
		switch {
		case !now.Before(c.NotAfter):
			part += " (expired)"
			status = Warning
		case c.NotAfter.Sub(now) < CertWarnBefore:
			part += " (expires soon)"
			status = Warning
		}
		parts = append(parts, part)
	}
	detail := strings.Join(parts, "; ")
	if len(infos) > 1 {
		detail += "; the first is served to clients of an address and to the names it covers, each further one to the names it covers; nodes keep the certificate they pinned"
	}
	return Check{ID: "self_signed", Status: status, Detail: detail}, true
}

func acmeCheck(in Inputs) Check {
	if in.Domain == "" {
		return Check{ID: "acme", Status: OK, Detail: "no domain configured (self-signed or certificate files)"}
	}
	if in.CertificateKind != "acme" {
		return Check{ID: "acme", Status: Failed, Detail: "no ACME certificate for " + in.Domain + " yet"}
	}
	return Check{ID: "acme", Status: OK, Detail: "certificate for " + in.Domain}
}

func smtp(ctx context.Context, in Inputs) Check {
	if in.Mail == nil {
		return Check{ID: "smtp", Status: Unknown, Detail: "the mail status cannot be read"}
	}
	st, configured, err := in.Mail(ctx)
	if err != nil {
		return Check{ID: "smtp", Status: Unknown, Detail: "the mail status cannot be read"}
	}
	if !configured {
		return Check{ID: "smtp", Status: Warning, Detail: "no SMTP server configured: no mail is sent"}
	}
	if st.Failures == 0 {
		return Check{ID: "smtp", Status: OK, Detail: "delivery works"}
	}
	detail := fmt.Sprintf("%d failed sessions", st.Failures)
	if st.Stage != "" {
		detail += ", stage " + st.Stage
	}
	if st.Code != 0 {
		detail += fmt.Sprintf(", reply %d", st.Code)
	}
	if st.Detail != "" {
		detail += ": " + st.Detail
	}
	if st.PausedUntil != nil && in.Now().Before(*st.PausedUntil) {
		detail += ", paused until " + st.PausedUntil.UTC().Format(time.RFC3339)
	}
	return Check{ID: "smtp", Status: Warning, Detail: detail}
}

func readSmall(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscallNoFollow, 0) //nolint:gosec // fixed SPEC-0012 state paths, never followed through a symlink
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("too large")
	}
	return data, nil
}

// updateState reads the helper's public state copy (SPEC-0012 D29, D50;
// updates.ParsePublicState). A rollback_failed at step check is held for an
// operator decision; at step rollback it is a failed rollback (TASK-0347).
func updateState(in Inputs) Check {
	data, err := readSmall(filepath.Join(in.UpdatePublicDir, updates.StateFile), updates.MaxStateBytes)
	if errors.Is(err, os.ErrNotExist) {
		return Check{ID: "update", Status: OK, Detail: "no update has run"}
	}
	if err != nil {
		return Check{ID: "update", Status: Unknown, Detail: "the update state cannot be read"}
	}
	st, err := updates.ParsePublicState(data)
	if err != nil {
		return Check{ID: "update", Status: Unknown, Detail: "the update state is malformed"}
	}
	r := st.Run
	if r == nil {
		return Check{ID: "update", Status: OK, Detail: "no update has run"}
	}
	run := fmt.Sprintf("update %s from %s to %s", terminalSafe(r.RunID), terminalSafe(r.FromVersion), terminalSafe(r.ToVersion))
	failure := ""
	if r.FailedStep != "" {
		failure += " at " + terminalSafe(r.FailedStep)
	}
	if r.ErrorCode != "" {
		failure += " (" + terminalSafe(r.ErrorCode) + ")"
	}
	switch r.State {
	case updates.StateRollbackFailed:
		if r.Step == "check" {
			if r.Resolved {
				return Check{ID: "update", Status: Warning, Detail: run + ": update held, marked resolved by the operator"}
			}
			return Check{ID: "update", Status: Failed, Detail: run + ": update held after the health check: the panel stays in maintenance until you decide" +
				"; no rollback was attempted to preserve data written since maintenance ended. After repairing it run `sudo halvo update resolve`, or run `sudo halvo update rollback --restore-database` to restore the pre-update dump and discard changes made since the update"}
		}
		if r.Resolved {
			return Check{ID: "update", Status: Warning, Detail: run + ": rollback failed" + failure + ", marked resolved by the operator"}
		}
		return Check{ID: "update", Status: Failed, Detail: run + ": rollback failed" + failure +
			"; the panel may run a mixed state. Run `sudo halvo update rollback`, or after repairing it by hand `sudo halvo update resolve`"}
	case updates.StateFailed, updates.StateRolledBack:
		return Check{ID: "update", Status: Warning, Detail: run + ": " + r.State + failure + "; the previous version is running"}
	case updates.StateRunning:
		return Check{ID: "update", Status: OK, Detail: run + ": running (" + terminalSafe(r.Step) + ")"}
	}
	return Check{ID: "update", Status: OK, Detail: run + ": " + r.State}
}

func maintenance(in Inputs) Check {
	_, err := os.Lstat(filepath.Join(in.UpdatePublicDir, "maintenance"))
	switch {
	case err == nil:
		return Check{ID: "maintenance", Status: Warning, Detail: "maintenance mode is on (an update is running)"}
	case errors.Is(err, os.ErrNotExist):
		return Check{ID: "maintenance", Status: OK, Detail: "off"}
	}
	return Check{ID: "maintenance", Status: Unknown, Detail: "the maintenance marker cannot be read"}
}

func releaseKeys(in Inputs) Check {
	var ids []string
	for _, id := range in.Keys() {
		if id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return Check{ID: "release_keys", Status: Warning, Detail: "no built-in release key: updates are unavailable (release_keys_missing)"}
	}
	return Check{ID: "release_keys", Status: OK, Detail: "keys " + strings.Join(ids, ", ")}
}

func channelIndex(in Inputs) Check {
	data, err := readSmall(in.IndexStateFile, 64<<10)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		if panel, perr := readSmall(in.PanelIndexStateFile, 64<<10); perr == nil {
			data, err = panel, nil
		}
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return Check{ID: "channel_index", Status: OK, Detail: "no channel index accepted yet"}
	case errors.Is(err, os.ErrPermission):
		return Check{ID: "channel_index", Status: Unknown, Detail: "run halvo doctor as root to read the index state"}
	case err != nil:
		return Check{ID: "channel_index", Status: Unknown, Detail: "the index state cannot be read"}
	}
	var st release.IndexState
	if json.Unmarshal(data, &st) != nil {
		return Check{ID: "channel_index", Status: Unknown, Detail: "the index state is malformed"}
	}
	names := make([]string, 0, len(st.Channels))
	for name := range st.Channels {
		names = append(names, name)
	}
	slices.Sort(names)
	status, parts := OK, []string{}
	for _, name := range names {
		issued := st.Channels[name].IssuedAt
		age := in.Now().Sub(issued)
		parts = append(parts, fmt.Sprintf("%s issued %s", name, issued.UTC().Format(time.DateOnly)))
		if age > IndexStaleAfter {
			status = Warning
		}
	}
	if len(parts) == 0 {
		return Check{ID: "channel_index", Status: OK, Detail: "no channel index accepted yet"}
	}
	detail := strings.Join(parts, "; ")
	if status == Warning {
		detail += " (update information outdated)"
	}
	return Check{ID: "channel_index", Status: status, Detail: detail}
}

// nodes reports every node's last `halvod doctor` result from Node.checks
// (D45(1)), including the container-runtime warning (D-SYS-17, S-14).
func nodes(ctx context.Context, in Inputs) []Check {
	if in.Pool == nil {
		return nil
	}
	rows, err := in.Pool.Query(ctx, `SELECT name, checks, runtime_advisories, advisory_list FROM infra.nodes ORDER BY name, id`)
	if err != nil {
		return []Check{{ID: "nodes", Status: Unknown, Detail: "the nodes cannot be read"}}
	}
	defer rows.Close()
	var out []Check
	for rows.Next() {
		var name string
		var raw, advisories []byte
		var list *string
		if err := rows.Scan(&name, &raw, &advisories, &list); err != nil {
			return append(out, Check{ID: "nodes", Status: Unknown, Detail: "the nodes cannot be read"})
		}
		var checks []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		if len(raw) == 0 || json.Unmarshal(raw, &checks) != nil {
			out = append(out, Check{ID: "doctor", Node: name, Status: Unknown, Detail: "no halvod doctor result reported yet"})
			continue
		}
		for _, c := range checks {
			detail := "halvod doctor: " + terminalSafe(c.Status)
			if c.ID == "runtime_advisories" {
				detail += runtimeAdvisoryDetail(advisories, list)
			}
			out = append(out, Check{ID: terminalSafe(c.ID), Node: terminalSafe(name), Status: nodeStatus(c.Status), Detail: detail})
		}
	}
	return out
}

// runtimeAdvisoryDetail names the matched advisories with the affected
// component, installed and fixed version, or the list state
// (SPEC-0012 D23, D54; S-14). Every value is bounded and terminal-safe.
func runtimeAdvisoryDetail(raw []byte, list *string) string {
	var matches []struct {
		ID       string `json:"id"`
		Severity string `json:"severity"`
		Matches  []struct {
			Component, Installed, Fixed string
		} `json:"matches"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &matches) != nil {
		return ""
	}
	parts := make([]string, 0, len(matches)+1)
	for _, m := range matches {
		p := terminalSafe(m.ID) + " (" + terminalSafe(m.Severity)
		for _, c := range m.Matches {
			p += ", " + terminalSafe(c.Component) + " " + terminalSafe(c.Installed) + " < " + terminalSafe(c.Fixed)
		}
		parts = append(parts, p+")")
	}
	if list != nil && *list != "verified" {
		parts = append(parts, "advisory list "+terminalSafe(*list))
	}
	if len(parts) == 0 {
		return ""
	}
	if len(matches) == 0 {
		return "; " + strings.Join(parts, "; ") + " (warn only)"
	}
	return "; " + strings.Join(parts, "; ") + "; update the host packages (warn only)"
}

// terminalSafe bounds node-reported text to 64 runes without control or
// format characters, so a compromised node cannot inject terminal escapes
// into root's terminal (N2).
func terminalSafe(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n == 64 {
			break
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			r = '?'
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

func nodeStatus(s string) string {
	switch s {
	case "ok", "passed":
		return OK
	case "warning", "warn":
		return Warning
	case "failed", "error":
		return Failed
	}
	return Unknown
}
