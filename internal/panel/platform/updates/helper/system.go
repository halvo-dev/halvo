package helper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/shared/secret"
)

// Command is one external program the helper runs (S-12: every value is a
// separate argument, never a shell; root-config names only).
type Command struct {
	// User runs the command as this account through setpriv (pg_dump and
	// pg_restore as postgres, migrate as halvo, D29); empty runs as root.
	User string
	Path string
	Args []string
	// Env is the complete environment (nothing is inherited).
	Env []string
	// Stdin and Stdout, if set, are files the helper opened (the dump).
	Stdin  *os.File
	Stdout *os.File
}

// Runner runs commands; Output is the redacted, bounded combined output
// (stderr only when Stdout is set).
type Runner interface {
	Run(ctx context.Context, c Command) (output string, err error)
}

// maxOutput bounds a command's captured output (D12: ≤ 64 KiB).
const maxOutput = 64 << 10

// ExecRunner runs commands on the host; user switching goes through
// setpriv (util-linux), so the helper itself never changes its own
// credentials.
type ExecRunner struct {
	Users func(name string) (uid, gid int, err error)
}

// Run implements Runner.
func (r ExecRunner) Run(ctx context.Context, c Command) (string, error) {
	path, args := c.Path, c.Args
	if c.User != "" {
		lookup := r.Users
		if lookup == nil {
			lookup = LookupUser
		}
		uid, gid, err := lookup(c.User)
		if err != nil {
			return "", err
		}
		args = append([]string{"--reuid=" + strconv.Itoa(uid), "--regid=" + strconv.Itoa(gid), "--init-groups", "--", path}, args...)
		path = "/usr/bin/setpriv"
	}
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // fixed programs, values as separate arguments (S-12)
	cmd.Env = append([]string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}, c.Env...)
	cmd.Dir = "/"
	cmd.WaitDelay = 10 * time.Second
	var out limitedBuffer
	if c.Stdin != nil {
		cmd.Stdin = c.Stdin
	}
	if c.Stdout != nil {
		cmd.Stdout = c.Stdout
	} else {
		cmd.Stdout = &out
	}
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

// limitedBuffer keeps the first maxOutput bytes.
type limitedBuffer struct{ b bytes.Buffer }

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := maxOutput - l.b.Len(); room > 0 {
		if len(p) > room {
			l.b.Write(p[:room])
		} else {
			l.b.Write(p)
		}
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string { return l.b.String() }

// LookupUser returns the uid and gid of a local account.
func LookupUser(name string) (int, int, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, 0, err
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return 0, 0, err
	}
	return uid, gid, nil
}

// Facts are what the helper reads from the database with the owner login.
type Facts struct {
	Size        int64
	ServerMajor int
	// Version is the highest applied goose migration.
	Version int64
}

// Database reads Facts (the owner connection, D43).
type Database func(ctx context.Context, ownerURL secret.Secret, name string) (Facts, error)

// PGFacts connects with the owner URL and reads the facts.
func PGFacts(ctx context.Context, ownerURL secret.Secret, name string) (Facts, error) {
	if ownerURL.IsZero() {
		return Facts{}, errors.New("helper: no owner database URL")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, ownerURL.Reveal())
	if err != nil {
		return Facts{}, errors.New("helper: cannot connect with the owner login")
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var f Facts
	var num int
	if err := conn.QueryRow(ctx, `SELECT pg_database_size($1), current_setting('server_version_num')::int,
		coalesce((SELECT max(version_id) FROM platform_goose_version WHERE is_applied), 0)`, name).Scan(&f.Size, &num, &f.Version); err != nil {
		return Facts{}, fmt.Errorf("helper: database facts: %w", err)
	}
	f.ServerMajor = num / 10000
	return f, nil
}
