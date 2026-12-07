package updates

import (
	"errors"
	"net/url"
	"sort"
	"strings"

	"github.com/halvo/halvo/internal/shared/secret"
)

// libpqParams are the DSN parameters handed to libpq clients (pg_dump,
// pg_restore, psql) as environment variables; the connection string itself
// never reaches argv (S-12, S-13).
var libpqParams = map[string]string{
	"sslmode": "PGSSLMODE", "sslrootcert": "PGSSLROOTCERT", "sslcert": "PGSSLCERT", "sslkey": "PGSSLKEY",
	"sslcrl": "PGSSLCRL", "sslsni": "PGSSLSNI", "target_session_attrs": "PGTARGETSESSIONATTRS",
	"channel_binding": "PGCHANNELBINDING", "connect_timeout": "PGCONNECT_TIMEOUT",
}

// PGConn is a connection for libpq clients: Env holds every non-secret
// parameter (hosts and ports of every host, user, database, TLS files and
// modes); Password is kept apart so the caller hands it over through a
// password file or, for a process of the same account, PGPASSWORD.
type PGConn struct {
	Env      []string
	User     string
	Database string
	Password secret.Secret
}

// ParsePGConn splits a PostgreSQL URL (also with several hosts) or a
// keyword/value DSN without opening anything (review F11): libpq reads the
// TLS files itself.
func ParsePGConn(dsn secret.Secret) (PGConn, error) {
	params, err := dsnParams(dsn.Reveal())
	if err != nil {
		return PGConn{}, err
	}
	out := PGConn{User: params["user"], Database: params["dbname"], Password: secret.New(params["password"])}
	if out.User == "" || params["host"] == "" {
		return PGConn{}, errors.New("updates: the database URL names no user or host")
	}
	if out.Database == "" {
		out.Database = out.User
	}
	out.Env = []string{"PGHOST=" + params["host"], "PGUSER=" + out.User, "PGDATABASE=" + out.Database}
	if p := params["port"]; p != "" {
		out.Env = append(out.Env, "PGPORT="+p)
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if env, ok := libpqParams[k]; ok && params[k] != "" {
			out.Env = append(out.Env, env+"="+params[k])
		}
	}
	return out, nil
}

// dsnParams returns the parameters of a URL or keyword/value DSN (the URL's
// user, password, hosts with ports and database become user, password,
// host, port and dbname).
func dsnParams(dsn string) (map[string]string, error) {
	out := map[string]string{}
	if rest, ok := cutScheme(dsn); ok {
		return urlParams(rest)
	}
	s := strings.TrimSpace(dsn)
	for s != "" {
		k, rest, ok := strings.Cut(s, "=")
		if !ok {
			return nil, errors.New("updates: invalid database DSN")
		}
		k = strings.TrimSpace(k)
		rest = strings.TrimLeft(rest, " ")
		var v strings.Builder
		if strings.HasPrefix(rest, "'") {
			rest = rest[1:]
			closed := false
			for i := 0; i < len(rest); i++ {
				switch {
				case rest[i] == '\\' && i+1 < len(rest):
					i++
					v.WriteByte(rest[i])
				case rest[i] == '\'':
					rest, closed = rest[i+1:], true
				default:
					v.WriteByte(rest[i])
				}
				if closed {
					break
				}
			}
			if !closed {
				return nil, errors.New("updates: invalid database DSN")
			}
		} else {
			end := strings.IndexAny(rest, " \t")
			if end < 0 {
				end = len(rest)
			}
			v.WriteString(rest[:end])
			rest = rest[end:]
		}
		out[k] = v.String()
		s = strings.TrimSpace(rest)
	}
	return out, nil
}

// PassFile is a .pgpass line for user with password, escaped as libpq
// reads it (any host, port and database).
func PassFile(user string, password secret.Secret) []byte {
	esc := strings.NewReplacer(`\`, `\\`, `:`, `\:`)
	return []byte("*:*:*:" + esc.Replace(user) + ":" + esc.Replace(password.Reveal()) + "\n")
}

func cutScheme(dsn string) (string, bool) {
	for _, p := range []string{"postgres://", "postgresql://"} {
		if rest, ok := strings.CutPrefix(dsn, p); ok {
			return rest, true
		}
	}
	return "", false
}

// urlParams parses the part of a PostgreSQL URL after the scheme; libpq
// allows several host:port pairs, which net/url refuses.
func urlParams(rest string) (map[string]string, error) {
	bad := errors.New("updates: invalid database URL")
	out := map[string]string{}
	authority, path, _ := strings.Cut(rest, "/")
	db, query, _ := strings.Cut(path, "?")
	if q, ok := strings.CutPrefix(authority, "?"); ok && path == "" {
		authority, query = "", q
	}
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		u, p, _ := strings.Cut(authority[:i], ":")
		authority = authority[i+1:]
		var err error
		if out["user"], err = url.PathUnescape(u); err != nil {
			return nil, bad
		}
		if out["password"], err = url.PathUnescape(p); err != nil {
			return nil, bad
		}
	}
	var hosts, ports []string
	anyPort := false
	for _, hp := range strings.Split(authority, ",") {
		h, port := hp, ""
		if i := strings.LastIndex(hp, ":"); i >= 0 && !strings.HasSuffix(hp, "]") {
			h, port = hp[:i], hp[i+1:]
			anyPort = true
		}
		if port == "" {
			port = "5432"
		}
		hosts, ports = append(hosts, strings.Trim(h, "[]")), append(ports, port)
	}
	out["host"] = strings.Join(hosts, ",")
	if anyPort {
		out["port"] = strings.Join(ports, ",")
	}
	var err error
	if out["dbname"], err = url.PathUnescape(db); err != nil {
		return nil, bad
	}
	q, err := url.ParseQuery(query)
	if err != nil {
		return nil, bad
	}
	for k, v := range q {
		if len(v) > 0 {
			out[k] = v[len(v)-1]
		}
	}
	return out, nil
}
