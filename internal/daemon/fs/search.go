//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// Search bounds (SPEC-0014 D11).
const (
	SearchMaxDepth    = 16
	SearchMaxResults  = 500
	SearchMaxVisited  = 200_000
	SearchMaxDuration = 5 * time.Second
	SearchMinQuery    = 3
	SearchMaxQuery    = 100
)

// DefaultSearchSkip is the default skip list of --search-skip (D11).
func DefaultSearchSkip() []string { return []string{"node_modules", ".git", "cache", "logs"} }

// SearchOptions configure Search. Zero bounds select the D11 values; larger
// values are capped at them.
type SearchOptions struct {
	// Query: 3–100 characters, no control characters; a glob over the whole
	// name when it contains '*' or '?', else a substring; case-insensitive.
	Query string
	// Skip names directories that are never entered (they can still be a
	// result themselves).
	Skip                             []string
	MaxDepth, MaxResults, MaxVisited int
	MaxDuration                      time.Duration
}

// SearchHit is one result: the path relative to the server root (never
// through a link) and its no-follow metadata.
type SearchHit struct {
	Path  string
	Entry Entry
}

// SearchResult holds the hits in walk order; Truncated says a bound (depth,
// results, visited entries or duration) stopped the search.
type SearchResult struct {
	Hits      []SearchHit
	Truncated bool
}

// Search matches the names (never contents) below the directory root
// (D11). It follows no link and crosses no mount: directories are entered
// through no-follow descriptors, symlinks and special files can be results
// but are never entered or opened; a mount point below the root is skipped.
// The denylist the search starts with applies to the whole search (D15,
// D16): a denied root is ErrDenied, a denied entry is neither a result nor
// entered. Names the public path policy refuses are skipped.
// Like WalkTree it holds the root's metadata gate only around each
// directory page and each descent, so a search never blocks other
// operations for its whole duration. Reaching a bound ends the search with
// Truncated and the hits so far; the caller's own cancellation is an error.
func (r *Root) Search(ctx context.Context, root string, opts SearchOptions) (SearchResult, error) {
	if err := validate(root, true, r.cfg.Limits); err != nil {
		return SearchResult{}, failure("search", root, err)
	}
	q, err := newSearchQuery(opts.Query)
	if err != nil {
		return SearchResult{}, failure("search", root, err)
	}
	list, err := r.activeDenylist(ctx)
	if err == nil {
		err = deny(list, root, true)
	}
	if err != nil {
		return SearchResult{}, failure("search", root, err)
	}
	cursor := list.cursorOf(root)
	if list != nil && cursor == nil {
		return SearchResult{}, failure("search", root, ErrDenied) // over budget
	}
	s := &search{r: r, q: q, skip: make(map[string]bool, len(opts.Skip)),
		depth: bound(opts.MaxDepth, SearchMaxDepth), results: bound(opts.MaxResults, SearchMaxResults),
		visited: bound(opts.MaxVisited, SearchMaxVisited)}
	for _, name := range opts.Skip {
		s.skip[name] = true
	}
	duration := SearchMaxDuration
	if opts.MaxDuration > 0 && opts.MaxDuration < duration {
		duration = opts.MaxDuration
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	s.ctx = ctx
	var dir *os.File
	err = s.step(func() error {
		var e error
		dir, e = r.open(root, unix.O_RDONLY|unix.O_DIRECTORY)
		return e
	})
	if err == nil {
		err = s.dir(dir, root, 0, cursor)
		_ = dir.Close()
	}
	if errors.Is(err, errSearchBound) || (err != nil && parent.Err() == nil && errors.Is(err, context.DeadlineExceeded)) {
		s.result.Truncated, err = true, nil
	}
	if err != nil {
		return SearchResult{}, failure("search", root, err)
	}
	if s.result.Hits == nil {
		s.result.Hits = []SearchHit{}
	}
	return s.result, nil
}

func bound(v, limit int) int {
	if v <= 0 || v > limit {
		return limit
	}
	return v
}

// errSearchBound ends a search at its result or visit bound.
var errSearchBound = errors.New("search bound reached")

type search struct {
	r                       *Root
	ctx                     context.Context
	q                       searchQuery
	skip                    map[string]bool
	depth, results, visited int
	count                   int
	result                  SearchResult
}

func (s *search) step(fn func() error) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	_, done, err := s.r.enter(s.ctx)
	if err != nil {
		return err
	}
	defer done()
	return fn()
}

type searchEntry struct {
	name string
	st   unix.Stat_t
}

// dir searches the entries of d, the directory named rel at depth with the
// denylist cursor cur (nil: no list).
func (s *search) dir(d *os.File, rel string, depth int, cur *denyCursor) error {
	for {
		var page []searchEntry
		var end bool
		if err := s.step(func() error {
			entries, e := d.ReadDir(s.r.cfg.Limits.PageEntries)
			if e != nil && !errors.Is(e, io.EOF) {
				return e
			}
			end = errors.Is(e, io.EOF) || len(entries) == 0
			page = make([]searchEntry, 0, len(entries))
			for _, entry := range entries {
				var st unix.Stat_t
				if e := unix.Fstatat(int(d.Fd()), entry.Name(), &st, unix.AT_SYMLINK_NOFOLLOW); e != nil {
					if errors.Is(e, unix.ENOENT) {
						continue // removed since the page was read
					}
					return e
				}
				page = append(page, searchEntry{name: entry.Name(), st: st})
			}
			return nil
		}); err != nil {
			return err
		}
		for _, e := range page {
			if err := s.entry(d, rel, depth+1, e, cur); err != nil {
				return err
			}
		}
		if end {
			return nil
		}
	}
}

func (s *search) entry(parent *os.File, dirRel string, depth int, e searchEntry, cur *denyCursor) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	s.count++
	if s.count > s.visited {
		return errSearchBound
	}
	rel := e.name
	if dirRel != "." {
		rel = dirRel + "/" + e.name
	}
	if validate(rel, false, s.r.cfg.Limits) != nil {
		return nil // not representable as a public path
	}
	isDir := e.st.Mode&unix.S_IFMT == unix.S_IFDIR
	next, denied := cur.child(e.name, isDir)
	if denied {
		return nil // neither a result nor entered (D15)
	}
	if s.q.match(e.name) {
		if len(s.result.Hits) >= s.results {
			return errSearchBound
		}
		s.result.Hits = append(s.result.Hits, SearchHit{Path: rel, Entry: entryOf(e.name, e.st, true)})
	}
	if !isDir || s.skip[e.name] {
		return nil
	}
	if depth >= s.depth {
		s.result.Truncated = true // a directory below the depth bound
		return nil
	}
	var sub *os.File
	if err := s.step(func() error {
		var err error
		sub, err = openAt(int(parent.Fd()), e.name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if err == nil {
			var st unix.Stat_t
			if err = unix.Fstat(int(sub.Fd()), &st); err == nil && (st.Dev != e.st.Dev || st.Ino != e.st.Ino) {
				err = ErrBusy
			}
			if err != nil {
				_ = sub.Close()
				sub = nil
			}
		}
		return err
	}); err != nil {
		if errors.Is(err, ErrBusy) || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EXDEV) {
			return nil // replaced or removed since its metadata was read, or a mount point
		}
		return err
	}
	defer func() { _ = sub.Close() }()
	return s.dir(sub, rel, depth, next)
}

// searchQuery is a validated, lower-cased query.
type searchQuery struct {
	text []rune
	glob bool
	sub  string
}

func newSearchQuery(q string) (searchQuery, error) {
	if !utf8.ValidString(q) {
		return searchQuery{}, ErrInvalidArgument
	}
	n := utf8.RuneCountInString(q)
	if n < SearchMinQuery || n > SearchMaxQuery {
		return searchQuery{}, ErrInvalidArgument
	}
	for _, c := range q {
		if c < 0x20 || c == 0x7f {
			return searchQuery{}, ErrInvalidArgument
		}
	}
	lower := strings.ToLower(q)
	return searchQuery{text: []rune(lower), glob: strings.ContainsAny(q, "*?"), sub: lower}, nil
}

// match is a case-insensitive substring match, or a glob over the whole
// name ('*' any runes, '?' one rune; every other rune literal).
func (q searchQuery) match(name string) bool {
	lower := strings.ToLower(name)
	if !q.glob {
		return strings.Contains(lower, q.sub)
	}
	if !utf8.ValidString(lower) {
		lower = strings.ToValidUTF8(lower, string(unicode.ReplacementChar))
	}
	return globRunes(q.text, []rune(lower))
}

// globRunes matches with single-star backtracking (O(len(p) × len(s))).
func globRunes(p, s []rune) bool {
	pi, si := 0, 0
	star, mark := -1, 0
	for si < len(s) {
		switch {
		case pi < len(p) && (p[pi] == '?' || (p[pi] != '*' && p[pi] == s[si])):
			pi++
			si++
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, si
			pi++
		case star >= 0:
			mark++
			pi, si = star+1, mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}
