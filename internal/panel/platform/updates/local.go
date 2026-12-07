package updates

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/shared/logredact"
)

// Maintenance reports whether the helper's maintenance marker exists
// (D13, D39). The panel only reads PublicDir; any entry at the marker's name
// counts (a marker the panel cannot inspect keeps maintenance on, fail
// closed), only a missing name or a missing directory is off.
func (s *Service) Maintenance() bool {
	_, err := os.Lstat(s.Paths.PublicDir + "/" + MaintenanceFile)
	if err == nil {
		return true
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	s.Logger.Warn("Maintenance marker unreadable; maintenance stays on", "error", err.Error())
	return true
}

// readPublicState reads the helper's public state.json (a regular file of
// at most MaxStateBytes, never through a symlink).
func (s *Service) readPublicState() (PublicState, error) {
	root, err := os.OpenRoot(s.Paths.PublicDir)
	if err != nil {
		return PublicState{}, err
	}
	defer func() { _ = root.Close() }()
	fi, err := root.Lstat(StateFile)
	if err != nil {
		return PublicState{}, err
	}
	if !fi.Mode().IsRegular() {
		return PublicState{}, errors.New("updates: public state is not a regular file")
	}
	f, err := root.Open(StateFile)
	if err != nil {
		return PublicState{}, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, MaxStateBytes+1))
	if err != nil {
		return PublicState{}, err
	}
	return ParsePublicState(data)
}

// detailRedactor scrubs helper output once more before it is stored (S-13;
// the helper already redacts).
var detailRedactor = logredact.New()

// ImportState imports the helper's public state into updates.runs (D12):
// at start, because the database may have been restored, and on every read
// of the overview or a run, because the helper finishes after the panel
// restarted. A finished run's request.json is removed (the panel owns the
// request directory, D39). Errors are logged: the import never fails a read.
func (s *Service) ImportState(ctx context.Context) {
	st, err := s.readPublicState()
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.Logger.WarnContext(ctx, "Update state not imported", "error", err.Error())
		}
		s.expireRequests(ctx, "")
		return
	}
	journaled := ""
	if st.Run != nil {
		journaled = st.Run.RunID
	}
	s.expireRequests(ctx, journaled)
	if st.Run == nil {
		return
	}
	if err := s.importRun(ctx, s.Pool, *st.Run); err != nil {
		s.Logger.WarnContext(ctx, "Update state not imported", "error", err.Error())
		return
	}
	if Finished(st.Run.State) {
		s.removeRequest(st.Run.RunID)
	}
}

func (s *Service) importRun(ctx context.Context, q db.DBTX, r StateRun) error {
	now := s.Clock.Now().UTC().Truncate(time.Microsecond)
	opt := func(v string) *string {
		if v == "" {
			return nil
		}
		return &v
	}
	var detail *string
	if r.Detail != "" {
		d := truncateUTF8(detailRedactor.String(r.Detail), MaxDetailBytes)
		detail = &d
	}
	var finished *time.Time
	if r.FinishedAt != nil {
		t := r.FinishedAt.UTC().Truncate(time.Microsecond)
		finished = &t
	}
	started := r.StartedAt.UTC().Truncate(time.Microsecond)
	if started.IsZero() {
		started = now
	}
	// A run the database does not know (restored from an older dump) is
	// inserted; a finished run is never reopened.
	_, err := q.Exec(ctx, `INSERT INTO updates.runs (id, target, from_version, to_version, channel, state, step, failed_step, error_code, detail,
		created_at, updated_at, finished_at)
		VALUES ($1, 'panel', $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (id) DO UPDATE SET state = EXCLUDED.state, step = EXCLUDED.step, failed_step = EXCLUDED.failed_step,
			error_code = EXCLUDED.error_code, detail = EXCLUDED.detail, updated_at = EXCLUDED.updated_at, finished_at = EXCLUDED.finished_at,
			from_version = coalesce(updates.runs.from_version, EXCLUDED.from_version)
		WHERE updates.runs.target = 'panel' AND updates.runs.finished_at IS NULL`,
		r.RunID, opt(truncateUTF8(r.FromVersion, 64)), r.ToVersion, r.Channel, r.State, opt(r.Step), opt(r.FailedStep), opt(r.ErrorCode), detail,
		started, now, finished)
	if db.IsUniqueViolation(err) {
		// Another open panel run (a request the helper never picked up):
		// the helper's journal is the truth, so that run failed.
		code := "update_in_progress"
		if _, err := q.Exec(ctx, `UPDATE updates.runs SET state = 'failed', error_code = $2, updated_at = $1, finished_at = $1
			WHERE target = 'panel' AND state IN ('requested', 'running') AND id <> $3`, now, code, r.RunID); err != nil {
			return err
		}
		return s.importRun(ctx, q, r)
	}
	return err
}

func truncateUTF8(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	for len(s) > n {
		s = s[:n]
		s = strings.ToValidUTF8(s, "")
	}
	return s
}

var pgDumpVersion = regexp.MustCompile(`\(PostgreSQL\) ([0-9]+)`)

// pgDumpMajor runs `pg_dump --version` (the helper runs the same binary as
// postgres).
func pgDumpMajor(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "pg_dump", "--version").Output()
	if err != nil {
		return 0, err
	}
	return ParsePgDumpMajor(string(out))
}

// ParsePgDumpMajor reads the major version of `pg_dump --version` output.
func ParsePgDumpMajor(out string) (int, error) {
	m := pgDumpVersion.FindStringSubmatch(out)
	if m == nil {
		return 0, errors.New("updates: unexpected pg_dump --version output")
	}
	return strconv.Atoi(m[1])
}

// osCodename reads VERSION_CODENAME of an os-release file ("" if absent).
func osCodename(path string) string {
	f, err := os.Open(path) //nolint:gosec // fixed system path
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(io.LimitReader(f, 64<<10))
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "VERSION_CODENAME="); ok {
			return strings.Trim(v, `"'`)
		}
	}
	return ""
}

// RequestTimeout is how long a panel run may stay requested without the
// helper journaling it (review F3).
const RequestTimeout = 10 * time.Minute

// expireRequests fails every panel run still requested after
// RequestTimeout that the helper has not journaled (journaled is the run of
// its public state), with command_expired and the reason, and removes its
// request, so a refused or never started helper never blocks later updates
// (review F3).
func (s *Service) expireRequests(ctx context.Context, journaled string) {
	now := s.Clock.Now().UTC().Truncate(time.Microsecond)
	rows, err := s.Pool.Query(ctx, `UPDATE updates.runs SET state = 'failed', error_code = 'command_expired', detail = $3,
		updated_at = $1, finished_at = $1
		WHERE target = 'panel' AND state = 'requested' AND created_at < $2 AND id <> $4 RETURNING id`,
		now, now.Add(-RequestTimeout), requestExpiredDetail, journaled)
	if err != nil {
		s.Logger.WarnContext(ctx, "Update requests not expired", "error", err.Error())
		return
	}
	var expired []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			expired = append(expired, id)
		}
	}
	rows.Close()
	for _, id := range expired {
		s.removeRequest(id)
	}
}

const requestExpiredDetail = "The root update helper did not pick up the request within 10 minutes. Check halvo-update.service " +
	"(journalctl -u halvo-update.service), /etc/halvo/update.env and an unresolved rollback_failed run, then start the update again."
