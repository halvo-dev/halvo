package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// imageConfig is the part of an OCI image config that decides how the image
// runs; release:sign compares it with the local rebuild. It has the members
// the release images have. Any other (a volume, a health check, a stop signal) is
// refused, so an addition to the Dockerfile needs one here.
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
		Labels       map[string]string   `json:"Labels"`
		ArgsEscaped  bool                `json:"ArgsEscaped"`
	} `json:"config"`
}

// imageView is the flattened file system and the config of the single
// image in a `docker save` archive.
type imageView struct {
	Spec   imageSpec // by the name of the archive
	Config imageConfig
	Files  map[string]pkgEntry
	// ManifestDigest is the digest index.json names: the registry digest of
	// an exact push (D14).
	ManifestDigest string
	// SyftDigest is the digest syft names this archive's image by
	// (syftDigest).
	SyftDigest string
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
// the digest that the archive's index.json names, which an exact push
// (containerd image store) creates in the registry. readImage has checked
// that it leads to the image the archive describes. The archive is listed
// with its SHA-256 in the signed manifest, so this binds the registry
// digest to Jonas's signature (D14, review F5).
func runDigest(args []string, stdout io.Writer) error {
	fs := newFlags("digest")
	file := fs.String("file", "", "image archive")
	if err := fs.Parse(args); err != nil {
		return err
	}
	v, err := readImage(*file, keepSmall)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, v.ManifestDigest)
	return err
}
