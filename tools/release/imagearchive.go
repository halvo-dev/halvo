package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

const (
	ociIndexType    = "application/vnd.oci.image.index.v1+json"
	ociManifestType = "application/vnd.oci.image.manifest.v1+json"
	ociConfigType   = "application/vnd.oci.image.config.v1+json"
	ociEmptyType    = "application/vnd.oci.empty.v1+json"
	ociLayerType    = "application/vnd.oci.image.layer.v1.tar+gzip"
	inTotoType      = "application/vnd.in-toto+json"
	attestationType = "application/vnd.docker.attestation.manifest.v1+json"
)

// Limits of one image archive (S-07). In brackets: the panel image of
// 1.0.0-beta.1.
const (
	maxArchiveBlobs  = 128       // [24]
	maxLayers        = 64        // [17]
	maxLayerEntries  = 20000     // in all layers [1528]
	maxUnpackedBytes = 512 << 20 // all layers [66 MB]
	maxKeptBytes     = 256 << 20 // file contents in memory [55 MB]
)

var (
	blobName       = regexp.MustCompile(`^blobs/sha256/[0-9a-f]{64}$`)
	blobDigest     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	imageFileName  = regexp.MustCompile(`^(` + reImages + `)_(.+)_linux_([a-z0-9]+)\.tar$`)
	archiveTop     = []string{"index.json", "manifest.json", "oci-layout"}
	predicateTypes = []string{"https://slsa.dev/provenance/v0.2", "https://slsa.dev/provenance/v1"}
)

// ociDescriptor names a blob of the archive.
type ociDescriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Data        []byte            `json:"data"` // a copy of a tiny blob
	Platform    *ociPlatform      `json:"platform"`
	Annotations map[string]string `json:"annotations"`
}

type ociPlatform struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
}

// ociDocument is an image index or an image manifest.
type ociDocument struct {
	SchemaVersion int             `json:"schemaVersion"`
	MediaType     string          `json:"mediaType"`
	ArtifactType  string          `json:"artifactType"` // of an attestation
	Manifests     []ociDescriptor `json:"manifests"`    // of an index
	Config        *ociDescriptor  `json:"config"`       // of a manifest
	Layers        []ociDescriptor `json:"layers"`       // of a manifest
	Subject       *ociDescriptor  `json:"subject"`      // of an attestation
}

type imageRootFS struct {
	Type    string   `json:"type"`
	DiffIDs []string `json:"diff_ids"`
}

// imageDocument is the whole config blob. Creation time and history are
// known, but nothing runs differently because of them, and they differ
// between Docker versions.
type imageDocument struct {
	imageConfig
	Created string `json:"created"`
	History []struct {
		Created    string `json:"created"`
		CreatedBy  string `json:"created_by"`
		Comment    string `json:"comment"`
		EmptyLayer bool   `json:"empty_layer"`
	} `json:"history"`
	RootFS imageRootFS `json:"rootfs"`
}

// dockerImage is an entry of manifest.json; the paths are those in the tar.
type dockerImage struct {
	Config   string   `json:"Config"`
	RepoTags []string `json:"RepoTags"`
	Layers   []string `json:"Layers"`
}

// imageLayer is what syftDigest needs of a layer.
type imageLayer struct {
	DiffSHA256 string // of the uncompressed tar (the diff ID)
	Size       int64  // of the blob in the archive
}

// readImage reads the release image in a `docker save` archive made with the
// containerd image store. The archive must have its release name, which gives
// the version and the architecture (imageName).
//
// What the tool compares, what the SBOM describes, what the registry digest
// names and what Docker runs must be the same. Docker accepts many forms of
// archive and layer, and readers disagree on them. So this one accepts only
// the form that BuildKit and docker save give the release images, and refuses
// everything else instead of interpreting it:
//
//   - The archive and every layer are plain tars (strictTar). The archive
//     holds index.json, manifest.json, oci-layout and the blobs they lead to.
//   - index.json (docker load, docker push) names one image index or
//     manifest, that index one manifest for the platform and at most
//     BuildKit's attestation for it. manifest.json (syft) describes the same
//     image. Both carry the image name of this version and architecture.
//   - Every blob has the size and digest of its descriptor, and no JSON
//     document has a member this file does not know.
//   - The layers only add or replace (addLayer), so their order is all that
//     matters for the result.
//
// The statement in the attestation is not read.
func readImage(archive string, keep func(string, int64) bool) (*imageView, error) {
	v, err := readImageArchive(archive, keep)
	if err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}
	return v, nil
}

func readImageArchive(archive string, keep func(string, int64) bool) (*imageView, error) {
	name := imageFileName.FindStringSubmatch(filepath.Base(archive))
	if name == nil {
		return nil, fmt.Errorf("%q is not the name of a release image", filepath.Base(archive))
	}
	spec, _ := imageByName(name[0])
	platform, tag := ociPlatform{Architecture: name[3], OS: "linux"}, name[2]+"-"+name[3]
	f, err := os.Open(archive) //nolint:gosec // release files
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	a, err := openImageArchive(f)
	if err != nil {
		return nil, err
	}
	var layout struct {
		Version string `json:"imageLayoutVersion"`
	}
	if err := decodeImageJSON("oci-layout", a.top["oci-layout"], &layout); err != nil {
		return nil, err
	}
	if layout.Version != "1.0.0" {
		return nil, fmt.Errorf("oci-layout: layout version %q, want 1.0.0", layout.Version)
	}
	root, manifest, err := a.resolve(platform, spec.Name, tag)
	if err != nil {
		return nil, err
	}

	config, err := a.read(*manifest.Config, ociConfigType)
	if err != nil {
		return nil, err
	}
	var doc imageDocument
	if err := decodeImageJSON("config", config, &doc); err != nil {
		return nil, err
	}
	if doc.Architecture != platform.Architecture || doc.OS != platform.OS {
		return nil, fmt.Errorf("the config is for platform %s/%s, want %s/%s", doc.OS, doc.Architecture, platform.OS, platform.Architecture)
	}
	var paths []string
	for _, l := range manifest.Layers {
		if l.MediaType != ociLayerType {
			return nil, fmt.Errorf("layer %s has media type %q, want %s", l.Digest, l.MediaType, ociLayerType)
		}
		if err := a.checkPlain(l); err != nil {
			return nil, err
		}
		paths = append(paths, l.path())
	}
	if err := checkDockerManifest(a.top["manifest.json"], spec.Name+":"+tag, manifest.Config.path(), paths); err != nil {
		return nil, err
	}
	for name := range a.blobs {
		if !a.used[name] {
			return nil, fmt.Errorf("unreferenced %s", name)
		}
	}

	if len(paths) > maxLayers {
		return nil, fmt.Errorf("%d layers, at most %d are allowed", len(paths), maxLayers)
	}
	b := &layerBuilder{files: map[string]pkgEntry{}, keep: keep}
	var layers []imageLayer
	var diffIDs []string
	for _, l := range manifest.Layers {
		diff, err := b.addLayer(a.blob(l))
		if err != nil {
			return nil, fmt.Errorf("layer %s: %w", l.Digest, err)
		}
		layers = append(layers, imageLayer{DiffSHA256: diff, Size: l.Size})
		diffIDs = append(diffIDs, "sha256:"+diff)
	}
	// containerd reuses an unpacked layer by the diff IDs of the config.
	if doc.RootFS.Type != "layers" || !slices.Equal(doc.RootFS.DiffIDs, diffIDs) {
		return nil, fmt.Errorf("the config lists %s with diff IDs %v, the layers have %v", doc.RootFS.Type, doc.RootFS.DiffIDs, diffIDs)
	}
	digest, err := syftDigest(config, layers)
	if err != nil {
		return nil, err
	}
	return &imageView{Spec: spec, Config: doc.imageConfig, Files: b.files, ManifestDigest: root.Digest, SyftDigest: digest}, nil
}

// checkDockerManifest checks that manifest.json describes the image that
// index.json leads to, under the name repoTag.
func checkDockerManifest(data []byte, repoTag, config string, layers []string) error {
	const name = "manifest.json"
	// An array, which strictjson only decodes as a member. The check before
	// makes sure data is one JSON value.
	if err := strictjson.Check(data, strictjson.Limits{MaxDepth: 16}); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	var doc struct {
		Images []dockerImage `json:"images"`
	}
	if err := decodeImageJSON(name, slices.Concat([]byte(`{"images":`), data, []byte("}")), &doc); err != nil {
		return err
	}
	if len(doc.Images) != 1 {
		return fmt.Errorf("manifest.json lists %d images, want one", len(doc.Images))
	}
	d := doc.Images[0]
	if d.Config != config {
		return fmt.Errorf("manifest.json describes another image than index.json: config %s, index.json leads to %s", d.Config, config)
	}
	if !slices.Equal(d.Layers, layers) {
		return fmt.Errorf("manifest.json describes another image than index.json: layers %q, index.json leads to %q", d.Layers, layers)
	}
	if !slices.Equal(d.RepoTags, []string{repoTag}) {
		return fmt.Errorf("manifest.json: image name %q, want %q", d.RepoTags, repoTag)
	}
	return nil
}

// layerBuilder flattens layers to the file system Docker would run. It only
// accepts entries whose effect does not depend on the reader: each path once
// per layer, below directories that exist, without a change of type. There
// are no whiteouts (nothing is ever removed) and no hard links. Following a
// link, removing a tree and sharing a file then never come up.
type layerBuilder struct {
	files          map[string]pkgEntry
	keep           func(string, int64) bool
	entries        int
	unpacked, kept int64
}

// addLayer adds the layer in blob, a tar in exactly one gzip member, and
// returns the SHA-256 of the tar.
func (b *layerBuilder) addLayer(blob io.Reader) (string, error) {
	br := bufio.NewReader(blob)
	zr, err := gzip.NewReader(br)
	if err != nil {
		return "", err
	}
	zr.Multistream(false)
	diff := sha256.New()
	limited := &io.LimitedReader{R: zr, N: maxUnpackedBytes - b.unpacked}
	t := &strictTar{r: io.TeeReader(limited, diff)}
	if err := b.addEntries(t); err != nil {
		if limited.N == 0 {
			err = fmt.Errorf("the layers unpack to more than %d bytes", maxUnpackedBytes)
		}
		return "", err
	}
	b.unpacked = maxUnpackedBytes - limited.N
	if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
		return "", errors.New("data after the gzip member")
	}
	return hex.EncodeToString(diff.Sum(nil)), nil
}

func (b *layerBuilder) addEntries(t *strictTar) error {
	inLayer := map[string]bool{}
	for {
		e, err := t.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := b.addEntry(e, t, inLayer); err != nil {
			return fmt.Errorf("entry %q: %w", e.Name, err)
		}
	}
}

func (b *layerBuilder) addEntry(e *strictEntry, content io.Reader, inLayer map[string]bool) error {
	if b.entries++; b.entries > maxLayerEntries {
		return fmt.Errorf("the layers have more than %d entries", maxLayerEntries)
	}
	p, err := e.path()
	if err != nil {
		return err
	}
	if strings.Contains(p, "/.wh.") {
		return errors.New("a whiteout")
	}
	if inLayer[p] {
		return errors.New("a second entry for this path in the layer")
	}
	inLayer[p] = true
	if parent := path.Dir(p); parent != "/" {
		if d, ok := b.files[parent]; !ok || d.Type != tar.TypeDir {
			return fmt.Errorf("its parent %s is not a directory of the image", parent)
		}
	}
	if old, ok := b.files[p]; ok && old.Type != e.Type {
		return fmt.Errorf("it changes the type of an existing path from %q to %q", old.Type, e.Type)
	}
	out := pkgEntry{Type: e.Type, Mode: e.Mode, UID: int(e.UID), GID: int(e.GID), Size: e.Size, Link: e.Link}
	if e.Type == tar.TypeReg {
		sum := sha256.New()
		var kept bytes.Buffer
		w := io.Writer(sum)
		if b.keep(p, e.Size) {
			if b.kept += e.Size; b.kept > maxKeptBytes {
				return fmt.Errorf("more than %d bytes to keep in memory", maxKeptBytes)
			}
			w = io.MultiWriter(sum, &kept)
		}
		if _, err := io.Copy(w, content); err != nil {
			return err
		}
		out.SHA256, out.Data = hex.EncodeToString(sum.Sum(nil)), kept.Bytes()
	}
	b.files[p] = out
	return nil
}

// imageArchiveFile is a `docker save` archive whose tar entries are checked:
// every blob has the digest of its name.
type imageArchiveFile struct {
	r     io.ReaderAt
	top   map[string][]byte // archiveTop
	blobs map[string]*strictEntry
	used  map[string]bool // blobs a checked descriptor names
}

func openImageArchive(f *os.File) (*imageArchiveFile, error) {
	a := &imageArchiveFile{r: f, top: map[string][]byte{}, blobs: map[string]*strictEntry{}, used: map[string]bool{}}
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.Size() > release.MaxArtifactBytes {
		return nil, fmt.Errorf("the archive is larger than %d bytes", int64(release.MaxArtifactBytes))
	}
	seen := map[string]bool{}
	t := &strictTar{r: bufio.NewReader(f)}
	for {
		e, err := t.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if seen[e.Name] {
			return nil, fmt.Errorf("duplicate entry %q", e.Name)
		}
		seen[e.Name] = true
		switch {
		case e.Type == tar.TypeDir && (e.Name == "blobs/" || e.Name == "blobs/sha256/"):
		case e.Type == tar.TypeReg && slices.Contains(archiveTop, e.Name):
			if a.top[e.Name], err = readLimited(t, maxSmallFile); err != nil {
				return nil, fmt.Errorf("%s: %w", e.Name, err)
			}
		case e.Type == tar.TypeReg && blobName.MatchString(e.Name):
			sum := sha256.New()
			if _, err := io.Copy(sum, t); err != nil {
				return nil, err
			}
			if got := hex.EncodeToString(sum.Sum(nil)); e.Name != "blobs/sha256/"+got {
				return nil, fmt.Errorf("%s: the content (sha256 %s) does not match its name", e.Name, got)
			}
			if a.blobs[e.Name] = e; len(a.blobs) > maxArchiveBlobs {
				return nil, fmt.Errorf("more than %d blobs", maxArchiveBlobs)
			}
		default:
			return nil, fmt.Errorf("unexpected entry %q (type %q); release images need Docker's containerd image store", e.Name, e.Type)
		}
	}
	for _, n := range archiveTop {
		if a.top[n] == nil {
			return nil, fmt.Errorf("no %s; release images need Docker's containerd image store", n)
		}
	}
	return a, nil
}

// resolve follows index.json to the manifest for platform. It returns the
// descriptor in index.json, which must name the image name:tag, and the manifest.
func (a *imageArchiveFile) resolve(platform ociPlatform, name, tag string) (ociDescriptor, *ociDocument, error) {
	fail := func(f string, args ...any) (ociDescriptor, *ociDocument, error) {
		return ociDescriptor{}, nil, fmt.Errorf(f, args...)
	}
	index, err := decodeOCI("index.json", a.top["index.json"], ociIndexType)
	if err != nil {
		return ociDescriptor{}, nil, err
	}
	if len(index.Manifests) != 1 {
		return fail("index.json names %d images, want one", len(index.Manifests))
	}
	root := index.Manifests[0]
	if want := map[string]string{
		"io.containerd.image.name":          "docker.io/library/" + name + ":" + tag,
		"org.opencontainers.image.ref.name": tag,
	}; !maps.Equal(root.Annotations, want) {
		return fail("index.json: image name %q, want %q", root.Annotations, want)
	}
	image := root
	var attestations []ociDescriptor
	if root.MediaType == ociIndexType {
		if root.Platform != nil {
			return fail("index.json gives an image index the platform %+v", *root.Platform)
		}
		nested, err := a.document(root, ociIndexType)
		if err != nil {
			return ociDescriptor{}, nil, err
		}
		var images []ociDescriptor
		for _, d := range nested.Manifests {
			if d.Annotations["vnd.docker.reference.type"] == "attestation-manifest" {
				attestations = append(attestations, d)
			} else {
				images = append(images, d)
			}
		}
		if len(images) != 1 || len(attestations) > 1 {
			return fail("the image index %s names %d images and %d attestations, want one image and at most one attestation", root.Digest, len(images), len(attestations))
		}
		image = images[0]
		if len(image.Annotations) > 0 {
			return fail("the image index %s annotates the image: %q", root.Digest, image.Annotations)
		}
		if image.Platform == nil {
			return fail("the image index %s gives no platform", root.Digest)
		}
	}
	// index.json may name a manifest directly, without a platform.
	if image.Platform != nil && *image.Platform != platform {
		return fail("the index gives platform %+v, want %+v", *image.Platform, platform)
	}
	manifest, err := a.document(image, ociManifestType)
	if err != nil {
		return ociDescriptor{}, nil, err
	}
	if manifest.ArtifactType != "" || manifest.Subject != nil {
		return fail("the image manifest %s has an artifact type or a subject", image.Digest)
	}
	if err := a.checkPlain(*manifest.Config); err != nil {
		return ociDescriptor{}, nil, err
	}
	for _, d := range attestations {
		if err := a.checkAttestation(d, image); err != nil {
			return fail("attestation %s: %w", d.Digest, err)
		}
	}
	return root, manifest, nil
}

// checkAttestation checks that d is the attestation BuildKit writes for
// image: a manifest no platform selects, with one provenance statement. What
// the statement says is not checked.
func (a *imageArchiveFile) checkAttestation(d, image ociDescriptor) error {
	want := map[string]string{"vnd.docker.reference.digest": image.Digest, "vnd.docker.reference.type": "attestation-manifest"}
	unknown := ociPlatform{Architecture: "unknown", OS: "unknown"}
	if !maps.Equal(d.Annotations, want) {
		return fmt.Errorf("annotations %q, want %q", d.Annotations, want)
	}
	if d.Platform == nil || *d.Platform != unknown {
		return fmt.Errorf("platform %+v, want %+v", d.Platform, unknown)
	}
	man, err := a.document(d, ociManifestType)
	if err != nil {
		return err
	}
	if err := a.checkPlain(*man.Config); err != nil {
		return err
	}
	switch man.ArtifactType {
	case "": // Docker 28
		data, err := a.read(*man.Config, ociConfigType)
		if err != nil {
			return err
		}
		var c struct {
			ociPlatform
			Config struct{}    `json:"config"`
			RootFS imageRootFS `json:"rootfs"`
		}
		if err := decodeImageJSON("config", data, &c); err != nil {
			return err
		}
		if c.ociPlatform != unknown || man.Subject != nil {
			return fmt.Errorf("config for platform %+v or with a subject", c.ociPlatform)
		}
	case attestationType: // Docker 29
		data, err := a.read(*man.Config, ociEmptyType)
		if err != nil {
			return err
		}
		if string(data) != "{}" {
			return errors.New("its config is not empty")
		}
		s := man.Subject
		if s == nil {
			return errors.New("no subject")
		}
		if s.MediaType != image.MediaType || s.Digest != image.Digest {
			return fmt.Errorf("its subject is %s, want %s", s.Digest, image.Digest)
		}
		if err := a.checkPlain(*s); err != nil {
			return err
		}
	default:
		return fmt.Errorf("artifact type %q", man.ArtifactType)
	}
	if len(man.Layers) != 1 || man.Layers[0].MediaType != inTotoType {
		return fmt.Errorf("content %+v, want one %s", man.Layers, inTotoType)
	}
	l := man.Layers[0]
	if t := l.Annotations["in-toto.io/predicate-type"]; len(l.Annotations) != 1 || !slices.Contains(predicateTypes, t) {
		return fmt.Errorf("statement with annotations %q, want a predicate type of %q", l.Annotations, predicateTypes)
	}
	l.Annotations = nil
	return a.checkPlain(l)
}

// check checks that the archive holds the blob d names, with its size; the
// digest was checked against the content when the archive was opened.
func (a *imageArchiveFile) check(d ociDescriptor) error {
	if !blobDigest.MatchString(d.Digest) {
		return fmt.Errorf("malformed digest %q", d.Digest)
	}
	e, ok := a.blobs[d.path()]
	if !ok {
		return fmt.Errorf("blob %s missing", d.Digest)
	}
	if e.Size != d.Size {
		return fmt.Errorf("blob %s has size %d, its descriptor says %d", d.Digest, e.Size, d.Size)
	}
	if d.Data != nil && "sha256:"+sha256Hex(d.Data) != d.Digest {
		return fmt.Errorf("the data in the descriptor of %s is not the blob", d.Digest)
	}
	a.used[d.path()] = true
	return nil
}

// checkPlain is check for a descriptor that only names a blob.
func (a *imageArchiveFile) checkPlain(d ociDescriptor) error {
	if d.Platform != nil || len(d.Annotations) > 0 {
		return fmt.Errorf("the descriptor of %s has a platform or annotations", d.Digest)
	}
	return a.check(d)
}

// blob returns the content of a checked descriptor's blob.
func (a *imageArchiveFile) blob(d ociDescriptor) io.Reader {
	return io.NewSectionReader(a.r, a.blobs[d.path()].Offset, d.Size)
}

// read returns the small blob d, which must have the media type.
func (a *imageArchiveFile) read(d ociDescriptor, mediaType string) ([]byte, error) {
	if d.MediaType != mediaType {
		return nil, fmt.Errorf("blob %s has media type %q, want %s", d.Digest, d.MediaType, mediaType)
	}
	if err := a.check(d); err != nil {
		return nil, err
	}
	data, err := readLimited(a.blob(d), maxSmallFile)
	if err == nil && "sha256:"+sha256Hex(data) != d.Digest {
		err = errors.New("the content changed while reading")
	}
	if err != nil {
		return nil, fmt.Errorf("blob %s: %w", d.Digest, err)
	}
	return data, nil
}

func (a *imageArchiveFile) document(d ociDescriptor, mediaType string) (*ociDocument, error) {
	data, err := a.read(d, mediaType)
	if err != nil {
		return nil, err
	}
	return decodeOCI(d.Digest, data, mediaType)
}

// decodeOCI decodes an index or a manifest that is only that.
func decodeOCI(name string, data []byte, mediaType string) (*ociDocument, error) {
	var d ociDocument
	if err := decodeImageJSON(name, data, &d); err != nil {
		return nil, err
	}
	if d.SchemaVersion != 2 || d.MediaType != mediaType {
		return nil, fmt.Errorf("%s: schema version %d and media type %q, want 2 and %s", name, d.SchemaVersion, d.MediaType, mediaType)
	}
	isIndex, isManifest := d.Manifests != nil, d.Config != nil || d.Layers != nil || d.ArtifactType != "" || d.Subject != nil
	if isIndex && isManifest {
		return nil, fmt.Errorf("%s: both an index and a manifest", name)
	}
	if mediaType == ociManifestType && (d.Config == nil || len(d.Layers) == 0) {
		return nil, fmt.Errorf("%s: a manifest without config or layers", name)
	}
	return &d, nil
}

// decodeImageJSON decodes data, an object that the caller has bounded
// (readLimited). Every member must be known, in exactly this case, and occur
// once, so no other reader finds something in it that this one does not.
func decodeImageJSON(name string, data []byte, v any) error {
	if err := strictjson.UnmarshalKnown(data, v, strictjson.Limits{MaxDepth: 16}); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// path returns the name of the blob in the archive, for a checked digest.
func (d ociDescriptor) path() string {
	return "blobs/sha256/" + strings.TrimPrefix(d.Digest, "sha256:")
}
