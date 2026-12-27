package install

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/halvo/halvo/internal/shared/ids"
)

// Install log limits (§ Limits, D13, D39).
const (
	MaxLogBytes  = 8 << 20
	MaxTailBytes = 8 << 10
	MaxTailLines = 200
)

// Marker lines of the install log.
const (
	TruncatedMarker = "[halvo] install log truncated at 8 MiB"
	GapMarker       = "[halvo] output lost while the daemon was down"
	ScratchMarker   = "[halvo] installer scratch limit exceeded"
)

// Header names the attempt and the variables, never their values (D13).
type Header struct {
	ServerID, CommandID, Image string
	Variables, Hidden          []string
}

// LogPath is the install log of one attempt, outside the volume.
func LogPath(dir, serverID, commandID string) (string, error) {
	if !ids.Valid(ids.Server, serverID) || !ids.Valid(ids.Command, commandID) {
		return "", errors.New("install: invalid log name")
	}
	return filepath.Join(dir, serverID+"-"+commandID+".log"), nil
}

// Log is an install log file (0600) fed through the redactor.
type Log struct {
	f         *os.File
	size      int64
	truncated bool
	lines     *Lines
	// OnLine receives every line written after the header, with the log's
	// size after it (SPEC-0014 D60: the live install stream). Nil drops it.
	OnLine func(line string, end int64)
}

// OpenLog creates the attempt's log with its header, or reopens it for
// appending on resume. The directory is created 0700. A symlink with the log's
// name is refused: root would write to what it leads to.
func OpenLog(dir string, h Header, r *Redactor) (*Log, error) {
	path, err := LogPath(dir, h.ServerID, h.CommandID)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND|unix.O_NOFOLLOW, 0600) //nolint:gosec // daemon path: --install-log-dir and validated IDs
	if err != nil {
		return nil, err
	}
	if err = f.Chmod(0600); err != nil {
		_ = f.Close()
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	l := &Log{f: f, size: info.Size()}
	l.truncated = l.size >= MaxLogBytes-int64(len(TruncatedMarker))-1
	l.lines = r.NewLines(l.installerLine)
	if l.size == 0 {
		header := fmt.Sprintf("[halvo] install attempt %s for %s\n[halvo] installer image %s\n[halvo] variables: %s\n[halvo] hidden variables: %s\n",
			h.CommandID, h.ServerID, h.Image, strings.Join(h.Variables, ", "), strings.Join(h.Hidden, ", "))
		if err = l.raw(header); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	return l, nil
}

func (l *Log) raw(s string) error {
	n, err := l.f.WriteString(s)
	l.size += int64(n)
	return err
}

// line appends one redacted line, or the truncation marker once at 8 MiB.
func (l *Log) line(s string) error {
	if l.truncated {
		return nil
	}
	if l.size+int64(len(s))+1 > MaxLogBytes-int64(len(TruncatedMarker))-1 {
		l.truncated = true
		s = TruncatedMarker
	}
	err := l.raw(s + "\n")
	if err == nil && l.OnLine != nil {
		l.OnLine(s, l.size)
	}
	return err
}

// installerLine appends one installer line. A line that starts like the
// daemon's own lines ("[halvo]") gets a leading space, so installer output
// can never forge a header, a gap, the truncation or a finish marker
// (review N1: the install stream reads the state from the last line).
func (l *Log) installerLine(s string) error {
	if strings.HasPrefix(s, "[halvo]") {
		s = " " + s
	}
	return l.line(s)
}

// Write feeds raw installer output.
func (l *Log) Write(p []byte) (int, error) { return l.lines.Write(p) }

// Gap records that Docker rotated output away while the daemon was down.
func (l *Log) Gap() error {
	if err := l.lines.Close(); err != nil {
		return err
	}
	return l.line(GapMarker)
}

// ScratchExceeded records that the installer was killed because of what it
// wrote outside the volume (SPEC-0002 D69). The line is written to a log that
// is full, too: it is the only one that says why the install failed.
func (l *Log) ScratchExceeded() error {
	if err := l.lines.Close(); err != nil {
		return err
	}
	err := l.raw(ScratchMarker + "\n")
	if err == nil && l.OnLine != nil {
		l.OnLine(ScratchMarker, l.size)
	}
	return err
}

// Close flushes the last partial line, syncs and closes the file.
func (l *Log) Close() error {
	err := l.lines.Close()
	return errors.Join(err, l.f.Sync(), l.f.Close())
}

// Tail returns the last lines of a log, ≤ MaxTailLines and ≤ MaxTailBytes in
// total, and whether earlier content was left out.
func Tail(path string) ([]string, bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0) //nolint:gosec // daemon path from LogPath
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	start := max(info.Size()-2*MaxTailBytes, 0)
	if _, err = f.Seek(start, io.SeekStart); err != nil {
		return nil, false, err
	}
	b, err := io.ReadAll(io.LimitReader(f, 2*MaxTailBytes))
	if err != nil {
		return nil, false, err
	}
	b = bytes.TrimSuffix(b, []byte("\n"))
	all := strings.Split(string(b), "\n")
	truncated := start > 0
	if start > 0 && len(all) > 0 {
		all = all[1:] // the first line may be partial
	}
	var tail []string
	total := 0
	for i := len(all) - 1; i >= 0; i-- {
		line := strings.ToValidUTF8(all[i], "�")
		if len(tail) == MaxTailLines || total+len(line) > MaxTailBytes {
			truncated = true
			break
		}
		total += len(line)
		tail = append(tail, line)
	}
	for i, j := 0, len(tail)-1; i < j; i, j = i+1, j-1 {
		tail[i], tail[j] = tail[j], tail[i]
	}
	if strings.Contains(string(b), TruncatedMarker) {
		truncated = true
	}
	return tail, truncated, nil
}
