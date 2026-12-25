package main

import (
	"archive/tar"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// patchHeader applies change to a copy of the first 512 bytes of data, a tar
// header, and corrects its checksum.
func patchHeader(data []byte, change func(h []byte)) []byte {
	data = slices.Clone(data)
	h := data[:512]
	change(h)
	copy(h[148:156], "        ")
	var sum int64
	for _, c := range h {
		sum += int64(c)
	}
	copy(h[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return data
}

// zstdBytes stores data in one zstd frame without compression.
func zstdBytes(data []byte) []byte {
	out := binary.LittleEndian.AppendUint32([]byte{0x28, 0xb5, 0x2f, 0xfd, 0xa0}, uint32(len(data))) //nolint:gosec // small test data
	for {
		n := min(len(data), 128<<10)
		last := 0
		if n == len(data) {
			last = 1
		}
		h := n<<3 | last
		out = append(append(out, byte(h), byte(h>>8), byte(h>>16)), data[:n]...) //nolint:gosec // 24 bits
		if data = data[n:]; last == 1 {
			return out
		}
	}
}

// polyglot makes good a tar whose first bytes, the name in a PAX header that
// archive/tar does not show, start a skippable zstd frame over the whole tar.
// A zstd frame with evil follows.
func polyglot(t *testing.T, good, evil []byte) []byte {
	t.Helper()
	// The header and its record; the directory after them is not used.
	pax := tarBytes(t, []tarFile{{Name: "a/", Type: tar.TypeDir, PAX: map[string]string{"HALVO.x": "x"}}})[:1024]
	pax = patchHeader(pax, func(h []byte) {
		clear(h[:100])
		binary.LittleEndian.PutUint32(h, 0x184d2a50)
		binary.LittleEndian.PutUint32(h[4:], uint32(len(pax)+len(good)-8)) //nolint:gosec // small test data
	})
	return slices.Concat(pax, good, zstdBytes(evil))
}

// The attacks of the second review in small form. Docker ran something else
// than the tool saw, or the tool did not say what it saw, or it needed too
// much time. The reader before strictTar accepted every one of them.
func TestReadImageRefusesAttacks(t *testing.T) {
	t.Parallel()
	good := [][]byte{
		layerTar(t, tarFile{Name: "usr/bin/halvo", Mode: 0o755, Body: "halvo"}),
		layerTar(t, tarFile{Name: "etc/x", Mode: 0o644, Body: "x"}),
	}
	ref, err := readImage(imageArchive(t, testImageConfig, good, nil), keepSmall)
	if err != nil {
		t.Fatal(err)
	}
	read := func(layers [][]byte, c *archiveChanges) error {
		v, err := readImage(imageArchive(t, testImageConfig, layers, c), keepSmall)
		if err == nil {
			t.Errorf("accepted, compared with the good image: %v", compareImages(v, ref))
		}
		return err
	}
	with := func(files ...tarFile) [][]byte { return append(slices.Clone(good), tarBytes(t, files)) }
	dir := func(name string) tarFile { return tarFile{Name: name, Type: tar.TypeDir, Mode: 0o755} }
	evil := tarFile{Name: "usr/bin/halvo", Mode: 0o755, Body: "evil"}

	t.Run("symlink", func(t *testing.T) {
		// Docker writes through the link of the same layer and then only
		// removes the link.
		layers := append(with(
			tarFile{Name: "zz", Type: tar.TypeSymlink, Mode: 0o777, Link: "usr/bin"},
			tarFile{Name: "zz/halvo", Mode: 0o755, Body: "evil"},
		), tarBytes(t, []tarFile{{Name: ".wh.zz", Mode: 0o644}}))
		mustContain(t, read(layers, nil), `entry "zz/halvo": its parent /zz is not a directory`)
	})
	t.Run("opaque", func(t *testing.T) {
		// Docker keeps the entries of the same layer.
		layers := append(with(dir("etc/"), tarFile{Name: "etc/evil", Mode: 0o644, Body: "evil"}, tarFile{Name: "etc/.wh..wh..opq", Mode: 0o644}), good[1])
		mustContain(t, read(layers, nil), `entry "etc/.wh..wh..opq": a whiteout`)
	})
	t.Run("polyglot", func(t *testing.T) {
		mustContain(t, read(good, &archiveChanges{Tar: func(b []byte) []byte { return polyglot(t, b, b) }}), "tar header at offset 0")
	})
	t.Run("data after the archive", func(t *testing.T) {
		mustContain(t, read(good, &archiveChanges{Tar: func(b []byte) []byte { return append(b, zstdBytes(b)...) }}), "data after the end of the tar")
	})
	t.Run("xattr", func(t *testing.T) {
		// cap_dac_override+ep on the binary, which is otherwise the same.
		f := tarFile{Name: "usr/bin/halvo", Mode: 0o755, Body: "halvo", PAX: map[string]string{
			"SCHILY.xattr.security.capability": "\x01\x00\x00\x02\x02" + strings.Repeat("\x00", 15),
		}}
		mustContain(t, read(with(f), nil), "entry type 'x'")
	})
	t.Run("sparse", func(t *testing.T) {
		// A file of 1 MiB without content in the tar.
		h := patchHeader(tarBytes(t, []tarFile{{Name: "sparse", Mode: 0o644}}), func(h []byte) {
			h[156] = tar.TypeGNUSparse
			copy(h[257:], "ustar  \x00")
			clear(h[329:345])
			copy(h[386:], "00004000000\x0000000000000\x00")
			copy(h[483:], "00004000000\x00")
		})
		mustContain(t, read(append(slices.Clone(good), h), nil), "entry type 'S'")
	})
	t.Run("many entries", func(t *testing.T) {
		files := make([]tarFile, 20001)
		for i := range files {
			files[i] = tarFile{Name: fmt.Sprintf("f%d", i), Mode: 0o644}
		}
		mustContain(t, read(with(files...), nil), "more than 20000 entries")
	})
	t.Run("image name", func(t *testing.T) {
		mustContain(t, read(good, &archiveChanges{Index: func(_ *archiveImage, o object) {
			entry(o, 0)["annotations"].(object)["io.containerd.image.name"] = "docker.io/library/postgres:18"
		}}), "index.json: image name")
	})
	t.Run("RepoTags", func(t *testing.T) {
		mustContain(t, read(good, &archiveChanges{Docker: func(o object) { o["RepoTags"] = []any{"postgres:18"} }}), "manifest.json: image name")
	})
	t.Run("config variant", func(t *testing.T) {
		mustContain(t, read(good, &archiveChanges{Config: func(o object) { o["variant"] = "v8" }}), `"variant"`)
	})
	t.Run("digest with a slash", func(t *testing.T) {
		mustContain(t, read(good, &archiveChanges{Manifest: func(_ *archiveImage, o object) {
			l := o["layers"].([]any)[1].(object)
			l["digest"] = strings.Replace(l["digest"].(string), ":", "/", 1)
		}}), `malformed digest "sha256/`)
	})
	t.Run("control", func(t *testing.T) {
		// The same replacement without a trick is seen.
		v, err := readImage(imageArchive(t, testImageConfig, with(evil), nil), keepSmall)
		if err != nil {
			t.Fatal(err)
		}
		if err := compareImages(v, ref); err == nil {
			t.Error("another halvo accepted")
		}
	})
}

// A canonical archive passes: the form of Docker 28 and of Docker 29, both
// tar magics, names with and without "./", a replaced file, a symlink, an
// owner and padding after the end of a layer.
func TestReadImageCanonical(t *testing.T) {
	t.Parallel()
	base := layerTar(t,
		tarFile{Name: "./", Type: tar.TypeDir, Mode: 0o755},
		tarFile{Name: "./usr/lib/os-release", Mode: 0o644, Body: "base"},
		tarFile{Name: "./etc/os-release", Type: tar.TypeSymlink, Mode: 0o777, Link: "../usr/lib/os-release"})
	gnu := patchHeader(tarBytes(t, []tarFile{{Name: "home/", Type: tar.TypeDir, Mode: 0o700}}), func(h []byte) {
		copy(h[257:], "ustar  \x00")
		copy(h[108:], "0177774\x000177774\x00")
		clear(h[329:345])
	})
	layers := [][]byte{base, append(gnu, make([]byte, 9<<10)...), layerTar(t, tarFile{Name: "usr/lib/os-release", Mode: 0o644, Body: "halvo"})}
	config := strings.Replace(testImageConfig, `"config":{`, `"created":"2026-12-24T00:00:00Z","history":[{"created":"2026-12-24T00:00:00Z","created_by":"COPY","comment":"buildkit","empty_layer":false}],"config":{"ArgsEscaped":true,"ExposedPorts":{"8080/tcp":{}},"WorkingDir":"/","Labels":{"a":"b"},`, 1)
	if !json.Valid([]byte(config)) {
		t.Fatal(config)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		for _, docker29 := range []bool{false, true} {
			c := &archiveChanges{Version: "1.0.0-beta.1", Docker29: docker29}
			v, err := readImage(imageArchive(t, strings.Replace(config, "amd64", arch, 1), layers, c), keepSmall)
			if err != nil {
				t.Fatalf("%s, Docker 29 %v: %v", arch, docker29, err)
			}
			if home := v.Files["/home"]; home.UID != 65532 || home.GID != 65532 || string(v.Files["/usr/lib/os-release"].Data) != "halvo" || len(v.Files) != 7 {
				t.Errorf("%s: files %+v", arch, v.Files)
			}
		}
	}
}
