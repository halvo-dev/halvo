package runtime

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
)

// entries is an image: "dir", "file" or "> path" for a symlink.
type entries map[string]string

func (entries) ID() string            { return "" }
func (entries) Close(context.Context) {}
func (e entries) Lstat(_ context.Context, path string) (ImageEntry, error) {
	if path == "/broken" {
		return ImageEntry{}, errors.New("no answer")
	}
	entry, ok := e[path]
	if !ok {
		return ImageEntry{}, fs.ErrNotExist
	}
	link, isLink := strings.CutPrefix(entry, "> ")
	if !isLink {
		link = ""
	}
	return ImageEntry{Dir: entry == "dir", Link: link}, nil
}

// A walk ends at a covered place: whatever the image has below it is hidden by
// a mount. The way to the place is walked like any other.
//
// Task: TASK-0558 AC-02
func TestImageWalkEndsAtACoveredPlace(t *testing.T) {
	image := entries{"/home": "dir", "/home/container": "dir", "/home/container/a": "> /etc", "/etc": "dir", "/data": "> /home/container", "/f": "file", "/moved": "> /etc"}
	for _, c := range []struct {
		covered []string
		target  string
		at      string // "" when there is no place
		dir     bool
	}{
		{nil, "/data/a/x", "/etc/x", true},
		{[]string{"/home/container"}, "/data/a/x", "/home/container/a/x", true},
		{[]string{"/home/container"}, "/data", "/home/container", true},
		{[]string{"/home"}, "/data/a", "/home/container/a", true},
		{[]string{"/moved"}, "/moved/x", "/etc/x", true}, // no place: a symlink leads on
		{[]string{"/f"}, "/f", "/f", false},
		{[]string{"/f"}, "/f/x", "", false},
		{nil, "/new/a", "/new/a", true},
	} {
		at, dir, err := (&ImageWalk{View: image, Covered: c.covered}).Follow(t.Context(), c.target)
		if at != c.at || dir != c.dir || errors.Is(err, ErrUnresolved) != (c.at == "") {
			t.Errorf("%s below %q: %q %v %v, want %q %v", c.target, c.covered, at, dir, err, c.at, c.dir)
		}
	}
	if _, _, err := (&ImageWalk{View: image}).Follow(t.Context(), "/broken/x"); err == nil || errors.Is(err, ErrUnresolved) {
		t.Errorf("a view without an answer: %v", err)
	}
}

// A symlink is followed as the image has it, segment by segment: a relative one
// from its own directory, and ".." from where the path really is. Where the
// image does not decide what is there, there is no way up.
//
// Task: TASK-0558 AC-02
func TestImageWalkFollowsSymlinksAsTheyAre(t *testing.T) {
	image := entries{"/srv": "dir", "/srv/in": "dir", "/srv/in/deep": "dir", "/etc": "dir", "/f": "file", "/m": "dir", "/m/esc": "> /srv/in"}
	for name, c := range map[string]struct {
		link, target string // the symlink is at /srv/in/l
		at           string // "" when there is no place
	}{
		"relative":                {"deep", "/srv/in/l/x", "/srv/in/deep/x"},
		"relative, missing":       {"none/a", "/srv/in/l/x", "/srv/in/none/a/x"},
		"up":                      {"../../etc", "/srv/in/l/x", "/etc/x"},
		"up and nothing else":     {"..", "/srv/in/l", "/srv"},
		"above the root":          {"../../../../../etc", "/srv/in/l", "/etc"},
		"to the root":             {"../..", "/srv/in/l", "/"},
		"to the root, absolute":   {"/", "/srv/in/l/etc", "/etc"},
		"itself, as a directory":  {".", "/srv/in/l/deep", "/srv/in/deep"},
		"empty segments":          {"//srv/.//in/deep///", "/srv/in/l/x", "/srv/in/deep/x"},
		"up behind a symlink":     {"/m/esc/../x", "/srv/in/l", ""}, // /m/esc is covered by the mount at /m
		"up from a covered place": {"/m/../etc", "/srv/in/l", ""},
		"through a covered place": {"/m/esc", "/srv/in/l/x", "/m/esc/x"},
		"up from nowhere":         {"/none/../etc", "/srv/in/l", ""},
		"up from a file":          {"/f/../etc", "/srv/in/l", ""},
		"a control character":     {"/srv/\n", "/srv/in/l", ""},
		"no text":                 {"/srv/\xff", "/srv/in/l", ""},
		"a long segment":          {"/" + strings.Repeat("a", 256), "/srv/in/l", ""},
		"a long path":             {strings.Repeat("/a", 2049), "/srv/in/l", ""},
		"as long as a path is":    {strings.Repeat("/a", 2048), "/srv/in/l", strings.Repeat("/a", 2048)},
	} {
		image["/srv/in/l"] = "> " + c.link
		at, dir, err := (&ImageWalk{View: image, Covered: []string{"/m"}}).Follow(t.Context(), c.target)
		if at != c.at || dir != (c.at != "") || errors.Is(err, ErrUnresolved) != (c.at == "") {
			t.Errorf("%s: %.60q %v %v, want %.60q", name, at, dir, err, c.at)
		}
	}
	// Without a mount on the way, ".." is that of the end of the symlink.
	image["/srv/in/l"] = "> /m/esc/../x"
	if at, _, err := (&ImageWalk{View: image}).Follow(t.Context(), "/srv/in/l"); at != "/srv/x" || err != nil {
		t.Errorf("up behind a symlink: %q %v", at, err)
	}
}

// All paths of a walk share one bound of lookups, and each path is looked up
// once.
//
// Task: TASK-0558 AC-02
func TestImageWalkBounds(t *testing.T) {
	image := entries{}
	path := ""
	for range maxImageLooks / 2 {
		path += "/d"
		image[path] = "dir"
	}
	w := &ImageWalk{View: image}
	for range 3 {
		if at, _, err := w.Follow(t.Context(), path); err != nil || at != path {
			t.Fatalf("%.20s… %v", at, err)
		}
	}
	for i := range maxImageLooks / 2 {
		if _, _, err := w.Follow(t.Context(), fmt.Sprint("/", i)); err != nil {
			t.Fatalf("lookup %d: %v", i, err)
		}
	}
	if _, _, err := w.Follow(t.Context(), "/more"); !errors.Is(err, ErrUnresolved) {
		t.Errorf("beyond the bound: %v", err)
	}
	if at, _, err := w.Follow(t.Context(), path); err != nil || at != path {
		t.Errorf("a known path: %v", err)
	}
}
