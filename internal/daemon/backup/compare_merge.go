package backup

import (
	"cmp"
	"context"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/fs"
	"github.com/halvo/halvo/internal/shared/restic"
)

type metadataSource func(context.Context, func(fs.MetadataEntry) error) error

type metadataStream struct {
	entries chan fs.MetadataEntry
	done    chan struct{}
	err     error // published by closing done
}

func startMetadata(ctx context.Context, maxEntries int, source metadataSource) *metadataStream {
	s := &metadataStream{entries: make(chan fs.MetadataEntry), done: make(chan struct{})}
	go func() {
		previous, count := "", 0
		skipped := false
		err := source(ctx, func(e fs.MetadataEntry) error {
			if e.Type != "dir" && e.Type != "file" && e.Type != "symlink" && e.Type != "other" {
				return restic.ErrJSON
			}
			count++
			unrepresentable := !utf8.ValidString(e.Name) || strings.ContainsRune(e.Name, utf8.RuneError)
			// Check representability first: JSON's replacement of invalid bytes
			// can expand a legal 255-byte name beyond the component/path bound.
			if !unrepresentable && !comparisonPathStructure(e.Name) {
				return restic.ErrJSON
			}
			if unrepresentable || !comparisonPathBounds(e.Name) {
				skipped = true
				if count >= maxEntries {
					return restic.ErrBounds
				}
				return nil
			}
			if previous != "" && comparePath(previous, e.Name) >= 0 {
				return restic.ErrJSON
			}
			previous = e.Name
			select {
			case s.entries <- e:
			case <-ctx.Done():
				return ctx.Err()
			}
			if count >= maxEntries {
				return restic.ErrBounds
			}
			return nil
		})
		if err == nil && skipped {
			err = fs.ErrMetadataSkipped
		}
		s.err = err
		close(s.entries)
		close(s.done)
	}()
	return s
}

func (s *metadataStream) next() (fs.MetadataEntry, error) {
	e, ok := <-s.entries
	if ok {
		return e, nil
	}
	<-s.done
	err := s.err
	if err == nil {
		err = io.EOF
	}
	return e, err
}

// comparePath compares components, matching restic's streaming pre-order.
// For example a/x sorts before a.txt, while the parent a precedes a/x.
func comparePath(a, b string) int {
	for {
		ac, ar, amore := strings.Cut(a, "/")
		bc, br, bmore := strings.Cut(b, "/")
		if n := strings.Compare(ac, bc); n != 0 {
			return n
		}
		if !amore {
			if bmore {
				return -1
			}
			return 0
		}
		if !bmore {
			return 1
		}
		a, b = ar, br
	}
}

func comparisonPath(name string) bool {
	return comparisonPathStructure(name) && comparisonPathBounds(name)
}

func comparisonPathBounds(name string) bool {
	return len(name) <= 4096 && strings.Count(name, "/") < 64
}

func comparisonPathStructure(name string) bool {
	if name == "" || strings.ContainsRune(name, '\x00') {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." || len(part) > 255 {
			return false
		}
	}
	return true
}

// Display names are omitted rather than rewritten, so hostile names cannot
// collide with another real top-level or jar name. Totals still include them.
func comparisonName(name string) bool {
	if !comparisonPath(name) || !utf8.ValidString(name) || strings.ContainsAny(name, "/\\") || strings.ContainsRune(name, utf8.RuneError) {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

func partialComparison(err error) bool {
	return errors.Is(err, restic.ErrBounds) || errors.Is(err, fs.ErrLimitExceeded) || errors.Is(err, context.DeadlineExceeded)
}

func mergeComparison(parent context.Context, maxEntries int, backup, current metadataSource) (*daemonv1.CompareBackupOutcome, error) {
	ctx, cancel := context.WithCancel(parent)
	a, b := startMetadata(ctx, maxEntries, backup), startMetadata(ctx, maxEntries, current)
	defer func() {
		cancel()
		// Join both producers after the result is fixed; their cancellation
		// errors are cleanup, while stream errors were handled below.
		<-a.done
		<-b.done
	}()
	acc := comparisonAccumulator{out: &daemonv1.CompareBackupOutcome{Complete: true}}
	x, xe := a.next()
	y, ye := b.next()
	for {
		// A completed source with omitted unrepresentable names still lets us
		// merge all remaining representable entries; an entry/deadline bound
		// below instead stops at the common scanned prefix.
		if errors.Is(xe, fs.ErrMetadataSkipped) {
			acc.out.Complete = false
			xe = io.EOF
		}
		if errors.Is(ye, fs.ErrMetadataSkipped) {
			acc.out.Complete = false
			ye = io.EOF
		}
		if err := parent.Err(); err != nil {
			if partialComparison(err) {
				acc.out.Complete = false
				break
			}
			return nil, err
		}
		for _, err := range []error{xe, ye} {
			if err != nil && !errors.Is(err, io.EOF) {
				if partialComparison(err) {
					acc.out.Complete = false
					acc.flush()
					return acc.out, nil
				}
				return nil, err
			}
		}
		if xe != nil && ye != nil {
			break
		}
		switch {
		case ye != nil || (xe == nil && comparePath(x.Name, y.Name) < 0):
			if err := acc.add(&x, nil); err != nil {
				return nil, err
			}
			x, xe = a.next()
		case xe != nil || comparePath(x.Name, y.Name) > 0:
			if err := acc.add(nil, &y); err != nil {
				return nil, err
			}
			y, ye = b.next()
		default:
			if err := acc.add(&x, &y); err != nil {
				return nil, err
			}
			x, xe = a.next()
			y, ye = b.next()
		}
	}
	acc.flush()
	return acc.out, nil
}

type comparisonAccumulator struct {
	out *daemonv1.CompareBackupOutcome
	row *daemonv1.CompareTopLevel
}

func (a *comparisonAccumulator) add(backup, current *fs.MetadataEntry) error {
	// The panel's frozen byte fields are nonnegative int64. Refuse an
	// unrepresentable listing rather than wrap or report an inaccurate sum.
	if (backup != nil && backup.Type == "file" && backup.Size > math.MaxInt64-a.out.BackupBytes) || (current != nil && current.Type == "file" && current.Size > math.MaxInt64-a.out.CurrentBytes) {
		return restic.ErrJSON
	}
	e := backup
	if e == nil {
		e = current
	}
	top, _, _ := strings.Cut(e.Name, "/")
	if a.row == nil || a.row.Name != top {
		a.flush()
		a.row = &daemonv1.CompareTopLevel{Name: top}
	}
	r := a.row
	for i, entry := range []*fs.MetadataEntry{backup, current} {
		if entry == nil {
			continue
		}
		if entry.Type == "dir" || strings.Contains(entry.Name, "/") {
			r.Directory = true
		}
		if entry.Type == "file" {
			if i == 0 {
				a.out.BackupBytes += entry.Size
				r.BackupBytes += entry.Size
			} else {
				a.out.CurrentBytes += entry.Size
				r.CurrentBytes += entry.Size
			}
		}
	}
	changed := backup != nil && current != nil && (backup.Type != current.Type || (backup.Type == "file" && (backup.Size != current.Size || !backup.ModTime.Equal(current.ModTime))))
	switch {
	case backup == nil && current.Type != "dir":
		a.out.OnlyInCurrent++
		r.OnlyInCurrent++
	case current == nil && backup.Type != "dir":
		a.out.OnlyInBackup++
		r.OnlyInBackup++
	case changed:
		a.out.Changed++
		r.Changed++
		if backup.Type != current.Type {
			a.out.TypeChanged++
			r.TypeChanged++
		}
	}
	dir, name, nested := strings.Cut(e.Name, "/")
	if !nested || (dir != "plugins" && dir != "mods") || len(name) < 5 || !strings.HasSuffix(name, ".jar") || !comparisonName(name) {
		return nil
	}
	switch {
	case backup == nil && current.Type != "dir":
		a.out.JarsOnlyInCurrent = comparisonJar(a.out.JarsOnlyInCurrent, name)
	case current == nil && backup.Type != "dir":
		a.out.JarsOnlyInBackup = comparisonJar(a.out.JarsOnlyInBackup, name)
	case changed:
		a.out.JarsChanged = comparisonJar(a.out.JarsChanged, name)
	}
	return nil
}

func comparisonJar(names []string, name string) []string {
	i, found := slices.BinarySearch(names, name)
	if found || i >= 32 {
		return names
	}
	if len(names) == 32 {
		names = names[:31]
	}
	return slices.Insert(names, i, name)
}

func (a *comparisonAccumulator) flush() {
	if a.row == nil {
		return
	}
	if comparisonName(a.row.Name) {
		a.out.TopLevel = append(a.out.TopLevel, a.row)
		slices.SortFunc(a.out.TopLevel, func(x, y *daemonv1.CompareTopLevel) int {
			xd := x.OnlyInBackup + x.OnlyInCurrent + x.Changed
			yd := y.OnlyInBackup + y.OnlyInCurrent + y.Changed
			return cmp.Or(cmp.Compare(yd, xd), strings.Compare(x.Name, y.Name))
		})
		if len(a.out.TopLevel) > 32 {
			a.out.TopLevel = a.out.TopLevel[:32]
		}
	}
	a.row = nil
}
