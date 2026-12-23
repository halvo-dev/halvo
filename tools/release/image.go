package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// imageConfig is the part of an OCI/Docker image config that decides how
// the image runs; release:sign compares it with the local rebuild.
type imageConfig struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Config       struct {
		User         string              `json:"User"`
		Env          []string            `json:"Env"`
		Entrypoint   []string            `json:"Entrypoint"`
		Cmd          []string            `json:"Cmd"`
		WorkingDir   string              `json:"WorkingDir"`
		ExposedPorts map[string]struct{} `json:"ExposedPorts"`
		Volumes      map[string]struct{} `json:"Volumes"`
		Labels       map[string]string   `json:"Labels"`
		StopSignal   string              `json:"StopSignal"`
		Healthcheck  json.RawMessage     `json:"Healthcheck"`
		OnBuild      []string            `json:"OnBuild"`
		Shell        []string            `json:"Shell"`
	} `json:"config"`
}

// imageView is the flattened file system and the config of the single
// image in a `docker save` archive.
type imageView struct {
	Config imageConfig
	Files  map[string]pkgEntry
	// ManifestDigest is the digest of the image manifest the archive's
	// index.json names (the registry digest of an exact push, D14).
	ManifestDigest string
	// SyftDigest is the digest syft names this archive's image by
	// (syftDigest).
	SyftDigest string
}

// readImage reads a `docker save` archive (legacy or OCI layout). Only the
// config and the layers manifest.json lists are read, each must parse
// completely (a damaged or oversized layer is an error, never skipped), and
// the layers are applied in order with their whiteouts, so the result is
// exactly the file system Docker would run (S-07 bounds apply).
func readImage(archive string, keep func(string, int64) bool) (*imageView, error) {
	var manifest []struct {
		Config string   `json:"Config"`
		Layers []string `json:"Layers"`
	}
	var index struct {
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	// Pass 1: manifest.json and index.json.
	if err := walkTar(archive, func(name string, _ int64, r io.Reader) error {
		switch name {
		case "manifest.json":
			data, err := readLimited(r, maxSmallFile)
			if err != nil {
				return err
			}
			return json.Unmarshal(data, &manifest)
		case "index.json":
			data, err := readLimited(r, maxSmallFile)
			if err != nil {
				return err
			}
			return json.Unmarshal(data, &index)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}
	if len(manifest) != 1 || manifest[0].Config == "" || len(manifest[0].Layers) == 0 {
		return nil, errors.New("image: the archive must hold exactly one image with a config and layers")
	}
	layers := map[string]imageLayer{}
	var cfgData []byte
	listed := map[string]bool{manifest[0].Config: true}
	for _, l := range manifest[0].Layers {
		listed[l] = true
	}
	// Pass 2: the config and the listed layers.
	if err := walkTar(archive, func(name string, size int64, r io.Reader) error {
		if !listed[name] {
			return nil
		}
		if name == manifest[0].Config {
			var err error
			cfgData, err = readLimited(r, maxSmallFile)
			return err
		}
		l, err := readLayer(r, keep)
		if err != nil {
			return fmt.Errorf("layer %s: %w", name, err)
		}
		l.Size = size
		layers[name] = l
		return nil
	}); err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}
	v := &imageView{Files: map[string]pkgEntry{}}
	if cfgData == nil {
		return nil, errors.New("image: config blob missing")
	}
	if err := json.Unmarshal(cfgData, &v.Config); err != nil {
		return nil, fmt.Errorf("image config: %w", err)
	}
	if len(index.Manifests) == 1 {
		v.ManifestDigest = index.Manifests[0].Digest
	}
	var ordered []imageLayer
	for _, n := range manifest[0].Layers {
		l, ok := layers[n]
		if !ok {
			return nil, fmt.Errorf("image: layer %s missing", n)
		}
		applyLayer(v.Files, l.Entries)
		ordered = append(ordered, l)
	}
	var err error
	v.SyftDigest, err = syftDigest(cfgData, ordered)
	return v, err
}

// walkTar calls fn for every regular file of an uncompressed tar.
func walkTar(p string, fn func(name string, size int64, r io.Reader) error) error {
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
		if h.Typeflag == tar.TypeReg {
			if err := fn(h.Name, h.Size, tr); err != nil {
				return err
			}
		}
	}
}

type layerEntry struct {
	Path string
	pkgEntry
}

// imageLayer is one layer of an image archive.
type imageLayer struct {
	Entries    []layerEntry
	DiffSHA256 string // of the uncompressed tar (the diff ID)
	Size       int64  // of the blob in the archive
}

// readLayer reads one layer (plain, gzip or zstd) in order; any error,
// including a member or layer over the limits, is returned.
func readLayer(r io.Reader, keep func(string, int64) bool) (imageLayer, error) {
	var out imageLayer
	br := bufio.NewReader(io.LimitReader(r, maxMemberBytes+1))
	magic, _ := br.Peek(4)
	var src io.Reader = br
	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		gz, err := gzip.NewReader(br)
		if err != nil {
			return out, err
		}
		src = gz
	case bytes.HasPrefix(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		zr, err := zstd.NewReader(br)
		if err != nil {
			return out, err
		}
		defer zr.Close()
		src = zr
	}
	diff := sha256.New()
	src = io.TeeReader(src, diff)
	tr := tar.NewReader(src)
	var total int64
	for i := 0; ; i++ {
		if i > maxTarEntries {
			return out, errors.New("too many entries")
		}
		h, err := tr.Next()
		if err == io.EOF {
			// The diff ID covers the padding after the last entry too.
			n, err := io.Copy(io.Discard, io.LimitReader(src, maxSmallFile))
			if err != nil {
				return out, err
			}
			if n == maxSmallFile {
				return out, errors.New("data after the end of the layer")
			}
			out.DiffSHA256 = hex.EncodeToString(diff.Sum(nil))
			return out, nil
		}
		if err != nil {
			return out, err
		}
		p := path.Clean("/" + strings.TrimPrefix(h.Name, "./"))
		e := pkgEntry{Type: h.Typeflag, Mode: h.Mode, UID: h.Uid, GID: h.Gid, Size: h.Size, Link: h.Linkname}
		if h.Typeflag == tar.TypeReg {
			total += h.Size
			if h.Size > maxMemberBytes || total > 4*maxMemberBytes {
				return out, errors.New("layer too large")
			}
			sum := sha256.New()
			var kept bytes.Buffer
			w := io.Writer(sum)
			if keep(p, h.Size) {
				w = io.MultiWriter(sum, &kept)
			}
			n, err := io.CopyN(w, tr, h.Size)
			if err != nil {
				return out, err
			}
			if n != h.Size {
				return out, errors.New("short file in layer")
			}
			e.SHA256 = hex.EncodeToString(sum.Sum(nil))
			if keep(p, h.Size) {
				e.Data = kept.Bytes()
			}
		}
		out.Entries = append(out.Entries, layerEntry{Path: p, pkgEntry: e})
	}
}

// applyLayer applies one layer to the flattened view: whiteouts remove a
// path and everything below it, an opaque whiteout empties a directory of
// what lower layers put there, hard links take their target's content.
func applyLayer(files map[string]pkgEntry, ents []layerEntry) {
	removeTree := func(p string) {
		for k := range files {
			if k == p || strings.HasPrefix(k, p+"/") {
				delete(files, k)
			}
		}
	}
	for _, e := range ents {
		dir, base := path.Split(e.Path)
		dir = path.Clean(dir)
		switch {
		case base == ".wh..wh..opq":
			for k := range files {
				if strings.HasPrefix(k, strings.TrimSuffix(dir, "/")+"/") {
					delete(files, k)
				}
			}
			continue
		case strings.HasPrefix(base, ".wh."):
			removeTree(path.Join(dir, strings.TrimPrefix(base, ".wh.")))
			continue
		}
		if e.Type == tar.TypeLink {
			target := path.Clean("/" + strings.TrimPrefix(e.Link, "./"))
			if t, ok := files[target]; ok {
				t.Link = ""
				files[e.Path] = t
				continue
			}
		}
		if e.Type != tar.TypeDir {
			removeTree(e.Path)
		}
		files[e.Path] = e.pkgEntry
	}
}

// compareImages refuses any difference between the CI image and the local
// rebuild in what runs: the config and every path of the flattened file
// system with its type, mode (including setuid bits), owner, link target
// and content. File times and layer boundaries may differ (docker build is
// not byte-reproducible); nothing that executes may.
func compareImages(ci, local *imageView) error {
	a, _ := json.Marshal(ci.Config)
	b, _ := json.Marshal(local.Config)
	if !bytes.Equal(a, b) {
		return fmt.Errorf("image config differs:\n draft %s\n local %s", a, b)
	}
	var diffs []string
	for p, e := range ci.Files {
		l, ok := local.Files[p]
		switch {
		case !ok:
			diffs = append(diffs, "extra in the draft: "+p)
		case e.Type != l.Type || e.Mode != l.Mode || e.UID != l.UID || e.GID != l.GID || e.Link != l.Link || e.SHA256 != l.SHA256:
			diffs = append(diffs, fmt.Sprintf("differs: %s (draft %c %o %d:%d %q %s, local %c %o %d:%d %q %s)",
				p, e.Type, e.Mode, e.UID, e.GID, e.Link, e.SHA256, l.Type, l.Mode, l.UID, l.GID, l.Link, l.SHA256))
		}
	}
	for p := range local.Files {
		if _, ok := ci.Files[p]; !ok {
			diffs = append(diffs, "missing in the draft: "+p)
		}
	}
	if len(diffs) > 0 {
		slices.Sort(diffs)
		if len(diffs) > 20 {
			diffs = append(diffs[:20], fmt.Sprintf("… %d more", len(diffs)-20))
		}
		return fmt.Errorf("image file system differs from the local rebuild:\n  %s", strings.Join(diffs, "\n  "))
	}
	return nil
}

// imageFileBytes returns the bytes of file in the image archive p.
func imageFileBytes(p, file string) ([]byte, error) {
	v, err := readImage(p, keepPath(file))
	if err != nil {
		return nil, err
	}
	e, ok := v.Files[file]
	if !ok || e.Type != tar.TypeReg {
		return nil, fmt.Errorf("image: no regular file %s", file)
	}
	return e.Data, nil
}

// runDigest prints the registry digest of the image in a release archive:
// the manifest that the archive's index.json names, which an exact push
// (containerd image store) creates in the registry. The archive is listed
// with its SHA-256 in the signed manifest, so this binds the registry
// digest to Jonas's signature (D14, review F5).
func runDigest(args []string, stdout io.Writer) error {
	fs := newFlags("digest")
	file := fs.String("file", "", "panel image archive")
	if err := fs.Parse(args); err != nil {
		return err
	}
	v, err := readImage(*file, keepSmall)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(v.ManifestDigest, "sha256:") || len(v.ManifestDigest) != len("sha256:")+64 {
		return fmt.Errorf("digest: %s names no single image manifest (built without the containerd image store?)", *file)
	}
	_, err = fmt.Fprintln(stdout, v.ManifestDigest)
	return err
}
