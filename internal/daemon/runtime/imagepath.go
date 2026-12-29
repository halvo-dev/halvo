package runtime

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/halvo/halvo/internal/shared/mounttarget"
)

const (
	// maxImageLinks bounds the symlinks on the way to one path, like the
	// kernel.
	maxImageLinks = 40
	// maxImageLooks bounds the lookups of one walk (S-07). A usual path takes
	// two or three.
	maxImageLooks = 1024
)

// ErrUnresolved: the image leads the path to no place that is known.
var ErrUnresolved = errors.New("the path has no usable place in the image")

// ImageWalk finds out where the paths of a container's mounts end up: runc
// follows every symlink that the image has on the way to one.
type ImageWalk struct {
	View ImageView
	// Covered are places that a mount covers. What the image has below one
	// does not count, and what is there instead can change until the mount
	// happens: Follow ends there.
	Covered []string

	looks int
	seen  map[string]imageLook
}

type imageLook struct {
	entry ImageEntry
	err   error
}

func (w *ImageWalk) look(ctx context.Context, path string) (ImageEntry, error) {
	known, ok := w.seen[path]
	if !ok {
		if w.looks++; w.looks > maxImageLooks {
			return ImageEntry{}, fmt.Errorf("%w: too many lookups", ErrUnresolved)
		}
		known.entry, known.err = w.View.Lstat(ctx, path)
		if w.seen == nil {
			w.seen = map[string]imageLook{}
		}
		w.seen[path] = known
	}
	return known.entry, known.err
}

// Follow returns the path without symlinks to which the image leads the clean
// path target, and whether a directory can be mounted there: it is one, or does
// not exist yet (runc creates it). ErrUnresolved says that there is no such
// place; every other error that the view is of no use.
func (w *ImageWalk) Follow(ctx context.Context, target string) (at string, dir bool, err error) {
	rest := strings.Split(target[1:], "/")
	links := 0
	for len(rest) > 0 {
		if rest[0] == ".." {
			// Of a symlink. Nothing before it is one, so the directory above
			// is the parent. The one above / is / itself.
			at, rest = at[:max(strings.LastIndexByte(at, '/'), 0)], rest[1:]
			continue
		}
		next := at + "/" + rest[0]
		entry, err := w.look(ctx, next)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// Nothing of the image is below a path that it does not have.
			return beyond(next, rest[1:])
		case errors.Is(err, ErrImagePath):
			return "", false, fmt.Errorf("%w: %w", ErrUnresolved, err)
		case err != nil:
			return "", false, err
		case entry.Link != "":
			if links++; links > maxImageLinks {
				return "", false, fmt.Errorf("%w: too many symlinks", ErrUnresolved)
			}
			segments, ok := linkSegments(entry.Link)
			if !ok {
				return "", false, fmt.Errorf("%w: a symlink leads to no valid path", ErrUnresolved)
			}
			if entry.Link[0] == '/' {
				at = ""
			}
			rest = append(segments, rest[1:]...)
		case entry.Dir && slices.Contains(w.Covered, next):
			return beyond(next, rest[1:])
		case !entry.Dir && len(rest) > 1:
			return "", false, fmt.Errorf("%w: a file is on the way", ErrUnresolved)
		default:
			at, dir, rest = next, entry.Dir, rest[1:]
		}
	}
	if at == "" {
		return "/", true, nil
	}
	return at, dir, nil
}

// linkSegments splits the target of a symlink. The segments that lead nowhere
// are left out.
func linkSegments(link string) (segments []string, ok bool) {
	if len(link) > mounttarget.MaxPathBytes {
		return nil, false
	}
	for segment := range strings.SplitSeq(link, "/") {
		switch {
		case segment == "" || segment == ".":
		case segment == ".." || mounttarget.ValidPath("/"+segment):
			segments = append(segments, segment)
		default:
			return nil, false
		}
	}
	return segments, true
}

// beyond returns the path rest below at, where the image does not count any
// more. The way up from there is that of whatever is there later.
func beyond(at string, rest []string) (string, bool, error) {
	if slices.Contains(rest, "..") {
		return "", false, fmt.Errorf("%w: it goes up from a path that the image does not decide", ErrUnresolved)
	}
	return strings.Join(append([]string{at}, rest...), "/"), true, nil
}
