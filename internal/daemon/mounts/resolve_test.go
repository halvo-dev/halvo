package mounts

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
)

// fakeImage has the entries that a test gives it: "dir", "file", "loop" or
// "> path" for a symlink.
type fakeImage struct {
	entries map[string]string
	broken  error
	looks   []string
	open    int
}

func (f *fakeImage) openView(context.Context) (runtime.ImageView, error) { f.open++; return f, nil }
func (f *fakeImage) ID() string                                          { return "sha256:image" }
func (f *fakeImage) Close(context.Context)                               { f.open-- }
func (f *fakeImage) Lstat(_ context.Context, path string) (runtime.ImageEntry, error) {
	f.looks = append(f.looks, path)
	entry, ok := f.entries[path]
	link, isLink := strings.CutPrefix(entry, "> ")
	switch {
	case f.broken != nil:
		return runtime.ImageEntry{}, f.broken
	case !ok:
		return runtime.ImageEntry{}, fs.ErrNotExist
	case entry == "loop":
		return runtime.ImageEntry{}, fmt.Errorf("%w: too many links", runtime.ErrImagePath)
	case isLink:
		return runtime.ImageEntry{Link: link}, nil
	}
	return runtime.ImageEntry{Dir: entry == "dir"}, nil
}

// dirs are the entries on top of the usual directories.
func dirs(entries map[string]string) map[string]string {
	entries = maps.Clone(entries)
	if entries == nil {
		entries = map[string]string{}
	}
	for _, dir := range []string{"/home", "/home/container", "/tmp", "/etc", "/proc", "/sys", "/dev", "/mnt", "/usr", "/var", "/srv", "/opt"} {
		if _, ok := entries[dir]; !ok {
			entries[dir] = "dir"
		}
	}
	return entries
}

// Docker follows the symlinks that the image has on the way to a target. Every
// rule for a target holds for the place where it ends up, and the mount goes
// there, not to the target as the panel sent it.
//
// Task: TASK-0558 AC-02
// Threat: T-C12
func TestAttackImageLeadsATargetElsewhere(t *testing.T) {
	const notAllowed, invalid = ReasonNotAllowed, ReasonInvalid
	for name, tt := range map[string]struct {
		image  map[string]string
		target string
		place  string // where the mount goes with the operator's consent; "" when it is refused then as well
		reason string // without the consent; "" when it is mounted then as well
	}{
		"no symlink":                 {nil, "/data/a/b", "/data/a/b", ""},
		"an existing directory":      {map[string]string{"/opt/maps": "dir"}, "/opt/maps", "/opt/maps", ""},
		"to a harmless directory":    {map[string]string{"/var/run": "> /run", "/run": "dir"}, "/var/run/maps", "/run/maps", ""},
		"to the data directory":      {map[string]string{"/data": "> /home/container"}, "/data/a/b", "/home/container/a/b", notAllowed},
		"the data directory itself":  {map[string]string{"/data": "> /home/container"}, "/data", "", invalid},
		"to a directory above it":    {map[string]string{"/up": "> /home"}, "/up/container/a", "/home/container/a", notAllowed},
		"that directory itself":      {map[string]string{"/up": "> /home"}, "/up", "", invalid},
		"to the root directory":      {map[string]string{"/top": "> /"}, "/top/home/container/a", "/home/container/a", notAllowed},
		"the root directory itself":  {map[string]string{"/top": "> /"}, "/top", "", invalid},
		"to /proc":                   {map[string]string{"/p": "> /proc"}, "/p/sys/kernel", "", invalid},
		"to the passwd file":         {map[string]string{"/e": "> /etc", "/etc/passwd": "file"}, "/e/passwd", "", invalid},
		"to /etc":                    {map[string]string{"/e": "> /etc"}, "/e", "", invalid},
		"to the tmpfs":               {map[string]string{"/var/tmp": "> /tmp"}, "/var/tmp/maps", "", invalid},
		"a chain":                    {map[string]string{"/a": "> /b/c", "/b": "> /srv", "/srv/c": "> /home/container"}, "/a/x", "/home/container/x", notAllowed},
		"a symlink below a symlink":  {map[string]string{"/a": "> /srv", "/srv/in": "> /home"}, "/a/in/container/x", "/home/container/x", notAllowed},
		"a loop":                     {map[string]string{"/a": "loop"}, "/a/x", "", invalid},
		"a loop that Docker follows": {map[string]string{"/a": "> /b", "/b": "> /a"}, "/a/x", "", invalid},
		"dangling":                   {map[string]string{"/a": "> /nowhere/deep"}, "/a/x", "/nowhere/deep/x", ""},
		"dangling in the data dir":   {map[string]string{"/a": "> /home/container/new"}, "/a/x", "/home/container/new/x", notAllowed},
		"up from nowhere":            {map[string]string{"/a": "> /b/../home"}, "/a/x", "", invalid},
		"up from a directory":        {map[string]string{"/a": "> /srv/../home"}, "/a/container/x", "/home/container/x", notAllowed},
		"up from the data directory": {map[string]string{"/a": "> /home/container/../x"}, "/a/x", "", invalid},
		"a relative symlink":         {map[string]string{"/srv/a": "> ../home/./container/"}, "/srv/a/x", "/home/container/x", notAllowed},
		// The middle of a chain is in the data directory, its end is not.
		"through the data directory":    {map[string]string{"/a": "> /home/container/esc", "/home/container/esc": "> /srv/x"}, "/a/x", "/home/container/esc/x", notAllowed},
		"a control character":           {map[string]string{"/a": "> /b\n"}, "/a/x", "", invalid},
		"a file":                        {map[string]string{"/opt/f": "file"}, "/opt/f", "", invalid},
		"a file in the way":             {map[string]string{"/opt/f": "file"}, "/opt/f/x", "", invalid},
		"a symlink to a file":           {map[string]string{"/opt/l": "> /opt/f", "/opt/f": "file"}, "/opt/l", "", invalid},
		"the image's data dir":          {map[string]string{"/home/container/a": "> /etc"}, "/home/container/a/b", "/home/container/a/b", notAllowed},
		"the data directory is moved":   {map[string]string{"/home": "> /usr/home"}, "/usr/home/container/a", "", invalid},
		"its link is the target":        {map[string]string{"/home/container": "> /srv/data"}, "/home/container/a", "", notAllowed},
		"above the moved directory":     {map[string]string{"/home": "> /usr/home"}, "/usr/home", "", invalid},
		"beside the moved directory":    {map[string]string{"/home": "> /usr/home"}, "/usr/maps", "/usr/maps", ""},
		"the tmpfs is moved":            {map[string]string{"/tmp": "> /var/tmp"}, "/var/tmp/x", "", invalid},
		"a file of the daemon is moved": {map[string]string{"/etc/group": "> /x/group"}, "/x", "", invalid},
		// The mount itself is on the way to the place of the file.
		"a file of the daemon in the mount": {map[string]string{"/maps": "dir", "/etc/machine-id": "> /maps/mid", "/maps/mid": "> /srv/mid"}, "/maps", "", invalid},
		"and behind a symlink":              {map[string]string{"/maps": "dir", "/etc/machine-id": "> ../maps/in/mid", "/maps/in": "> /srv", "/m": "> maps"}, "/m/in", "", invalid},
		"above the file":                    {map[string]string{"/maps": "dir", "/etc/machine-id": "> ../maps/in/mid", "/maps/in": "> /srv", "/m": "> maps"}, "/m", "", invalid},
		"beside the file":                   {map[string]string{"/maps": "dir", "/etc/machine-id": "> /maps/mid", "/maps/mid": "> /srv/mid"}, "/maps/other", "/maps/other", ""},
		"the tmpfs is a loop":               {map[string]string{"/tmp": "loop"}, "/data/a", "", invalid},
		"the tmpfs is the root":             {map[string]string{"/tmp": "> /"}, "/data/a", "", invalid},
	} {
		t.Run(name, func(t *testing.T) {
			m := mount("/srv/mounts/a", tt.target, true)
			for _, consent := range []bool{false, true} {
				image := &fakeImage{entries: dirs(tt.image)}
				s := &Stager{cfg: Config{Roots: []string{"/srv/mounts"}, DataTargets: consent, Logger: defaultLogger()}, os: &fakeKernel{fail: map[string]error{}}}
				at, err := s.Resolve(t.Context(), ids.New(ids.Server), []*daemonv1.Mount{m}, image.openView)
				if err != nil || image.open != 0 {
					t.Fatalf("resolve %v, views left open %d", err, image.open)
				}
				var asked []string
				binds, skipped := s.Prepare(ids.New(ids.Server), []*daemonv1.Mount{m}, at, func(place string) bool { asked = append(asked, place); return true })
				var got []string
				for _, b := range binds {
					got = append(got, b.Target)
				}
				want, reason := []string{tt.place}, ""
				if !consent {
					reason = tt.reason
				} else if tt.place == "" {
					reason = invalid
				}
				if reason != "" {
					want = nil
				}
				if !slices.Equal(got, want) || reasons(skipped)[m.GetMountId()] != reason {
					t.Errorf("consent %v: mounted at %q, skipped %v, want %q %q", consent, got, skipped, want, reason)
				}
				// Whoever creates the mount point and vouches for it is asked
				// about the place, not about the target.
				if data := s.DataTargets([]*daemonv1.Mount{m}, at); !slices.Equal(data, asked) || len(data) > 0 && data[0] != tt.place {
					t.Errorf("consent %v: mount points %q, asked %q", consent, data, asked)
				}
			}
		})
	}
}

// Two targets that the image leads to overlapping places are both skipped.
//
// Task: TASK-0558 AC-02
func TestAttackImageLeadsTargetsTogether(t *testing.T) {
	image := &fakeImage{entries: dirs(map[string]string{"/a": "> /srv"})}
	s := &Stager{cfg: Config{Roots: []string{"/srv/mounts"}, Logger: defaultLogger()}, os: &fakeKernel{fail: map[string]error{}}}
	x, y, z := mount("/srv/mounts/x", "/a/maps/x", true), mount("/srv/mounts/y", "/srv/maps", true), mount("/srv/mounts/z", "/srv/other", true)
	specs := []*daemonv1.Mount{x, y, z}
	at, err := s.Resolve(t.Context(), ids.New(ids.Server), specs, image.openView)
	if err != nil {
		t.Fatal(err)
	}
	binds, skipped := s.Prepare(ids.New(ids.Server), specs, at, nil)
	if len(binds) != 1 || binds[0].Target != "/srv/other" || len(skipped) != 2 {
		t.Fatalf("binds %v, skipped %v", binds, skipped)
	}
}

// The image leads a file of the daemon through one mount into the next. None of
// them is mounted, although the file would not get to the second one while the
// first one is there. The others are.
//
// Task: TASK-0558 AC-02
// Threat: T-C12
func TestAttackImageLeadsAFileThroughTheMounts(t *testing.T) {
	image := &fakeImage{entries: dirs(map[string]string{"/etc/hostname": "> /a/x", "/a": "dir", "/a/x": "> ../b/x", "/b": "dir", "/b/x": "> /srv/x"})}
	s := &Stager{cfg: Config{Roots: []string{"/srv/mounts"}, Logger: defaultLogger()}, os: &fakeKernel{fail: map[string]error{}}}
	a, b, c := mount("/srv/mounts/a", "/a", true), mount("/srv/mounts/b", "/b", true), mount("/srv/mounts/c", "/c", true)
	at, err := s.Resolve(t.Context(), ids.New(ids.Server), []*daemonv1.Mount{a, b, c}, image.openView)
	if want := map[string]string{c.GetMountId(): "/c"}; err != nil || !maps.Equal(at, want) || image.open != 0 {
		t.Errorf("%v %v, want %v, views left open %d", at, err, want, image.open)
	}
}

// The image is opened only for a mount that can appear at all. One that cannot
// be looked at says nothing about the mounts, so the start does not go on. The
// number of lookups has a limit.
//
// Task: TASK-0558 AC-02
func TestResolveBounds(t *testing.T) {
	const maxLinks, maxLooks = 40, 1024 // of runtime.ImageWalk
	s := &Stager{cfg: Config{Roots: []string{"/srv/mounts"}, Logger: defaultLogger()}, os: &fakeKernel{fail: map[string]error{}}}
	resolve := func(image *fakeImage, specs ...*daemonv1.Mount) (map[string]string, error) {
		t.Helper()
		at, err := s.Resolve(t.Context(), ids.New(ids.Server), specs, image.openView)
		if image.open != 0 {
			t.Errorf("%d views left open", image.open)
		}
		return at, err
	}
	refused := &fakeImage{broken: errors.New("opened")}
	if at, err := resolve(refused, mount("/srv/mounts/a", "/proc/x", true), mount("/srv/mounts/a", "/home/container/x", true)); err != nil || len(at) != 0 || len(refused.looks) != 0 {
		t.Errorf("without a possible mount: %v %v, looks %v", at, err, refused.looks)
	}
	m := mount("/srv/mounts/a", "/opt/maps", true)
	if at, err := resolve(&fakeImage{broken: errors.New("Docker is gone")}, m); err == nil {
		t.Errorf("a broken view gives %v", at)
	}
	if _, err := s.Resolve(t.Context(), ids.New(ids.Server), []*daemonv1.Mount{m}, func(context.Context) (runtime.ImageView, error) { return nil, fs.ErrPermission }); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("a view that does not open: %v", err)
	}
	// A path of 1500 directories that the image really has.
	deep := &fakeImage{entries: dirs(nil)}
	target := "/opt"
	for range 1500 {
		target += "/d"
		deep.entries[target] = "dir"
	}
	long := mount("/srv/mounts/b", target, true)
	at, err := resolve(deep, long, m)
	if err != nil || at[long.GetMountId()] != "" || len(deep.looks) > maxLooks {
		t.Errorf("%d looks, %d places, %v", len(deep.looks), len(at), err)
	}
	// As many symlinks as the kernel follows, and one more.
	for links, want := range map[int]string{maxLinks: "/opt/end", maxLinks + 1: ""} {
		chain := &fakeImage{entries: dirs(map[string]string{"/opt/end": "dir"})}
		for i := range links {
			chain.entries[fmt.Sprintf("/opt/%d", i)] = fmt.Sprintf("> /opt/%d", i+1)
		}
		chain.entries[fmt.Sprintf("/opt/%d", links-1)] = "> /opt/end"
		m := mount("/srv/mounts/a", "/opt/0", true)
		if at, err := resolve(chain, m); err != nil || at[m.GetMountId()] != want {
			t.Errorf("%d symlinks: %v %v", links, at, err)
		}
	}
	var none *Stager
	if at, err := none.Resolve(t.Context(), "", []*daemonv1.Mount{m}, refused.openView); at != nil || err != nil {
		t.Errorf("nil stager: %v %v", at, err)
	}
}
