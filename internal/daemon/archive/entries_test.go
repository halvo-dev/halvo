//go:build linux || darwin

package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/fs"
)

type streamMember struct {
	typ  byte
	body string
}

// readStream decodes a tar.gz stream into name → member.
func readStream(t *testing.T, b []byte) (map[string]streamMember, []string) {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(b))
	must(t, err)
	tr := tar.NewReader(gz)
	out := map[string]streamMember{}
	var order []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		must(t, err)
		body, err := io.ReadAll(tr)
		must(t, err)
		if _, dup := out[h.Name]; dup {
			t.Fatal("duplicate member", h.Name)
		}
		out[h.Name] = streamMember{typ: h.Typeflag, body: string(body)}
		order = append(order, h.Name)
	}
	// The gzip trailer (CRC, size) is verified at the end of the member.
	rest, err := io.ReadAll(io.LimitReader(gz, 1<<20))
	must(t, err)
	if len(rest) != 0 {
		t.Fatal("data after the tar end")
	}
	return out, order
}

func deny(t testing.TB, e *env, patterns ...string) {
	t.Helper()
	d, err := fs.CompileDenylist(patterns)
	must(t, err)
	e.src.Set(d)
}

func entriesEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, 0)
	ctx := context.Background()
	for _, d := range []string{"world", "world/region", "plugins", "plugins/cfg"} {
		must(t, e.root.Mkdir(ctx, d, 0o700))
	}
	e.put(t, "world/level.dat", []byte("level"))
	e.put(t, "world/region/r.0.0.mca", []byte("region"))
	e.put(t, "plugins/a.jar", []byte("jar"))
	e.put(t, "plugins/cfg/secret.yml", []byte("secret"))
	e.put(t, "server.properties", []byte("motd=hi"))
	return e
}

func TestStreamEntries(t *testing.T) {
	e := entriesEnv(t)
	ctx := context.Background()
	must(t, os.Symlink("/etc/passwd", filepath.Join(e.dir, "world", "passwd")))
	must(t, os.Symlink("../plugins", filepath.Join(e.dir, "world", "plugins")))
	var buf bytes.Buffer
	res, err := StreamEntries(ctx, e.root, &buf, []string{"world", "server.properties"}, Limits{})
	must(t, err)
	got, order := readStream(t, buf.Bytes())
	want := map[string]streamMember{
		"world/":                 {tar.TypeDir, ""},
		"world/level.dat":        {tar.TypeReg, "level"},
		"world/region/":          {tar.TypeDir, ""},
		"world/region/r.0.0.mca": {tar.TypeReg, "region"},
		"server.properties":      {tar.TypeReg, "motd=hi"},
	}
	for name, m := range want {
		if got[name] != m {
			t.Fatalf("%s: %+v", name, got[name])
		}
	}
	skipped := got[SkippedMember]
	if !strings.Contains(skipped.body, "symbolic link (not followed)\tworld/passwd") || !strings.Contains(skipped.body, "world/plugins") || !strings.HasPrefix(skipped.body, "Halvo left 2 entries out") {
		t.Fatalf("skipped list: %q", skipped.body)
	}
	if order[len(order)-1] != SkippedMember || len(got) != len(want)+1 {
		t.Fatal(order)
	}
	if res.Entries != 5 || res.Skipped != 2 || res.Bytes != int64(len("level")+len("region")+len("motd=hi")) || res.Truncated {
		t.Fatalf("%+v", res)
	}
	// Nothing to skip: no trailer member at all.
	buf.Reset()
	_, err = StreamEntries(ctx, e.root, &buf, []string{"plugins/a.jar"}, Limits{})
	must(t, err)
	got, _ = readStream(t, buf.Bytes())
	if len(got) != 1 || got["a.jar"].body != "jar" {
		t.Fatal(got)
	}
}

// No archive and no transfer stream has the content behind a link that a client
// made over SFTP: archives leave the link out, the stream has it as a link.
//
// AC: SPEC-0003 AC-50
// Task: TASK-0755 AC-01
func TestAttackArchivesFollowNoLink(t *testing.T) {
	e := entriesEnv(t)
	ctx := context.Background()
	must(t, e.root.Symlink(ctx, "/plugins", "world/folder"))
	must(t, e.root.Symlink(ctx, "/server.properties", "world/file"))
	stream, _ := streamOf(t, e.root, fs.RestoreLimits{})
	for _, f := range []Format{FormatZip, FormatTarGzip} {
		tree, res := e.roundTrip(t, []string{"world"}, "world."+string(f), f)
		if keys(tree) != "world\nworld/level.dat\nworld/region\nworld/region/r.0.0.mca" || res.Skipped != 2 {
			t.Errorf("%s: %+v\n%s", f, res, keys(tree))
		}
	}
	var buf bytes.Buffer
	res, err := StreamEntries(ctx, e.root, &buf, []string{"world"}, Limits{})
	must(t, err)
	if got, order := readStream(t, buf.Bytes()); res.Skipped != 2 || len(got) != 5 || got[SkippedMember].body == "" {
		t.Errorf("download: %+v %v", res, order)
	}
	links := map[string]string{}
	tarData, _ := unpack(t, stream)
	for tr := tar.NewReader(bytes.NewReader(tarData)); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		must(t, err)
		if strings.HasPrefix(h.Name, "world/f") {
			links[h.Name] = string(h.Typeflag) + h.Linkname
		}
	}
	if want := map[string]string{"world/folder": "2../plugins", "world/file": "2../server.properties"}; !maps.Equal(links, want) {
		t.Errorf("transfer stream: %v, want %v", links, want)
	}
}

func TestStreamEntriesSelection(t *testing.T) {
	e := entriesEnv(t)
	ctx := context.Background()
	e.put(t, SkippedMember, []byte("x"))
	many := make([]string, maxInputs+1)
	for i := range many {
		many[i] = "server.properties"
	}
	for name, c := range map[string]struct {
		paths []string
		want  error
	}{
		"none":         {nil, ErrInvalid},
		"too many":     {many, ErrLimit},
		"invalid":      {[]string{"../x"}, ErrInvalid},
		"same base":    {[]string{"world/level.dat", "level.dat"}, ErrInvalid},
		"overlap":      {[]string{"world", "world/region"}, ErrInvalid},
		"reserved":     {[]string{SkippedMember}, ErrInvalid},
		"missing":      {[]string{"nope"}, fs.ErrNotFound},
		"invalid root": {[]string{"."}, ErrInvalid},
	} {
		var buf bytes.Buffer
		if _, err := StreamEntries(ctx, e.root, &buf, c.paths, Limits{}); !errors.Is(err, c.want) {
			t.Fatalf("%s: %v", name, err)
		}
		if buf.Len() != 0 {
			t.Fatalf("%s: wrote %d bytes before refusing", name, buf.Len())
		}
	}
	if _, err := StreamEntries(ctx, nil, io.Discard, []string{"world"}, Limits{}); !errors.Is(err, fs.ErrInvalidArgument) {
		t.Fatal(err)
	}
}

func TestStreamEntriesTruncated(t *testing.T) {
	e := entriesEnv(t)
	ctx := context.Background()
	var buf bytes.Buffer
	res, err := StreamEntries(ctx, e.root, &buf, []string{"world"}, Limits{MaxEntries: 2})
	must(t, err)
	got, order := readStream(t, buf.Bytes())
	if !res.Truncated || res.Entries != 2 || order[len(order)-1] != TruncatedMember || !strings.Contains(got[TruncatedMember].body, "truncated") {
		t.Fatalf("%+v %q", res, order)
	}
	buf.Reset()
	// Selected paths stream in order: the first fits the byte bound, the
	// second does not.
	res, err = StreamEntries(ctx, e.root, &buf, []string{"server.properties", "plugins/a.jar"}, Limits{MaxTotalBytes: int64(len("motd=hi"))})
	must(t, err)
	got, _ = readStream(t, buf.Bytes())
	if !res.Truncated || got["server.properties"].body != "motd=hi" {
		t.Fatalf("%+v %v", res, got)
	}
	if _, ok := got["a.jar"]; ok {
		t.Fatal("a file beyond the byte bound was streamed")
	}
	if _, ok := got[TruncatedMember]; !ok {
		t.Fatal("no truncation member")
	}
}

func TestStreamEntriesCanceled(t *testing.T) {
	e := entriesEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := StreamEntries(ctx, e.root, io.Discard, []string{"world"}, Limits{}); err == nil {
		t.Fatal("a canceled stream succeeded")
	}
	failing := writerFunc(func([]byte) (int, error) { return 0, errors.New("peer gone") })
	if _, err := StreamEntries(context.Background(), e.root, failing, []string{"world"}, Limits{}); err == nil {
		t.Fatal("a failed write succeeded")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// TestAttackDenylistArchive: archive source members, extract targets and
// stream entries go through the denylist (SPEC-0014 D15, AC-03; T-R02).
// AC: SPEC-0014 AC-03
func TestAttackDenylistArchive(t *testing.T) {
	ctx := context.Background()
	t.Run("compress member", func(t *testing.T) {
		e := entriesEnv(t)
		deny(t, e, "secret.yml")
		_, err := Compress(ctx, e.root, []string{"plugins"}, "p.zip", FormatZip, Limits{}, nil)
		if !errors.Is(err, fs.ErrDenied) {
			t.Fatal(err)
		}
		_, err = Compress(ctx, e.root, []string{"plugins/cfg/secret.yml"}, "p.zip", FormatTarGzip, Limits{}, nil)
		if !errors.Is(err, fs.ErrDenied) {
			t.Fatal(err)
		}
		if _, err := e.root.Lstat(ctx, "p.zip"); !errors.Is(err, fs.ErrNotFound) {
			t.Fatal("a refused compress published", err)
		}
		_, err = Compress(BypassedCtx(ctx), e.root, []string{"plugins"}, "p.zip", FormatZip, Limits{}, nil)
		must(t, err)
	})
	t.Run("compress denied directory", func(t *testing.T) {
		e := entriesEnv(t)
		deny(t, e, "cfg/")
		if _, err := Compress(ctx, e.root, []string{"plugins"}, "p.tar.gz", FormatTarGzip, Limits{}, nil); !errors.Is(err, fs.ErrDenied) {
			t.Fatal(err)
		}
	})
	t.Run("compress destination", func(t *testing.T) {
		e := entriesEnv(t)
		deny(t, e, "*.zip")
		if _, err := Compress(ctx, e.root, []string{"world"}, "w.zip", FormatZip, Limits{}, nil); !errors.Is(err, fs.ErrDenied) {
			t.Fatal(err)
		}
	})
	t.Run("extract target", func(t *testing.T) {
		e := newEnv(t, 0)
		e.put(t, "in.tar", makeTar(t, tarEntry{hdr: tar.Header{Name: "plugins/", Typeflag: tar.TypeDir}}, tarEntry{hdr: tar.Header{Name: "plugins/evil.jar"}, data: "x"}))
		for i, patterns := range [][]string{{"evil.jar"}, {"/out/plugins/*.jar"}, {"/out/plugins/"}} {
			deny(t, e, patterns...)
			staging, err := e.root.CreateStaging(ctx, "extract-deny-"+string(rune('a'+i)))
			must(t, err)
			if _, err = Extract(ctx, e.root, "in.tar", "out", staging, Limits{}, nil); !errors.Is(err, fs.ErrDenied) {
				t.Fatal(patterns, err)
			}
			e.cleanup(t, staging)
			if _, err := e.root.Lstat(ctx, "out"); !errors.Is(err, fs.ErrNotFound) {
				t.Fatal("a refused extract published", err)
			}
		}
		// The anchored pattern names out/plugins, not other/plugins.
		deny(t, e, "/out/plugins/*.jar")
		staging, err := e.root.CreateStaging(ctx, "extract-allowed")
		must(t, err)
		_, err = Extract(ctx, e.root, "in.tar", "other", staging, Limits{}, nil)
		must(t, err)
	})
	t.Run("extract into a denied directory", func(t *testing.T) {
		e := newEnv(t, 0)
		deny(t, e, "/locked/")
		e.put(t, "in.zip", makeZip(t, zipEntry{name: "a.txt", data: "a"}))
		staging, err := e.root.CreateStaging(ctx, "extract-locked")
		must(t, err)
		if _, err = Extract(ctx, e.root, "in.zip", "locked", staging, Limits{}, nil); !errors.Is(err, fs.ErrDenied) {
			t.Fatal(err)
		}
		e.cleanup(t, staging)
	})
	t.Run("extract source", func(t *testing.T) {
		e := newEnv(t, 0)
		e.put(t, "in.zip", makeZip(t, zipEntry{name: "a.txt", data: "a"}))
		deny(t, e, "*.zip")
		staging, err := e.root.CreateStaging(ctx, "extract-src")
		must(t, err)
		if _, err = Extract(ctx, e.root, "in.zip", "out", staging, Limits{}, nil); !errors.Is(err, fs.ErrDenied) {
			t.Fatal(err)
		}
		e.cleanup(t, staging)
	})
	t.Run("stream entries", func(t *testing.T) {
		e := entriesEnv(t)
		deny(t, e, "secret.yml", "/world/")
		var buf bytes.Buffer
		_, err := StreamEntries(ctx, e.root, &buf, []string{"world"}, Limits{})
		if !errors.Is(err, fs.ErrDenied) || buf.Len() != 0 {
			t.Fatal("a denied selection streamed:", err, buf.Len())
		}
		res, err := StreamEntries(ctx, e.root, &buf, []string{"plugins"}, Limits{})
		must(t, err)
		got, _ := readStream(t, buf.Bytes())
		if _, ok := got["plugins/cfg/secret.yml"]; ok {
			t.Fatal("a denied file was streamed")
		}
		if got["plugins/a.jar"].body != "jar" || res.Skipped != 1 || !strings.Contains(got[SkippedMember].body, "denied by the file denylist\tplugins/cfg/secret.yml") {
			t.Fatalf("%+v %q", res, got[SkippedMember].body)
		}
		buf.Reset()
		_, err = StreamEntries(BypassedCtx(ctx), e.root, &buf, []string{"plugins"}, Limits{})
		must(t, err)
		got, _ = readStream(t, buf.Bytes())
		if got["plugins/cfg/secret.yml"].body != "secret" {
			t.Fatal("the bypass did not apply")
		}
	})
}

// TestDenylistLiveSwapStream: the next entry of a running stream uses the
// swapped list (D16). The first write to w is the gzip header, emitted
// while the first member ("world/") is written; every later entry is
// checked against the swapped list.
func TestDenylistLiveSwapStream(t *testing.T) {
	e := entriesEnv(t)
	ctx := context.Background()
	d, err := fs.CompileDenylist([]string{"r.0.0.mca"})
	must(t, err)
	var buf bytes.Buffer
	swapped := false
	w := writerFunc(func(p []byte) (int, error) {
		if !swapped {
			swapped = true
			e.src.Set(d)
		}
		return buf.Write(p)
	})
	res, err := StreamEntries(ctx, e.root, w, []string{"world"}, Limits{})
	must(t, err)
	got, _ := readStream(t, buf.Bytes())
	if _, ok := got["world/region/r.0.0.mca"]; ok || got["world/level.dat"].body != "level" || res.Skipped != 1 {
		t.Fatalf("%+v %v", res, got)
	}
}

// BypassedCtx is the File API's context for a request with a verified dlb
// claim (SPEC-0014 D36).
func BypassedCtx(ctx context.Context) context.Context { return fs.BypassDenylist(ctx) }
