package main

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/halvo/halvo/internal/shared/strictjson"
)

const (
	ociIndexType    = "application/vnd.oci.image.index.v1+json"
	ociManifestType = "application/vnd.oci.image.manifest.v1+json"
	ociConfigType   = "application/vnd.oci.image.config.v1+json"
	ociEmptyType    = "application/vnd.oci.empty.v1+json"
	ociLayerType    = "application/vnd.oci.image.layer.v1.tar" // plus the compression
	inTotoType      = "application/vnd.in-toto+json"
	attestationType = "application/vnd.docker.attestation.manifest.v1+json"
)

var blobName = regexp.MustCompile(`^blobs/sha256/[0-9a-f]{64}$`)

// ociDescriptor names a blob of the archive.
type ociDescriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Platform    map[string]any    `json:"platform"`
	Annotations map[string]string `json:"annotations"`
}

// ociDocument is an image index or an image manifest.
type ociDocument struct {
	SchemaVersion int             `json:"schemaVersion"`
	MediaType     string          `json:"mediaType"`
	ArtifactType  string          `json:"artifactType"`
	Manifests     []ociDescriptor `json:"manifests"` // of an index
	Config        *ociDescriptor  `json:"config"`    // of a manifest
	Layers        []ociDescriptor `json:"layers"`    // of a manifest
	Subject       *ociDescriptor  `json:"subject"`   // of an attestation
}

// readImage reads the single image of a `docker save` archive made with the
// containerd image store. Such an archive describes its image twice: docker
// load runs and docker push publishes what index.json leads to, syft reads
// manifest.json. Both must be the same image, so that what is compared, what
// the SBOM describes and what the registry digest names cannot differ.
//
// index.json must name one image index (or one manifest), and that index one
// platform manifest and at most BuildKit's attestation for exactly this
// manifest. Size and digest of every blob on the way are checked, and
// platform, config and layer order must agree everywhere. Anything ambiguous
// is refused: an unexpected or repeated entry of the tar, a blob nothing
// refers to, and archives without index.json.
//
// Each layer must parse completely (a damaged or oversized layer is an error,
// never skipped), and the layers are applied in order with their whiteouts,
// so the result is exactly the file system Docker would run (S-07 bounds
// apply). The content of the attestation is not read.
func readImage(archive string, keep func(string, int64) bool) (*imageView, error) {
	v, err := readImageArchive(archive, keep)
	if err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}
	return v, nil
}

func readImageArchive(archive string, keep func(string, int64) bool) (*imageView, error) {
	a, err := openImageArchive(archive)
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
	root, image, manifest, err := a.resolve()
	if err != nil {
		return nil, err
	}

	// The config, and that every description of the image agrees.
	config, err := a.read(*manifest.Config, ociConfigType)
	if err != nil {
		return nil, err
	}
	v := &imageView{Files: map[string]pkgEntry{}, ManifestDigest: root.Digest}
	if err := decodeImageJSON("config", config, &v.Config); err != nil {
		return nil, err
	}
	var rootfs struct {
		RootFS struct {
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if err := decodeImageJSON("config", config, &rootfs); err != nil {
		return nil, err
	}
	// Only an index has to give the platform.
	if (image.Platform != nil || root.Digest != image.Digest) && !isPlatform(image.Platform, v.Config.OS, v.Config.Architecture) {
		return nil, fmt.Errorf("the index gives platform %v, the config %s/%s", image.Platform, v.Config.OS, v.Config.Architecture)
	}
	docker, err := decodeDockerManifest(a.top["manifest.json"])
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, l := range manifest.Layers {
		if err := a.check(l); err != nil {
			return nil, err
		}
		paths = append(paths, l.path())
	}
	if len(docker) != 1 {
		return nil, fmt.Errorf("manifest.json lists %d images, want one", len(docker))
	}
	if docker[0].Config != manifest.Config.path() {
		return nil, fmt.Errorf("manifest.json describes another image than index.json: config %s, index.json leads to %s", docker[0].Config, manifest.Config.path())
	}
	if !slices.Equal(docker[0].Layers, paths) {
		return nil, fmt.Errorf("manifest.json describes another image than index.json: layers %q, index.json leads to %q", docker[0].Layers, paths)
	}
	for name := range a.blobs {
		if !a.used[name] {
			return nil, fmt.Errorf("unreferenced %s", name)
		}
	}

	// The layers.
	layers := map[string]imageLayer{}
	if err := walkTar(archive, func(h *tar.Header, r io.Reader) error {
		if !slices.Contains(paths, h.Name) {
			return nil
		}
		l, err := readLayer(r, keep)
		if err != nil {
			return fmt.Errorf("layer %s: %w", h.Name, err)
		}
		l.Size = h.Size
		layers[h.Name] = l
		return nil
	}); err != nil {
		return nil, err
	}
	var ordered []imageLayer
	var diffIDs []string
	for i, p := range paths {
		l := layers[p]
		if want := ociLayerType + l.Compression; manifest.Layers[i].MediaType != want {
			return nil, fmt.Errorf("layer %s has media type %q, its content is %s", p, manifest.Layers[i].MediaType, want)
		}
		applyLayer(v.Files, l.Entries)
		ordered = append(ordered, l)
		diffIDs = append(diffIDs, "sha256:"+l.DiffSHA256)
	}
	// containerd reuses an unpacked layer by the diff IDs of the config.
	if !slices.Equal(rootfs.RootFS.DiffIDs, diffIDs) {
		return nil, fmt.Errorf("the config lists diff IDs %v, the layers have %v", rootfs.RootFS.DiffIDs, diffIDs)
	}
	v.SyftDigest, err = syftDigest(config, ordered)
	return v, err
}

// imageArchiveFile is a `docker save` archive whose tar entries are checked:
// every blob has the digest of its name.
type imageArchiveFile struct {
	path  string
	top   map[string][]byte // index.json, manifest.json, oci-layout
	blobs map[string]int64  // path → size
	used  map[string]bool   // blobs a checked descriptor names
}

func openImageArchive(p string) (*imageArchiveFile, error) {
	a := &imageArchiveFile{path: p, top: map[string][]byte{}, blobs: map[string]int64{}, used: map[string]bool{}}
	seen := map[string]bool{}
	if err := walkTar(p, func(h *tar.Header, r io.Reader) error {
		if seen[h.Name] {
			return fmt.Errorf("duplicate entry %s", h.Name)
		}
		seen[h.Name] = true
		switch {
		case h.Typeflag == tar.TypeDir && (h.Name == "blobs/" || h.Name == "blobs/sha256/"):
			return nil
		case h.Typeflag == tar.TypeReg && slices.Contains([]string{"index.json", "manifest.json", "oci-layout"}, h.Name):
			data, err := readLimited(r, maxSmallFile)
			if err != nil {
				return fmt.Errorf("%s: %w", h.Name, err)
			}
			a.top[h.Name] = data
			return nil
		case h.Typeflag == tar.TypeReg && blobName.MatchString(h.Name):
			if h.Size > maxMemberBytes {
				return fmt.Errorf("%s: too large", h.Name)
			}
			sum := sha256.New()
			if _, err := io.Copy(sum, r); err != nil {
				return err
			}
			if got := hex.EncodeToString(sum.Sum(nil)); h.Name != "blobs/sha256/"+got {
				return fmt.Errorf("%s: the content (sha256 %s) does not match its name", h.Name, got)
			}
			a.blobs[h.Name] = h.Size
			return nil
		}
		return fmt.Errorf("unexpected entry %q (type %c); release images need Docker's containerd image store", h.Name, h.Typeflag)
	}); err != nil {
		return nil, err
	}
	for _, n := range []string{"index.json", "manifest.json", "oci-layout"} {
		if a.top[n] == nil {
			return nil, fmt.Errorf("no %s; release images need Docker's containerd image store", n)
		}
	}
	return a, nil
}

// resolve follows index.json to the platform manifest. It returns the
// descriptor in index.json, the one of the manifest and the manifest; both
// descriptors are the same when index.json names the manifest directly.
func (a *imageArchiveFile) resolve() (root, image ociDescriptor, manifest *ociDocument, err error) {
	fail := func(err error) (ociDescriptor, ociDescriptor, *ociDocument, error) {
		return ociDescriptor{}, ociDescriptor{}, nil, err
	}
	index, err := decodeOCI("index.json", a.top["index.json"], ociIndexType)
	if err != nil {
		return fail(err)
	}
	if len(index.Manifests) != 1 {
		return fail(fmt.Errorf("index.json names %d images, want one", len(index.Manifests)))
	}
	root = index.Manifests[0]
	image = root
	var attestations []ociDescriptor
	if root.MediaType == ociIndexType {
		nested, err := a.document(root, ociIndexType)
		if err != nil {
			return fail(err)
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
			return fail(fmt.Errorf("the image index %s names %d images and %d attestations, want one image and at most one attestation", root.Digest, len(images), len(attestations)))
		}
		image = images[0]
	}
	if manifest, err = a.document(image, ociManifestType); err != nil {
		return fail(err)
	}
	for _, d := range attestations {
		if err := a.checkAttestation(d, image); err != nil {
			return fail(fmt.Errorf("attestation %s: %w", d.Digest, err))
		}
	}
	return root, image, manifest, nil
}

// checkAttestation checks that d is the attestation BuildKit writes for
// image: a manifest no platform selects, with in-toto statements only. What
// the statements say is not checked.
func (a *imageArchiveFile) checkAttestation(d, image ociDescriptor) error {
	if d.Annotations["vnd.docker.reference.digest"] != image.Digest || !isPlatform(d.Platform, "unknown", "unknown") {
		return fmt.Errorf("it is for %q with platform %v, want %s and unknown/unknown", d.Annotations["vnd.docker.reference.digest"], d.Platform, image.Digest)
	}
	man, err := a.document(d, ociManifestType)
	if err != nil {
		return err
	}
	// Newer BuildKit versions set the artifact type, the subject and an
	// empty config.
	if man.ArtifactType != "" && man.ArtifactType != attestationType {
		return fmt.Errorf("artifact type %q", man.ArtifactType)
	}
	if s := man.Subject; s != nil && (s.MediaType != image.MediaType || s.Digest != image.Digest || s.Size != image.Size) {
		return fmt.Errorf("its subject is %s, want %s", s.Digest, image.Digest)
	}
	if t := man.Config.MediaType; t != ociConfigType && t != ociEmptyType {
		return fmt.Errorf("config of media type %q", t)
	}
	if err := a.check(*man.Config); err != nil {
		return err
	}
	for _, l := range man.Layers {
		if l.MediaType != inTotoType {
			return fmt.Errorf("content of media type %q, want %s", l.MediaType, inTotoType)
		}
		if err := a.check(l); err != nil {
			return err
		}
	}
	return nil
}

// check checks that the archive holds the blob d names, with its size; the
// digest was checked against the content when the archive was opened.
func (a *imageArchiveFile) check(d ociDescriptor) error {
	size, ok := a.blobs[d.path()]
	if !ok {
		return fmt.Errorf("blob %s missing", d.Digest)
	}
	if size != d.Size {
		return fmt.Errorf("blob %s has size %d, its descriptor says %d", d.Digest, size, d.Size)
	}
	a.used[d.path()] = true
	return nil
}

// read returns the small blob d, which must have the media type.
func (a *imageArchiveFile) read(d ociDescriptor, mediaType string) ([]byte, error) {
	if d.MediaType != mediaType {
		return nil, fmt.Errorf("blob %s has media type %q, want %s", d.Digest, d.MediaType, mediaType)
	}
	if err := a.check(d); err != nil {
		return nil, err
	}
	var data []byte
	err := walkTar(a.path, func(h *tar.Header, r io.Reader) error {
		if h.Name != d.path() {
			return nil
		}
		var err error
		data, err = readLimited(r, maxSmallFile)
		return err
	})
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
	isIndex, isManifest := d.Manifests != nil, d.Config != nil || d.Layers != nil
	if isIndex && isManifest {
		return nil, fmt.Errorf("%s: both an index and a manifest", name)
	}
	if mediaType == ociManifestType && (d.Config == nil || len(d.Layers) == 0) {
		return nil, fmt.Errorf("%s: a manifest without config or layers", name)
	}
	return &d, nil
}

// dockerImage is an entry of manifest.json; the paths are those in the tar.
type dockerImage struct {
	Config string   `json:"Config"`
	Layers []string `json:"Layers"`
}

// decodeDockerManifest decodes manifest.json, an array, which strictjson only
// decodes as a member. The check before makes sure data is one JSON value.
func decodeDockerManifest(data []byte) ([]dockerImage, error) {
	const name = "manifest.json"
	if err := strictjson.Check(data, strictjson.Limits{MaxBytes: maxSmallFile, MaxDepth: 16}); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	var doc struct {
		Images []dockerImage `json:"images"`
	}
	err := decodeImageJSON(name, slices.Concat([]byte(`{"images":`), data, []byte("}")), &doc)
	return doc.Images, err
}

// decodeImageJSON decodes data, an object, strictly. Docker and containerd use
// encoding/json, which also takes a member whose name differs in case, so a
// document that means something else to them is refused. The callers bound
// data (readLimited).
func decodeImageJSON(name string, data []byte, v any) error {
	if err := strictjson.Unmarshal(data, v, strictjson.Limits{MaxDepth: 16}); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	docker := reflect.New(reflect.TypeOf(v).Elem())
	if err := json.Unmarshal(data, docker.Interface()); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if !reflect.DeepEqual(v, docker.Interface()) {
		return fmt.Errorf("%s: a member name differs only in case from a known one", name)
	}
	return nil
}

func (d ociDescriptor) path() string {
	return "blobs/" + strings.Replace(d.Digest, ":", "/", 1)
}

// isPlatform reports whether p is exactly os/arch, without a variant.
func isPlatform(p map[string]any, os, arch string) bool {
	return len(p) == 2 && p["os"] == os && p["architecture"] == arch
}

// walkTar calls fn for every entry of an uncompressed tar.
func walkTar(p string, fn func(h *tar.Header, r io.Reader) error) error {
	f, err := os.Open(p) //nolint:gosec // release files
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	tr := tar.NewReader(f)
	for i := 0; ; i++ {
		if i > maxTarEntries {
			return errors.New("too many entries")
		}
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := fn(h, tr); err != nil {
			return err
		}
	}
}
