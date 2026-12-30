#!/bin/sh
# Regenerates the 7z archives of the extraction tests (SPEC-0003 AC-55) with
# 7-Zip from the tree of ../generate.sh, in a Debian container started in
# testdata:
#
#   docker run --rm -v "$PWD":/testdata debian:13-slim sh /testdata/7z/generate.sh
#
# The content comes from the two scripts and from nowhere else. The password of
# the encrypted ones is "secret". The checksums are in ../README.md.
set -eu
apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq 7zip >/dev/null 2>&1
export LC_ALL=C.UTF-8
work=$(mktemp -d)
cd "$work"
mkdir tree && tar -xf /testdata/tree-gnu.tar -C tree
cd tree
out=/testdata/7z
rm -f "$out"/*.7z "$out"/*.7z.001
pack() {
	name=$1
	shift
	7z a -bso0 -bsp0 -mx=9 -mmt=1 -mtm=off "$@" "$out/$name" top
}
pack lzma2.7z # solid, with a packed header
rm top/data.bin    # incompressible, once is enough
pack lzma.7z -m0=LZMA -mhc=off
pack ppmd.7z -m0=PPMd
pack bzip2.7z -m0=BZip2
pack deflate.7z -m0=Deflate
pack copy.7z -m0=Copy
pack files.7z -ms=off # one folder for each file
pack encrypted.7z -psecret
pack encrypted-names.7z -psecret -mhe=on
ln -s README.txt top/link
ln -s /etc/passwd top/outside
pack links.7z -snl
rm top/link top/outside
# Calls with a changing distance, which BCJ2 splits into its four streams.
perl -e 'binmode STDOUT; print pack("CCCl<", 0x8b, 0xc3, 0xe8, 0x10000 - 7 * $_) for 0 .. 1023' >top/code.bin
pack bcj2.7z -m0=BCJ2 -m1=LZMA:d=1m -m2=LZMA:d=64k:lc=0:lp=2 -m3=LZMA:d=64k:lc=0:lp=2 -mb0:1 -mb0s1:2 -mb0s2:3
pack volume.7z -m0=Copy -v2k
rm -f "$out"/volume.7z.00[2-9]
7z i | sed -n 2p
