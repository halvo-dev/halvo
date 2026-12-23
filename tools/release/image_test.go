package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type tarFile struct {
	Name string
	Mode int64
	Body string
	Type byte
	Link string
}

func tarBytes(t *testing.T, files []tarFile) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range files {
		typ := f.Type
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: f.Name, Mode: f.Mode, Typeflag: typ, Linkname: f.Link}
		if typ == tar.TypeReg {
			h.Size = int64(len(f.Body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(f.Body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func gzipBytes(data []byte) []byte {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	_, _ = zw.Write(data)
	_ = zw.Close()
	return b.Bytes()
}

const testImageConfig = `{"architecture":"amd64","os":"linux","config":{"User":"65532:65532","Env":["HALVO_DEPLOYMENT=compose"],"Entrypoint":["/usr/bin/halvo"],"Cmd":["serve"]}}`

// imageArchive writes a `docker save`-style archive with the given layer
// blobs (listed in order), config and extra unlisted blobs.
func imageArchive(t *testing.T, config string, layers [][]byte, extra map[string][]byte) string {
	t.Helper()
	var names []string
	var files []tarFile
	for i, l := range layers {
		n := "blobs/sha256/layer" + string(rune('a'+i))
		names = append(names, n)
		files = append(files, tarFile{Name: n, Mode: 0o444, Body: string(l)})
	}
	files = append(files, tarFile{Name: "blobs/sha256/config", Mode: 0o444, Body: config})
	for n, b := range extra {
		files = append(files, tarFile{Name: n, Mode: 0o444, Body: string(b)})
	}
	man, _ := json.Marshal([]map[string]any{{"Config": "blobs/sha256/config", "Layers": names}})
	files = append(files, tarFile{Name: "manifest.json", Mode: 0o644, Body: string(man)},
		tarFile{Name: "index.json", Mode: 0o644, Body: `{"manifests":[{"digest":"sha256:feed"}]}`})
	p := filepath.Join(t.TempDir(), "image.tar")
	if err := os.WriteFile(p, tarBytes(t, files), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Review F3: layers are applied in order with whiteouts, compressed
// layers are read, unlisted blobs are ignored, and a listed layer that does
// not parse is an error, never skipped.
func TestReadImage(t *testing.T) {
	base := tarBytes(t, []tarFile{
		{Name: "usr/", Type: tar.TypeDir, Mode: 0o755}, {Name: "usr/bin/", Type: tar.TypeDir, Mode: 0o755},
		{Name: "usr/bin/halvo", Mode: 0o755, Body: "old"}, {Name: "usr/bin/tool", Mode: 0o755, Body: "t"},
		{Name: "etc/", Type: tar.TypeDir, Mode: 0o755}, {Name: "etc/a", Mode: 0o644, Body: "a"},
	})
	top := gzipBytes(tarBytes(t, []tarFile{
		{Name: "usr/bin/halvo", Mode: 0o755, Body: "new"}, {Name: "usr/bin/.wh.tool", Mode: 0o644},
		{Name: "etc/.wh..wh..opq", Mode: 0o644}, {Name: "etc/b", Mode: 0o644, Body: "b"},
		{Name: "usr/bin/halvo-link", Type: tar.TypeLink, Link: "usr/bin/halvo"},
	}))
	p := imageArchive(t, testImageConfig, [][]byte{base, top}, map[string][]byte{"blobs/sha256/unlisted": []byte("not a tar")})
	v, err := readImage(p, keepAll)
	if err != nil {
		t.Fatal(err)
	}
	if string(v.Files["/usr/bin/halvo"].Data) != "new" || v.Files["/usr/bin/halvo-link"].SHA256 != v.Files["/usr/bin/halvo"].SHA256 {
		t.Fatalf("halvo %+v", v.Files["/usr/bin/halvo"])
	}
	for _, gone := range []string{"/usr/bin/tool", "/etc/a"} {
		if _, ok := v.Files[gone]; ok {
			t.Errorf("%s survived its whiteout", gone)
		}
	}
	if _, ok := v.Files["/etc/b"]; !ok || v.ManifestDigest != "sha256:feed" || v.Config.Config.User != "65532:65532" {
		t.Fatalf("view %+v", v)
	}
	data, err := imageFileBytes(p, "/usr/bin/halvo")
	if err != nil || string(data) != "new" {
		t.Fatalf("imageFileBytes %q %v", data, err)
	}
	// A listed top layer that cannot be read fails the whole image, so a
	// lower layer's halvo is never taken for the one Docker runs.
	broken := imageArchive(t, testImageConfig, [][]byte{base, append([]byte{0x1f, 0x8b}, bytes.Repeat([]byte{0}, 64)...)}, nil)
	if _, err := readImage(broken, keepSmall); err == nil {
		t.Fatal("unreadable top layer accepted")
	}
	truncated := imageArchive(t, testImageConfig, [][]byte{base, top[:len(top)/2]}, nil)
	if _, err := readImage(truncated, keepSmall); err == nil {
		t.Fatal("truncated top layer accepted")
	}
}

// Review F1: the image comparison refuses any difference in config, file
// set, content, mode (setuid) or owner, and ignores nothing else.
func TestCompareImages(t *testing.T) {
	files := []tarFile{{Name: "usr/bin/halvo", Mode: 0o755, Body: "h"}, {Name: "etc/x", Mode: 0o644, Body: "x"}}
	view := func(cfg string, fs []tarFile) *imageView {
		v, err := readImage(imageArchive(t, cfg, [][]byte{tarBytes(t, fs)}, nil), keepSmall)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	ref := view(testImageConfig, files)
	// The same files split over other layers compare equal.
	split, err := readImage(imageArchive(t, testImageConfig, [][]byte{tarBytes(t, files[:1]), gzipBytes(tarBytes(t, files[1:]))}, nil), keepSmall)
	if err != nil {
		t.Fatal(err)
	}
	if err := compareImages(ref, split); err != nil {
		t.Fatalf("equal images refused: %v", err)
	}
	for name, other := range map[string]*imageView{
		"extra file":  view(testImageConfig, append(slices.Clone(files), tarFile{Name: "usr/bin/sh", Mode: 0o755, Body: "sh"})),
		"content":     view(testImageConfig, []tarFile{{Name: "usr/bin/halvo", Mode: 0o755, Body: "evil"}, files[1]}),
		"setuid":      view(testImageConfig, []tarFile{{Name: "usr/bin/halvo", Mode: 0o4755, Body: "h"}, files[1]}),
		"missing":     view(testImageConfig, files[:1]),
		"config":      view(strings.Replace(testImageConfig, `"serve"`, `"serve","--dev"`, 1), files),
		"environment": view(strings.Replace(testImageConfig, `HALVO_DEPLOYMENT=compose`, `HALVO_DEPLOYMENT=native`, 1), files),
	} {
		t.Run(name, func(t *testing.T) {
			if err := compareImages(other, ref); err == nil {
				t.Fatal("difference accepted")
			}
		})
	}
}

// The runtime expectations of verify's image check match the Dockerfile.
func TestImageDockerfileMatchesExpectation(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot, "packaging", "image", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	d := string(data)
	enc := func(v []string) string { b, _ := json.Marshal(v); return string(b) }
	for _, want := range []string{
		"ENTRYPOINT " + enc(imageEntrypoint), "CMD " + enc(imageCmd), "USER " + imageUser, "ENV " + imageEnv,
	} {
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(want) + `$`).MatchString(strings.ReplaceAll(d, `", "`, `","`)) {
			t.Errorf("Dockerfile lacks %q", want)
		}
	}
}

// Docker versions differ in the mode of a directory that COPY --chmod has to
// create (28 uses 0755, 29 the given mode), and release:rebuild compares
// directory modes: every target directory must come from an earlier step,
// here the mkdir -p in /out that COPY --from=pg copies.
func TestImageDockerfileCreatesCopyTargets(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot, "packaging", "image", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if missing, copies := missingCopyTargets(string(data)); copies == 0 || len(missing) > 0 {
		t.Fatalf("%d COPY --chmod, target directories no earlier step creates: %q", copies, missing)
	}
	// The Dockerfile without the directory, as it was.
	old := strings.Replace(string(data), " /out/usr/share/doc/halvo;", ";", 1)
	if missing, _ := missingCopyTargets(old); !slices.Equal(missing, []string{"/usr/share/doc/halvo", "/usr/share/doc/halvo"}) {
		t.Fatalf("missing directory not found: %q", missing)
	}
}

// missingCopyTargets returns the target directories of the COPY --chmod
// steps of a Dockerfile that no earlier step creates, and how many such
// steps there are.
func missingCopyTargets(dockerfile string) (missing []string, copies int) {
	staged, created := map[string]bool{}, map[string]bool{"/": true}
	for line := range strings.Lines(dockerfile) {
		f := strings.Fields(line)
		switch {
		case len(f) > 2 && f[0] == "mkdir" && f[1] == "-p":
			for _, d := range f[2:] {
				d, ok := strings.CutPrefix(strings.TrimSuffix(d, ";"), "/out/")
				for p := "/" + d; ok && p != "/"; p = path.Dir(p) {
					staged[p] = true
				}
			}
		case slices.Equal(f, []string{"COPY", "--from=pg", "/out/", "/"}):
			maps.Copy(created, staged)
		case len(f) > 2 && f[0] == "COPY" && strings.Contains(line, "--chmod"):
			copies++
			dir := path.Dir(f[len(f)-1]) // of the file, or the directory itself for "dir/"
			if !created[dir] {
				missing = append(missing, dir)
			}
		}
	}
	return missing, copies
}
