// Package databases manages MySQL/MariaDB hosts and versioned credentials.
package databases

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Fingerprint fixes the engine's grant semantics for a saga attempt.
type Fingerprint struct {
	Engine      string `json:"engine"`
	Version     string `json:"version"`
	GrantEscape string `json:"grant_escape"`
}

func unreachable() error {
	return problem.New(apierrors.DatabaseHostUnreachable, "The database host could not be reached or authenticated.")
}
func unsupported() error {
	return problem.New(apierrors.DatabaseHostUnsupported, "The database engine, version or grant configuration is unsupported.")
}

var versionPattern = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(?:[-+.]|$)`)

// Probe detects the engine before probing engine-specific capabilities. Driver
// errors are deliberately replaced: remote errors may contain credentials/SQL.
func Probe(ctx context.Context, conn *sql.DB) (Fingerprint, error) {
	session, err := conn.Conn(ctx)
	if err != nil {
		return Fingerprint{}, unreachable()
	}
	defer func() { _ = session.Close() }()
	return probeSession(ctx, session)
}

func probeSession(ctx context.Context, session *sql.Conn) (Fingerprint, error) {
	return probeSessionMode(ctx, session, false)
}

func probeSessionMode(ctx context.Context, session *sql.Conn, cleanup bool) (Fingerprint, error) {
	var version, comment string
	if err := session.QueryRowContext(ctx, "SELECT VERSION(), @@version_comment").Scan(&version, &comment); err != nil {
		return Fingerprint{}, unreachable()
	}
	f := Fingerprint{Engine: "mysql", Version: version, GrantEscape: "escaped"}
	if strings.Contains(strings.ToLower(version+" "+comment), "mariadb") {
		f.Engine = "mariadb"
	}
	numeric := version
	if f.Engine == "mariadb" {
		numeric = strings.TrimPrefix(numeric, "5.5.5-")
	}
	m := versionPattern.FindStringSubmatch(numeric)
	if len(version) > 64 || m == nil {
		return Fingerprint{}, unsupported()
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	patch, _ := strconv.Atoi(m[3])
	if !cleanup && (f.Engine == "mysql" && (major < 8 || major == 8 && minor == 0 && patch < 11) || f.Engine == "mariadb" && (major < 10 || major == 10 && minor < 6)) {
		return Fingerprint{}, unsupported()
	}
	if f.Engine == "mysql" && !cleanup {
		rows, err := session.QueryContext(ctx, `SHOW GLOBAL VARIABLES LIKE 'partial\_revokes'`)
		if err != nil {
			return Fingerprint{}, unreachable()
		}
		defer func() { _ = rows.Close() }()
		count := 0
		for rows.Next() {
			var name, value string
			if rows.Scan(&name, &value) != nil {
				return Fingerprint{}, unreachable()
			}
			count++
			if name != "partial_revokes" || count > 1 {
				return Fingerprint{}, unsupported()
			}
			switch strings.ToUpper(value) {
			case "ON":
				f.GrantEscape = "literal"
			case "OFF":
			default:
				return Fingerprint{}, unsupported()
			}
		}
		if rows.Err() != nil {
			return Fingerprint{}, unreachable()
		}
		legacy := major == 8 && minor == 0 && patch >= 11 && patch <= 15
		if count == 0 && !legacy {
			return Fingerprint{}, unsupported()
		}
	}
	rows, err := session.QueryContext(ctx, "SHOW GRANTS")
	if err != nil {
		return Fingerprint{}, unreachable()
	}
	defer func() { _ = rows.Close() }()
	admin, process, kill := false, false, false
	for rows.Next() {
		var grant string
		if rows.Scan(&grant) != nil {
			return Fingerprint{}, unreachable()
		}
		g := strings.ToUpper(grant)
		if globalAdminGrant(g) {
			admin = true
		}
		p, k := sessionControlGrant(g)
		process = process || p
		kill = kill || k
	}
	if rows.Err() != nil || !admin {
		return Fingerprint{}, unreachable()
	}
	// D76: rotate and delete must see and end the tenant's sessions. A host
	// whose admin account lacks that privilege is unsupported, not unreachable.
	if !process || !kill {
		return Fingerprint{}, unsupported()
	}
	return f, nil
}

// sessionControlGrant reports PROCESS (see every PROCESSLIST row) and the
// privilege to kill other accounts' sessions: CONNECTION_ADMIN on MySQL,
// CONNECTION ADMIN on MariaDB (>= 10.5.2), or SUPER on either (D76).
func sessionControlGrant(g string) (bool, bool) {
	privileges, _, global := strings.Cut(g, " ON *.* TO ")
	if !global || !strings.HasPrefix(privileges, "GRANT ") {
		return false, false
	}
	privileges = strings.TrimPrefix(privileges, "GRANT ")
	if privileges == "ALL PRIVILEGES" {
		return true, true
	}
	var process, kill bool
	for _, p := range strings.Split(privileges, ",") {
		switch strings.TrimSpace(p) {
		case "PROCESS":
			process = true
		case "SUPER", "CONNECTION_ADMIN", "CONNECTION ADMIN":
			kill = true
		}
	}
	return process, kill
}

func globalAdminGrant(g string) bool {
	privileges, _, global := strings.Cut(g, " ON *.* TO ")
	if !global || !strings.HasPrefix(privileges, "GRANT ") || !strings.HasSuffix(g, " WITH GRANT OPTION") {
		return false
	}
	privileges = strings.TrimPrefix(privileges, "GRANT ")
	if privileges == "ALL PRIVILEGES" {
		return true
	}
	set := map[string]bool{}
	for _, p := range strings.Split(privileges, ",") {
		set[strings.TrimSpace(p)] = true
	}
	// SHOW GRANTS on MySQL 8 expands ALL PRIVILEGES to this global
	// privilege list. Require CREATE USER and every schema-level privilege.
	for _, p := range []string{"CREATE USER", "ALTER", "ALTER ROUTINE", "CREATE", "CREATE ROUTINE", "CREATE TEMPORARY TABLES", "CREATE VIEW", "DELETE", "DROP", "EVENT", "EXECUTE", "INDEX", "INSERT", "LOCK TABLES", "REFERENCES", "SELECT", "SHOW VIEW", "TRIGGER", "UPDATE"} {
		if !set[p] {
			return false
		}
	}
	return true
}

// CheckFingerprint fences changes to engine, numeric major.minor and grants.
// Patch/package suffixes do not change the D74 compatibility key.
func CheckFingerprint(expected, actual Fingerprint) error {
	if expected.Engine != actual.Engine || expected.GrantEscape != actual.GrantEscape || majorMinor(expected.Version) == "" || majorMinor(expected.Version) != majorMinor(actual.Version) {
		return problem.New(apierrors.DatabaseHostChanged, "The database host configuration changed.")
	}
	return nil
}

var fenceVersionPattern = regexp.MustCompile(`^(\d+)\.(\d+)(?:\.|$)`)

func majorMinor(version string) string {
	m := fenceVersionPattern.FindStringSubmatch(strings.TrimPrefix(version, "5.5.5-"))
	if m == nil {
		return ""
	}
	major, e1 := strconv.Atoi(m[1])
	minor, e2 := strconv.Atoi(m[2])
	if e1 != nil || e2 != nil {
		return ""
	}
	return fmt.Sprintf("%d.%d", major, minor)
}

// GrantSchema quotes a validated schema for the detected GRANT semantics.
// This is for schema-level GRANT only; CREATE/DROP identifiers stay literal.
func (f Fingerprint) GrantSchema(schema string) (string, error) {
	if len(schema) == 0 || len(schema) > 64 {
		return "", fmt.Errorf("databases: invalid schema")
	}
	for _, c := range schema {
		if c != '_' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return "", fmt.Errorf("databases: invalid schema")
		}
	}
	if f.GrantEscape == "escaped" {
		schema = strings.ReplaceAll(schema, "_", `\_`)
	} else if f.GrantEscape != "literal" || f.Engine != "mysql" {
		return "", fmt.Errorf("databases: invalid grant semantics")
	}
	if len(schema) > 64 {
		return "", invalid("/name")
	}
	return "`" + schema + "`", nil
}
