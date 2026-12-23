package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/shared/release"
)

// archiveImage builds the blobs of a `docker save` archive. The hooks of
// archiveChanges get it to add blobs of their own.
type archiveImage struct {
	t     *testing.T
	blobs []tarFile
}

type object = map[string]any

// add stores data as a blob and returns its descriptor.
func (a *archiveImage) add(mediaType string, data []byte) object {
	d := sha256Hex(data)
	name := "blobs/sha256/" + d
	if !slices.ContainsFunc(a.blobs, func(f tarFile) bool { return f.Name == name }) {
		a.blobs = append(a.blobs, tarFile{Name: name, Mode: 0o444, Body: string(data)})
	}
	return object{"mediaType": mediaType, "digest": "sha256:" + d, "size": len(data)}
}

func (a *archiveImage) addJSON(mediaType string, v any) object {
	a.t.Helper()
	return a.add(mediaType, marshal(a.t, v))
}

func marshal(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// archiveChanges change one document of the archive before it is stored, so
// every digest above it fits, and at the end the tar entries themselves.
type archiveChanges struct {
	Config      func(object)
	Manifest    func(*archiveImage, object)
	Attestation func(*archiveImage, object)
	Nested      func(*archiveImage, object)
	Index       func(*archiveImage, object)
	Docker      func(object) // the entry of manifest.json
	Files       func([]tarFile) []tarFile
}

// imageArchive writes an archive as `docker save` does with the containerd
// image store: index.json names the image index BuildKit wrote, that names
// the platform manifest and its attestation, and manifest.json describes the
// same image in Docker's older format. The layers are listed in order; the
// config gets their diff IDs unless it has some.
func imageArchive(t *testing.T, config string, layers [][]byte, c *archiveChanges) string {
	t.Helper()
	if c == nil {
		c = &archiveChanges{}
	}
	a := &archiveImage{t: t}
	var diffIDs []any
	var layerDescs []any
	var names []any
	for _, l := range layers {
		mediaType, diff := "application/vnd.oci.image.layer.v1.tar", l
		if bytes.HasPrefix(l, []byte{0x1f, 0x8b}) {
			mediaType += "+gzip"
			if zr, err := gzip.NewReader(bytes.NewReader(l)); err == nil {
				diff, _ = io.ReadAll(zr) // broken layers get any diff ID
			}
		}
		d := a.add(mediaType, l)
		layerDescs = append(layerDescs, d)
		names = append(names, blobPath(d))
		diffIDs = append(diffIDs, "sha256:"+sha256Hex(diff))
	}
	var cfg object
	if err := json.Unmarshal([]byte(config), &cfg); err != nil {
		t.Fatal(err)
	}
	platform := object{"architecture": cfg["architecture"], "os": cfg["os"]}
	if cfg["rootfs"] == nil {
		cfg["rootfs"] = object{"type": "layers", "diff_ids": diffIDs}
		config = string(marshal(t, cfg))
	}
	if c.Config != nil {
		c.Config(cfg)
		config = string(marshal(t, cfg))
	}
	configDesc := a.add("application/vnd.oci.image.config.v1+json", []byte(config))
	manifest := object{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": configDesc, "layers": layerDescs,
	}
	if c.Manifest != nil {
		c.Manifest(a, manifest)
	}
	image := a.addJSON("application/vnd.oci.image.manifest.v1+json", manifest)
	image["platform"] = platform
	attestation := object{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": a.addJSON("application/vnd.oci.image.config.v1+json", object{"architecture": "unknown", "os": "unknown"}),
		"layers": []any{a.addJSON("application/vnd.in-toto+json", object{"_type": "https://in-toto.io/Statement/v0.1"})},
	}
	if c.Attestation != nil {
		c.Attestation(a, attestation)
	}
	att := a.addJSON("application/vnd.oci.image.manifest.v1+json", attestation)
	att["platform"] = object{"architecture": "unknown", "os": "unknown"}
	att["annotations"] = object{"vnd.docker.reference.digest": image["digest"], "vnd.docker.reference.type": "attestation-manifest"}
	nested := object{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": []any{image, att}}
	if c.Nested != nil {
		c.Nested(a, nested)
	}
	root := a.addJSON("application/vnd.oci.image.index.v1+json", nested)
	root["annotations"] = object{"io.containerd.image.name": "docker.io/library/halvo-panel:test"}
	index := object{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": []any{root}}
	if c.Index != nil {
		c.Index(a, index)
	}
	docker := object{"Config": blobPath(configDesc), "RepoTags": []any{"halvo-panel:test"}, "Layers": names}
	if c.Docker != nil {
		c.Docker(docker)
	}
	indexJSON, dockerJSON := string(marshal(t, index)), string(marshal(t, []any{docker}))
	a.prune(indexJSON + dockerJSON)
	files := append([]tarFile{{Name: "blobs/", Type: tar.TypeDir, Mode: 0o755}, {Name: "blobs/sha256/", Type: tar.TypeDir, Mode: 0o755}}, a.blobs...)
	files = append(files,
		tarFile{Name: "index.json", Mode: 0o644, Body: indexJSON},
		tarFile{Name: "manifest.json", Mode: 0o644, Body: dockerJSON},
		tarFile{Name: "oci-layout", Mode: 0o444, Body: `{"imageLayoutVersion":"1.0.0"}`})
	if c.Files != nil {
		files = c.Files(files)
	}
	p := filepath.Join(t.TempDir(), "image.tar")
	if err := os.WriteFile(p, tarBytes(t, files), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// prune removes the blobs a hook replaced: those neither top nor a remaining
// blob names.
func (a *archiveImage) prune(top string) {
	for n := -1; n != len(a.blobs); {
		n = len(a.blobs)
		a.blobs = slices.DeleteFunc(slices.Clone(a.blobs), func(f tarFile) bool {
			digest := strings.TrimPrefix(f.Name, "blobs/sha256/")
			return !strings.Contains(top, digest) && !slices.ContainsFunc(a.blobs, func(o tarFile) bool { return strings.Contains(o.Body, digest) })
		})
	}
}

func blobPath(desc object) string {
	return "blobs/sha256/" + strings.TrimPrefix(desc["digest"].(string), "sha256:")
}

// secondImage adds an image of the same layers that starts another command
// and returns the descriptor of its manifest.
func secondImage(a *archiveImage) object {
	a.t.Helper()
	var manifest object
	for _, f := range a.blobs { // the platform manifest comes first
		if strings.Contains(f.Body, `"config":{"digest"`) && strings.Contains(f.Body, "image.layer.v1") {
			if err := json.Unmarshal([]byte(f.Body), &manifest); err != nil {
				a.t.Fatal(err)
			}
			break
		}
	}
	name := blobPath(manifest["config"].(object))
	i := slices.IndexFunc(a.blobs, func(f tarFile) bool { return f.Name == name })
	config := strings.Replace(a.blobs[i].Body, `"serve"`, `"evil"`, 1)
	manifest["config"] = a.add("application/vnd.oci.image.config.v1+json", []byte(config))
	d := a.addJSON("application/vnd.oci.image.manifest.v1+json", manifest)
	d["platform"] = object{"architecture": "amd64", "os": "linux"}
	return d
}

// secondImageArchive is the attack a review reproduced: manifest.json, which
// syft and older Docker versions read, describes the good image, and
// index.json, which docker load and the registry digest follow, another one.
func secondImageArchive(t *testing.T, config string, layers [][]byte) string {
	t.Helper()
	return imageArchive(t, config, layers, &archiveChanges{Index: func(a *archiveImage, o object) { o["manifests"] = []any{secondImage(a)} }})
}

func entries(o object) []any { return o["manifests"].([]any) }

func entry(o object, i int) object { return entries(o)[i].(object) }

// docker load runs and docker push publishes the image index.json leads to.
// The tool checks exactly this image or refuses the archive.
func TestReadImageFollowsIndex(t *testing.T) {
	plain := tarBytes(t, []tarFile{{Name: "usr/bin/halvo", Mode: 0o755, Body: "h"}})
	layers := [][]byte{plain, gzipBytes(tarBytes(t, []tarFile{{Name: "etc/x", Mode: 0o644, Body: "x"}}))}

	var rootDigest string
	good := imageArchive(t, testImageConfig, layers, &archiveChanges{Index: func(_ *archiveImage, o object) { rootDigest = entry(o, 0)["digest"].(string) }})
	v, err := readImage(good, keepSmall)
	if err != nil {
		t.Fatal(err)
	}
	if v.ManifestDigest != rootDigest || !slices.Equal(v.Config.Config.Cmd, []string{"serve"}) || len(v.Files) != 2 {
		t.Fatalf("view %+v", v)
	}
	var out bytes.Buffer
	if err := runDigest([]string{"-file", good}, &out); err != nil || out.String() != rootDigest+"\n" {
		t.Fatalf("digest %q %v, want %s", out.String(), err, rootDigest)
	}

	const manifestType, indexType = "application/vnd.oci.image.manifest.v1+json", "application/vnd.oci.image.index.v1+json"
	addFile := func(f tarFile) func([]tarFile) []tarFile {
		return func(l []tarFile) []tarFile { return append(l, f) }
	}
	// edit changes the first file whose name has the prefix.
	edit := func(prefix string, change func(*tarFile)) func([]tarFile) []tarFile {
		return func(l []tarFile) []tarFile {
			change(&l[slices.IndexFunc(l, func(f tarFile) bool { return f.Type == 0 && strings.HasPrefix(f.Name, prefix) })])
			return l
		}
	}
	drop := func(name string) func([]tarFile) []tarFile {
		return func(l []tarFile) []tarFile {
			return slices.DeleteFunc(l, func(f tarFile) bool { return f.Name == name })
		}
	}
	swap := func(l []any) { l[0], l[1] = l[1], l[0] }
	for _, tc := range []struct {
		name string
		c    archiveChanges
		want string // "": accepted
	}{
		{"newer attestation form", archiveChanges{Attestation: func(a *archiveImage, o object) {
			o["artifactType"] = "application/vnd.docker.attestation.manifest.v1+json"
			o["config"] = a.add("application/vnd.oci.empty.v1+json", []byte("{}"))
		}}, ""},
		{"image without attestation", archiveChanges{Nested: func(_ *archiveImage, o object) { o["manifests"] = entries(o)[:1] }}, ""},
		{"manifest directly in index.json", archiveChanges{Index: func(a *archiveImage, o object) {
			var nested object
			i := slices.IndexFunc(a.blobs, func(f tarFile) bool { return f.Name == blobPath(entry(o, 0)) })
			if err := json.Unmarshal([]byte(a.blobs[i].Body), &nested); err != nil {
				t.Fatal(err)
			}
			d := entry(nested, 0)
			delete(d, "platform")
			o["manifests"] = []any{d}
		}}, ""},
		{"index.json names another image", archiveChanges{Index: func(a *archiveImage, o object) { o["manifests"] = []any{secondImage(a)} }}, "manifest.json"},
		{"index.json names two images", archiveChanges{Index: func(a *archiveImage, o object) { o["manifests"] = append(entries(o), secondImage(a)) }}, "index.json names 2 images"},
		{"index.json names no image", archiveChanges{Index: func(_ *archiveImage, o object) { o["manifests"] = []any{} }}, "index.json names 0 images"},
		{"second image in the image index", archiveChanges{Nested: func(a *archiveImage, o object) { o["manifests"] = append(entries(o), secondImage(a)) }}, "2 images"},
		{"extra platform in the image index", archiveChanges{Nested: func(a *archiveImage, o object) {
			d := secondImage(a)
			d["platform"] = object{"architecture": "arm64", "os": "linux"}
			o["manifests"] = append(entries(o), d)
		}}, "2 images"},
		{"index inside the image index", archiveChanges{Nested: func(a *archiveImage, o object) {
			d := a.addJSON(indexType, object{"schemaVersion": 2, "mediaType": indexType, "manifests": entries(o)[:1]})
			d["platform"] = entry(o, 0)["platform"]
			o["manifests"] = []any{d, entries(o)[1]}
		}}, "media type"},
		{"wrong architecture", archiveChanges{Nested: func(_ *archiveImage, o object) {
			entry(o, 0)["platform"] = object{"architecture": "arm64", "os": "linux"}
		}}, "platform"},
		{"wrong os", archiveChanges{Nested: func(_ *archiveImage, o object) {
			entry(o, 0)["platform"] = object{"architecture": "amd64", "os": "windows"}
		}}, "platform"},
		{"architecture variant", archiveChanges{Nested: func(_ *archiveImage, o object) {
			entry(o, 0)["platform"] = object{"architecture": "amd64", "os": "linux", "variant": "v4"}
		}}, "platform"},
		{"no platform", archiveChanges{Nested: func(_ *archiveImage, o object) { delete(entry(o, 0), "platform") }}, "platform"},
		{"two attestations", archiveChanges{Nested: func(_ *archiveImage, o object) { o["manifests"] = append(entries(o), entries(o)[1]) }}, "attestation"},
		{"attestation of another image", archiveChanges{Nested: func(_ *archiveImage, o object) {
			entry(o, 1)["annotations"].(object)["vnd.docker.reference.digest"] = "sha256:" + strings.Repeat("ab", 32)
		}}, "attestation"},
		{"attestation with a real platform", archiveChanges{Nested: func(_ *archiveImage, o object) {
			entry(o, 1)["platform"] = object{"architecture": "amd64", "os": "linux"}
		}}, "attestation"},
		{"image as attestation", archiveChanges{Nested: func(a *archiveImage, o object) {
			d := secondImage(a)
			d["platform"], d["annotations"] = entry(o, 1)["platform"], entry(o, 1)["annotations"]
			o["manifests"] = []any{entries(o)[0], d}
		}}, "attestation"},
		{"attestation subject", archiveChanges{Attestation: func(a *archiveImage, o object) {
			o["subject"] = a.add(manifestType, []byte("{}"))
		}}, "attestation"},
		{"layer order in the manifest", archiveChanges{Manifest: func(_ *archiveImage, o object) { swap(o["layers"].([]any)) }}, "manifest.json"},
		{"layer order in manifest.json", archiveChanges{Docker: func(o object) { swap(o["Layers"].([]any)) }}, "manifest.json"},
		{"layer missing in manifest.json", archiveChanges{Docker: func(o object) { o["Layers"] = o["Layers"].([]any)[:1] }}, "manifest.json"},
		{"config member in another case", archiveChanges{Config: func(o object) { o["config"].(object)["user"] = "0:0" }}, "case"},
		{"diff IDs", archiveChanges{Config: func(o object) { swap(o["rootfs"].(object)["diff_ids"].([]any)) }}, "diff IDs"},
		{"layer media type", archiveChanges{Manifest: func(_ *archiveImage, o object) {
			o["layers"].([]any)[1].(object)["mediaType"] = "application/vnd.oci.image.layer.v1.tar"
		}}, "media type"},
		{"manifest that is also an index", archiveChanges{Manifest: func(_ *archiveImage, o object) { o["manifests"] = []any{} }}, "both"},
		{"descriptor size", archiveChanges{Manifest: func(_ *archiveImage, o object) { o["layers"].([]any)[0].(object)["size"] = len(plain) + 1 }}, "size"},
		{"descriptor digest", archiveChanges{Manifest: func(_ *archiveImage, o object) {
			o["layers"].([]any)[0].(object)["digest"] = "sha256:" + strings.Repeat("ab", 32)
		}}, "missing"},
		{"layer content", archiveChanges{Files: edit("blobs/sha256/", func(f *tarFile) { f.Body = f.Body[:512] + "x" + f.Body[513:] })}, "does not match its name"},
		{"duplicate index.json", archiveChanges{Files: func(l []tarFile) []tarFile {
			return append(l, l[slices.IndexFunc(l, func(f tarFile) bool { return f.Name == "index.json" })])
		}}, "duplicate entry index.json"},
		{"duplicate blob", archiveChanges{Files: func(l []tarFile) []tarFile { return append(l, l[2]) }}, "duplicate entry blobs/sha256/"},
		{"index.json under a second spelling", archiveChanges{Files: addFile(tarFile{Name: "./index.json", Mode: 0o644, Body: "{}"})}, "unexpected entry"},
		{"symlink", archiveChanges{Files: addFile(tarFile{Name: "blobs/sha256/" + strings.Repeat("ab", 32), Type: tar.TypeSymlink, Link: "/etc/passwd"})}, "unexpected entry"},
		{"unknown file", archiveChanges{Files: addFile(tarFile{Name: "repositories", Mode: 0o644, Body: "{}"})}, "unexpected entry"},
		{"unreferenced blob", archiveChanges{Files: addFile(tarFile{Name: "blobs/sha256/" + sha256Hex([]byte("x")), Mode: 0o444, Body: "x"})}, "unreferenced"},
		{"no index.json (legacy docker save)", archiveChanges{Files: drop("index.json")}, "no index.json"},
		{"no manifest.json", archiveChanges{Files: drop("manifest.json")}, "no manifest.json"},
		{"no oci-layout", archiveChanges{Files: drop("oci-layout")}, "no oci-layout"},
		{"other layout version", archiveChanges{Files: edit("oci-layout", func(f *tarFile) { f.Body = `{"imageLayoutVersion":"2.0.0"}` })}, "layout version"},
		{"two images in manifest.json", archiveChanges{Files: edit("manifest.json", func(f *tarFile) { f.Body = "[" + f.Body[1:len(f.Body)-1] + "," + f.Body[1:] })}, "manifest.json"},
		{"trailing data in manifest.json", archiveChanges{Files: edit("manifest.json", func(f *tarFile) { f.Body += `,"x":[]` })}, "data after"},
		{"duplicate member in index.json", archiveChanges{Files: edit("index.json", func(f *tarFile) { f.Body = `{"manifests":[],` + f.Body[1:] })}, "duplicate"},
		{"trailing data in index.json", archiveChanges{Files: edit("index.json", func(f *tarFile) { f.Body += "{}" })}, "data after"},
		{"oversized index.json", archiveChanges{Files: edit("index.json", func(f *tarFile) { f.Body += strings.Repeat(" ", maxSmallFile) })}, "large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := imageArchive(t, testImageConfig, layers, &tc.c)
			_, err := readImage(p, keepSmall)
			if tc.want == "" && err != nil {
				t.Fatal(err)
			}
			if tc.want != "" {
				mustContain(t, err, tc.want)
			}
			if derr := runDigest([]string{"-file", p}, io.Discard); (derr == nil) != (err == nil) {
				t.Fatalf("readImage: %v, digest: %v", err, derr)
			}
		})
	}
}

// The same through compareRelease with (rebuild) and without (verify) the
// image comparison and through verify's content check.
func TestSecondImageIsRefused(t *testing.T) {
	const version = "2.0.0"
	src, draft, _, _ := cachedFixtureRelease(t, version, fixtureOptions{Scripts: true}, false)
	local := copyFixtureDir(t, draft)
	for _, arch := range []string{"amd64", "arm64"} {
		if err := os.Remove(filepath.Join(releaseDir(local, version), imageSBOMName(version, arch))); err != nil {
			t.Fatal(err)
		}
	}
	reassemble(t, src, local, version)
	rel := releaseDir(draft, version)
	p := filepath.Join(rel, imageName(version, "amd64"))
	config, layers := archiveParts(t, p)
	data, err := os.ReadFile(secondImageArchive(t, config, layers))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, string(data))
	reassemble(t, src, draft, version)
	m := readManifest(t, draft, version)
	for _, images := range []bool{true, false} {
		mustContain(t, compareRelease(m, releaseDir(local, version), rel, images), "manifest.json")
	}
	mustContain(t, checkImageContent(p, release.Artifact{Name: filepath.Base(p), Arch: "amd64"}, "", src), "manifest.json")
	mustContain(t, runDigest([]string{"-file", p}, io.Discard), "manifest.json")
}

// archiveParts returns the config and the layers manifest.json lists.
func archiveParts(t *testing.T, p string) (string, [][]byte) {
	t.Helper()
	f, err := os.Open(p) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	files := map[string][]byte{}
	for tr := tar.NewReader(f); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if files[h.Name], err = io.ReadAll(tr); err != nil {
			t.Fatal(err)
		}
	}
	var docker []struct {
		Config string
		Layers []string
	}
	if err := json.Unmarshal(files["manifest.json"], &docker); err != nil {
		t.Fatal(err)
	}
	var layers [][]byte
	for _, l := range docker[0].Layers {
		layers = append(layers, files[l])
	}
	return string(files[docker[0].Config]), layers
}

// The whole uncompressed layer belongs to its diff ID, also padding after the
// end of the tar, but only up to a limit.
func TestReadLayerPadding(t *testing.T) {
	layer := tarBytes(t, []tarFile{{Name: "a", Mode: 0o644, Body: "a"}})
	padded := slices.Concat(layer, make([]byte, 9<<10))
	for name, blob := range map[string][]byte{"plain": padded, "gzip": gzipBytes(padded)} {
		l, err := readLayer(bytes.NewReader(blob), keepSmall)
		if err != nil || l.DiffSHA256 != sha256Hex(padded) {
			t.Errorf("%s: diff ID %s %v, want %s", name, l.DiffSHA256, err, sha256Hex(padded))
		}
	}
	long := slices.Concat(layer, make([]byte, maxSmallFile+(64<<10)))
	for _, blob := range [][]byte{long, gzipBytes(long)} {
		_, err := readLayer(bytes.NewReader(blob), keepSmall)
		mustContain(t, err, "data after the end of the layer")
	}
}
