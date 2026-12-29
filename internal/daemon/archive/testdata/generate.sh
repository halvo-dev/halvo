#!/bin/sh
# Regenerates the standard archives of the extraction tests (SPEC-0003
# AC-11) from one tree, in a golang:1.27 container:
#
#   docker run --rm -v "$PWD":/out golang:1.27 sh /out/generate.sh
#
# Info-ZIP zip, GNU tar (GNU and POSIX/PAX formats, gzip, bzip2, xz, zstd) and
# Go's archive/zip each pack the same tree; every archive must extract to it.
set -eu
apt-get update -qq >/dev/null && apt-get install -y -qq zip bzip2 xz-utils zstd >/dev/null
work=$(mktemp -d)
cd "$work"
mkdir -p tree/top/bin tree/top/empty tree/top/deep/a/b/c/d/e/f
printf 'hello\n' > tree/top/README.txt
printf '#!/bin/sh\necho hi\n' > tree/top/bin/run.sh
chmod 0755 tree/top/bin/run.sh
printf 'unicode\n' > "tree/top/ünïcödé.txt"
printf 'deep\n' > tree/top/deep/a/b/c/d/e/f/file.txt
long=$(printf 'l%.0s' $(seq 1 150))
printf 'long\n' > "tree/top/$long.txt"
# Deterministic pseudo-random data (incompressible).
awk 'BEGIN { srand(42); for (i = 0; i < 65536; i++) printf "%c", int(rand() * 256) }' > tree/top/data.bin
find tree -exec touch -d '2026-11-23 12:00:00' {} +
cd tree
zip -q -r -X ../tree-infozip.zip top
tar --format=gnu --owner=0 --group=0 --numeric-owner -cf ../tree-gnu.tar top
tar --format=pax --owner=0 --group=0 --numeric-owner -cf ../tree-pax.tar top
gzip -9 -n -c ../tree-gnu.tar > ../tree-gnu.tar.gz
bzip2 -9 -c ../tree-pax.tar > ../tree-pax.tar.bz2
xz -9e -c ../tree-gnu.tar > ../tree-gnu.tar.xz # declares the full 64 MiB dictionary
zstd -19 -q -c ../tree-gnu.tar > ../tree-gnu.tar.zst
cd ..
mkdir gozip && cat > gozip/main.go <<'GO'
package main

import (
	"archive/zip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

func main() {
	out, err := os.Create(os.Args[2])
	if err != nil {
		panic(err)
	}
	zw := zip.NewWriter(out)
	root := os.Args[1]
	err = filepath.WalkDir(filepath.Join(root, "top"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		h, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if d.IsDir() {
			h.Name += "/"
		} else {
			h.Method = zip.Deflate
		}
		w, err := zw.CreateHeader(h)
		if err != nil || d.IsDir() {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(w, f)
		return err
	})
	if err != nil {
		panic(err)
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
}
GO
(cd gozip && go mod init gozip >/dev/null 2>&1 && go run . "$work/tree" "$work/tree-go.zip")
cp tree-infozip.zip tree-go.zip tree-gnu.tar tree-pax.tar tree-gnu.tar.gz tree-pax.tar.bz2 tree-gnu.tar.xz tree-gnu.tar.zst /out/
zip -v 2>/dev/null | sed -n 2p
tar --version | head -1
