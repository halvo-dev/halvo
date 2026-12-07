//go:build linux || darwin

package fs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCopyName(t *testing.T) {
	for _, c := range []struct {
		base string
		n    int
		want string
	}{
		{"server.properties", 1, "server copy.properties"},
		{"server.properties", 2, "server copy 2.properties"},
		{"server.properties", 50, "server copy 50.properties"},
		{"world.tar.gz", 1, "world copy.tar.gz"},
		{"world.tar.gz", 3, "world copy 3.tar.gz"},
		{"README", 1, "README copy"},
		{"README", 2, "README copy 2"},
		{".env", 1, ".env copy"},
		{".env.local", 1, ".env copy.local"},
		{"a.b.c", 1, "a.b copy.c"},
		{".tar.gz", 1, ".tar copy.gz"},
	} {
		if got := CopyName(c.base, c.n); got != c.want {
			t.Errorf("CopyName(%q, %d) = %q, want %q", c.base, c.n, got, c.want)
		}
	}
}

func TestCopyFile(t *testing.T) {
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	must(t, r.Mkdir(ctx, "cfg", 0o700))
	must(t, r.Create(ctx, "cfg/server.properties", strings.NewReader("motd=hi"), 7, 0o640))
	p, e, err := r.CopyFile(ctx, "cfg/server.properties")
	must(t, err)
	if p != "cfg/server copy.properties" || e.Name != "server copy.properties" || e.Size != 7 || e.Perm() != 0o640 {
		t.Fatal(p, e)
	}
	if got := read(t, r, p); got != "motd=hi" {
		t.Fatal(got)
	}
	p, _, err = r.CopyFile(ctx, "cfg/server.properties")
	must(t, err)
	if p != "cfg/server copy 2.properties" {
		t.Fatal(p)
	}
	// A root-level file has no directory prefix.
	must(t, r.Create(ctx, "eula.txt", strings.NewReader("x"), 1, 0o600))
	if p, _, err = r.CopyFile(ctx, "eula.txt"); err != nil || p != "eula copy.txt" {
		t.Fatal(p, err)
	}
	// Directories, links and special files are refused (409 at the API).
	_, _, err = r.CopyFile(ctx, "cfg")
	wantError(t, err, ErrNotRegular)
	must(t, os.Symlink("eula.txt", filepath.Join(dir, "link")))
	_, _, err = r.CopyFile(ctx, "link")
	wantError(t, err, ErrSymlinkRefused)
	_, _, err = r.CopyFile(ctx, "missing")
	wantError(t, err, ErrNotFound)
}

func TestCopyFileExhausted(t *testing.T) {
	r, _ := fixture(t, Config{})
	ctx := context.Background()
	must(t, r.Create(ctx, "a.txt", strings.NewReader("x"), 1, 0o600))
	for n := 1; n <= MaxCopyNames; n++ {
		must(t, r.Create(ctx, CopyName("a.txt", n), strings.NewReader("y"), 1, 0o600))
	}
	_, _, err := r.CopyFile(ctx, "a.txt")
	wantError(t, err, ErrNameExhausted)
	// A gap is filled first.
	must(t, r.Remove(ctx, CopyName("a.txt", 17)))
	p, _, err := r.CopyFile(ctx, "a.txt")
	must(t, err)
	if p != "a copy 17.txt" || read(t, r, p) != "x" {
		t.Fatal(p)
	}
}

func TestCopyFileQuotaAndDenylist(t *testing.T) {
	r, dir := fixture(t, Config{QuotaBytes: 64 << 10})
	ctx := context.Background()
	big := strings.Repeat("z", 40<<10)
	must(t, r.Create(ctx, "big.bin", strings.NewReader(big), int64(len(big)), 0o600))
	_, _, err := r.CopyFile(ctx, "big.bin")
	wantError(t, err, ErrQuotaExceeded)
	if _, err := os.Lstat(filepath.Join(dir, "big copy.bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused copy left a file:", err)
	}
	must(t, r.Create(ctx, "a.txt", strings.NewReader("x"), 1, 0o600))
	d, err := CompileDenylist([]string{"* copy.txt"})
	must(t, err)
	setDenylist(r, d)
	_, _, err = r.CopyFile(ctx, "a.txt")
	wantDenied(t, "copy target", err)
}

func searchTree(t *testing.T) (*Root, string) {
	t.Helper()
	r, dir := fixture(t, Config{})
	ctx := context.Background()
	for _, d := range []string{"plugins", "plugins/Essentials", "world", "logs", "node_modules", "deep"} {
		must(t, r.Mkdir(ctx, d, 0o700))
	}
	for _, f := range []string{"server.properties", "plugins/Essentials/config.yml", "plugins/LuckPerms.jar", "world/level.dat", "logs/latest-config.log", "node_modules/config.js", "config.yml"} {
		must(t, r.Create(ctx, f, strings.NewReader("x"), 1, 0o600))
	}
	return r, dir
}

func hitPaths(res SearchResult) []string {
	out := make([]string, 0, len(res.Hits))
	for _, h := range res.Hits {
		out = append(out, h.Path)
	}
	return out
}

func sameSet(t *testing.T, got []string, want ...string) {
	t.Helper()
	g := map[string]bool{}
	for _, p := range got {
		g[p] = true
	}
	if len(g) != len(got) || len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for _, w := range want {
		if !g[w] {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func TestSearch(t *testing.T) {
	r, dir := searchTree(t)
	ctx := context.Background()
	res, err := r.Search(ctx, ".", SearchOptions{Query: "CONFIG", Skip: DefaultSearchSkip()})
	must(t, err)
	// logs/ and node_modules/ are skipped (not entered).
	sameSet(t, hitPaths(res), "plugins/Essentials/config.yml", "config.yml")
	if res.Truncated {
		t.Fatal("truncated")
	}
	res, err = r.Search(ctx, ".", SearchOptions{Query: "*.JAR"})
	must(t, err)
	sameSet(t, hitPaths(res), "plugins/LuckPerms.jar")
	res, err = r.Search(ctx, ".", SearchOptions{Query: "level.da?"})
	must(t, err)
	sameSet(t, hitPaths(res), "world/level.dat")
	// A glob matches the whole name, a substring anywhere.
	res, err = r.Search(ctx, ".", SearchOptions{Query: "config*"})
	must(t, err)
	sameSet(t, hitPaths(res), "plugins/Essentials/config.yml", "config.yml", "node_modules/config.js")
	// A skipped directory is itself a result when its name matches.
	res, err = r.Search(ctx, ".", SearchOptions{Query: "logs", Skip: DefaultSearchSkip()})
	must(t, err)
	sameSet(t, hitPaths(res), "logs")
	// Below a root, paths stay relative to the server root.
	res, err = r.Search(ctx, "plugins", SearchOptions{Query: "yml"})
	must(t, err)
	sameSet(t, hitPaths(res), "plugins/Essentials/config.yml")
	if h := res.Hits[0]; !h.Entry.IsRegular() || h.Entry.Size != 1 || h.Entry.Name != "config.yml" {
		t.Fatal(h)
	}
	// Links are results but never entered.
	must(t, os.Symlink("plugins", filepath.Join(dir, "plugins-link")))
	must(t, os.Symlink("/", filepath.Join(dir, "hostroot")))
	res, err = r.Search(ctx, ".", SearchOptions{Query: "link"})
	must(t, err)
	sameSet(t, hitPaths(res), "plugins-link")
	res, err = r.Search(ctx, ".", SearchOptions{Query: "luckperms"})
	must(t, err)
	sameSet(t, hitPaths(res), "plugins/LuckPerms.jar")
	res, err = r.Search(ctx, ".", SearchOptions{Query: "passwd"})
	must(t, err)
	sameSet(t, hitPaths(res))
	if res.Hits == nil {
		t.Fatal("no hits must be an empty list")
	}
	// A link as the search root is refused.
	_, err = r.Search(ctx, "plugins-link", SearchOptions{Query: "yml"})
	if err == nil {
		t.Fatal("searched through a link")
	}
}

func TestSearchQueryValidation(t *testing.T) {
	r, _ := searchTree(t)
	ctx := context.Background()
	for _, q := range []string{"", "ab", strings.Repeat("a", 101), "a\x00b", "ab\tc", "\xff\xfe\xfd", "abc\x7f"} {
		if _, err := r.Search(ctx, ".", SearchOptions{Query: q}); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("%q: %v", q, err)
		}
	}
	for _, q := range []string{"abc", strings.Repeat("ä", 100), "a/b"} {
		if _, err := r.Search(ctx, ".", SearchOptions{Query: q}); err != nil {
			t.Fatalf("%q: %v", q, err)
		}
	}
	if _, err := r.Search(ctx, "../x", SearchOptions{Query: "abc"}); err == nil {
		t.Fatal("an escaping root")
	}
	if _, err := r.Search(ctx, "server.properties", SearchOptions{Query: "abc"}); err == nil {
		t.Fatal("a file as root")
	}
}

func TestSearchBounds(t *testing.T) {
	r, _ := fixture(t, Config{})
	ctx := context.Background()
	name := "d"
	for i := range 20 {
		must(t, r.Mkdir(ctx, name, 0o700))
		must(t, r.Create(ctx, name+fmt.Sprintf("/hit%02d", i), strings.NewReader("x"), 1, 0o600))
		name += "/d"
	}
	// Depth: hits at depth ≤ 16 only (d/hit00 is at depth 2), then
	// truncated.
	res, err := r.Search(ctx, ".", SearchOptions{Query: "hit"})
	must(t, err)
	if len(res.Hits) != 15 || !res.Truncated {
		t.Fatal(len(res.Hits), res.Truncated)
	}
	for _, h := range res.Hits {
		if strings.Count(h.Path, "/") >= SearchMaxDepth {
			t.Fatal("beyond the depth bound:", h.Path)
		}
	}
	res, err = r.Search(ctx, ".", SearchOptions{Query: "hit", MaxDepth: 3})
	must(t, err)
	if len(res.Hits) != 2 || !res.Truncated {
		t.Fatal(len(res.Hits), res.Truncated)
	}
	// Results.
	res, err = r.Search(ctx, ".", SearchOptions{Query: "hit", MaxResults: 5})
	must(t, err)
	if len(res.Hits) != 5 || !res.Truncated {
		t.Fatal(len(res.Hits), res.Truncated)
	}
	// Visited entries.
	res, err = r.Search(ctx, ".", SearchOptions{Query: "hit", MaxVisited: 7})
	must(t, err)
	if len(res.Hits) > 4 || !res.Truncated {
		t.Fatal(len(res.Hits), res.Truncated)
	}
	// Duration: an expired budget is a truncated result, not an error.
	res, err = r.Search(ctx, ".", SearchOptions{Query: "hit", MaxDuration: 1})
	must(t, err)
	if !res.Truncated {
		t.Fatal("not truncated")
	}
	// The caller's own cancellation is an error.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = r.Search(canceled, ".", SearchOptions{Query: "hit"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// Bounds above D11 are capped.
	res, err = r.Search(ctx, ".", SearchOptions{Query: "hit", MaxDepth: 1000, MaxResults: 1 << 20})
	must(t, err)
	if len(res.Hits) != 15 || !res.Truncated {
		t.Fatal(len(res.Hits), res.Truncated)
	}
}

// TestAttackDenylistSearch: denied entries are never results and denied
// directories never entered; a denied root is refused (D15, AC-03).
// AC: SPEC-0014 AC-03
func TestAttackDenylistSearch(t *testing.T) {
	r, _ := denyFixture(t)
	ctx := context.Background()
	res, err := r.Search(ctx, ".", SearchOptions{Query: "*e*"})
	must(t, err)
	for _, h := range res.Hits {
		if r.Denylist().Match(h.Path, h.Entry.IsDir()) {
			t.Fatal("a denied result:", h.Path)
		}
		if strings.HasPrefix(h.Path, "keys") || strings.HasSuffix(h.Path, "secret.yml") {
			t.Fatal("a denied result:", h.Path)
		}
	}
	res, err = r.Search(ctx, ".", SearchOptions{Query: "token"})
	must(t, err)
	sameSet(t, hitPaths(res))
	res, err = r.Search(ctx, ".", SearchOptions{Query: "*id"})
	must(t, err)
	sameSet(t, hitPaths(res))
	_, err = r.Search(ctx, "keys", SearchOptions{Query: "abc"})
	wantDenied(t, "a denied root", err)
	res, err = r.Search(BypassDenylist(ctx), ".", SearchOptions{Query: "token"})
	must(t, err)
	sameSet(t, hitPaths(res), "data/inner/token.txt")
}
