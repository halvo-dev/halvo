package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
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
	PAX  map[string]string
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
		h := &tar.Header{Name: f.Name, Mode: f.Mode, Typeflag: typ, Linkname: f.Link, PAXRecords: f.PAX}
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

// layerTar is tarBytes for an image layer: every missing parent directory
// comes before the first entry below it.
func layerTar(t *testing.T, files ...tarFile) []byte {
	t.Helper()
	var all []tarFile
	have := map[string]bool{".": true}
	for _, f := range files {
		have[path.Clean(f.Name)] = true
	}
	for _, f := range files {
		var parents []tarFile
		for d := path.Dir(path.Clean(f.Name)); !have[d]; d = path.Dir(d) {
			have[d] = true
			parents = append(parents, tarFile{Name: d + "/", Type: tar.TypeDir, Mode: 0o755})
		}
		slices.Reverse(parents)
		all = append(append(all, parents...), f)
	}
	return tarBytes(t, all)
}

func gzipBytes(data []byte) []byte { return gzipLevel(data, gzip.DefaultCompression) }

func gzipLevel(data []byte, level int) []byte {
	var b bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&b, level)
	_, _ = zw.Write(data)
	_ = zw.Close()
	return b.Bytes()
}

const testImageConfig = `{"architecture":"amd64","os":"linux","config":{"User":"65532:65532","Env":["HALVO_DEPLOYMENT=compose"],"Entrypoint":["/usr/bin/halvo"],"Cmd":["serve"]}}`

// Review F3: layers are applied in order, and a layer that does not parse is
// an error, never skipped.
func TestReadImage(t *testing.T) {
	t.Parallel()
	base := layerTar(t, tarFile{Name: "./", Type: tar.TypeDir, Mode: 0o755},
		tarFile{Name: "usr/bin/halvo", Mode: 0o755, Body: "old"}, tarFile{Name: "etc/a", Mode: 0o644, Body: "a"},
		tarFile{Name: "bin", Type: tar.TypeSymlink, Mode: 0o777, Link: "usr/bin"})
	top := layerTar(t, tarFile{Name: "./usr/bin/halvo", Mode: 0o700, Body: "new"}, tarFile{Name: "etc/b", Mode: 0o644, Body: "b"})
	p := imageArchive(t, testImageConfig, [][]byte{base, top}, nil)
	v, err := readImage(p, keepAll)
	if err != nil {
		t.Fatal(err)
	}
	if h := v.Files["/usr/bin/halvo"]; string(h.Data) != "new" || h.Mode != 0o700 || h.SHA256 != sha256Hex([]byte("new")) {
		t.Fatalf("halvo %+v", h)
	}
	paths := slices.Sorted(maps.Keys(v.Files))
	if want := []string{"/", "/bin", "/etc", "/etc/a", "/etc/b", "/usr", "/usr/bin", "/usr/bin/halvo"}; !slices.Equal(paths, want) {
		t.Fatalf("paths %q, want %q", paths, want)
	}
	if v.Files["/bin"].Link != "usr/bin" || v.Config.Config.User != "65532:65532" {
		t.Fatalf("view %+v", v)
	}
	data, err := imageFileBytes(p, "/usr/bin/halvo")
	if err != nil || string(data) != "new" {
		t.Fatalf("imageFileBytes %q %v", data, err)
	}
	// A listed top layer that cannot be read fails the whole image, so a
	// lower layer's halvo is never taken for the one Docker runs.
	for name, change := range map[string]func([]byte) []byte{
		"unreadable": func([]byte) []byte { return append([]byte{0x1f, 0x8b}, make([]byte, 64)...) },
		"truncated":  func(b []byte) []byte { return b[:len(b)/2] },
	} {
		p := imageArchive(t, testImageConfig, [][]byte{base, top}, &archiveChanges{Blob: func(i int, b []byte) []byte {
			if i == 1 {
				return change(b)
			}
			return b
		}})
		if _, err := readImage(p, keepSmall); err == nil {
			t.Errorf("%s top layer accepted", name)
		}
	}
}

// Review F1: the image comparison refuses any difference in config, file
// set, content, mode (setuid) or owner, and ignores nothing else.
func TestCompareImages(t *testing.T) {
	t.Parallel()
	files := []tarFile{{Name: "usr/bin/halvo", Mode: 0o755, Body: "h"}, {Name: "etc/x", Mode: 0o644, Body: "x"}}
	view := func(cfg string, fs []tarFile) *imageView {
		v, err := readImage(imageArchive(t, cfg, [][]byte{layerTar(t, fs...)}, nil), keepSmall)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	ref := view(testImageConfig, files)
	// The same files split over other layers compare equal.
	split, err := readImage(imageArchive(t, testImageConfig, [][]byte{layerTar(t, files[:1]...), layerTar(t, files[1:]...)}, nil), keepSmall)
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

func imageDockerfile(t *testing.T, img imageSpec) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(img.Dir), "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The runtime expectations of verify's image check match the Dockerfile, both
// base images are pinned by digest, and every file of the image comes from the
// context.
// Task: TASK-0684 AC-01
func TestImageDockerfileMatchesExpectation(t *testing.T) {
	t.Parallel()
	enc := func(v []string) string { b, _ := json.Marshal(v); return string(b) }
	pinned := regexp.MustCompile(`(?m)^ARG [A-Z]+_IMAGE=\S+:\S+@sha256:[0-9a-f]{64}$`)
	for _, img := range releaseImages {
		t.Run(img.Name, func(t *testing.T) {
			d := imageDockerfile(t, img)
			for _, want := range []string{
				"ENTRYPOINT " + enc([]string{img.binaryPath()}), "CMD " + enc(img.Cmd), "USER " + img.User, "ENV " + img.Env,
			} {
				if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(want) + `$`).MatchString(strings.ReplaceAll(d, `", "`, `","`)) {
					t.Errorf("Dockerfile lacks %q", want)
				}
			}
			if froms := regexp.MustCompile(`(?m)^FROM \$\{[A-Z]+_IMAGE\}( AS [a-z]+)?$`).FindAllString(d, -1); len(froms) != 2 || strings.Count(d, "\nFROM ") != 2 || len(pinned.FindAllString(d, -1)) != 2 {
				t.Errorf("want two base images, both pinned by digest; FROM lines %q", froms)
			}
			copied := map[string]bool{}
			for line := range strings.Lines(d) {
				f := strings.Fields(line)
				if len(f) < 4 || f[0] != "COPY" || !strings.HasPrefix(f[1], "--chmod=") {
					continue
				}
				dst := f[len(f)-1]
				for _, src := range f[2 : len(f)-1] {
					p := dst
					if strings.HasSuffix(dst, "/") {
						p += src
					}
					copied[strings.TrimPrefix(f[1], "--chmod=0")+" "+src+" "+p] = true
				}
			}
			want := map[string]bool{}
			for _, f := range img.files("src", "bins", "backup") {
				want[fmt.Sprintf("%o %s %s", f.Mode, filepath.Base(f.Src), f.Dst)] = true
			}
			if !maps.Equal(copied, want) {
				t.Errorf("copied files\n%v, want\n%v", slices.Sorted(maps.Keys(copied)), slices.Sorted(maps.Keys(want)))
			}
		})
	}
	base := regexp.MustCompile(`(?m)^ARG BASE_IMAGE=.*$`)
	if p, d := base.FindString(imageDockerfile(t, panelImage)), base.FindString(imageDockerfile(t, daemonImage)); p == "" || p != d {
		t.Errorf("the images have different bases:\n%s\n%s", p, d)
	}
}

// Docker versions differ in the mode of a directory that COPY --chmod has to
// create (28 uses 0755, 29 the given mode), and release:rebuild compares
// directory modes: every target directory must come from an earlier step,
// here the mkdir -p in /out that COPY --from copies.
func TestImageDockerfileCreatesCopyTargets(t *testing.T) {
	t.Parallel()
	for _, img := range releaseImages {
		d := imageDockerfile(t, img)
		if missing, copies := missingCopyTargets(d); copies == 0 || len(missing) > 0 {
			t.Fatalf("%s: %d COPY --chmod, target directories no earlier step creates: %q", img.Name, copies, missing)
		}
	}
	// The Dockerfile without the directory, as it was.
	old := strings.Replace(imageDockerfile(t, panelImage), " /out/usr/share/doc/halvo;", ";", 1)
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
		case len(f) == 4 && f[0] == "COPY" && strings.HasPrefix(f[1], "--from=") && f[2] == "/out/" && f[3] == "/":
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
