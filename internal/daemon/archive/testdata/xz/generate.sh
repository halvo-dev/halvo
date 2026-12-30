#!/bin/sh
# Regenerates the xz archives of TestXZArchivesOfTheTool, in a golang:1.27
# container:
#
#   docker run --rm -v "$PWD":/out golang:1.27 sh /out/generate.sh
#
# All hold the same content: the numbers from 1 to 1000, one per line, and the
# SHA-256 sums of the numbers from 1 to 100, which do not compress. Blocks of
# 1 KiB give each archive compressed and stored chunks.
set -eu
command -v xz >/dev/null || { apt-get update -qq >/dev/null && apt-get install -y -qq xz-utils >/dev/null; }
work=$(mktemp -d)
cd "$work"
seq 1 1000 > content
for i in $(seq 1 100); do
	printf %s "$i" | sha256sum | cut -c1-64
done | perl -ne 'chomp; print pack("H*", $_)' >> content
for check in none crc32 crc64 sha256; do
	xz -c -T1 --check=$check --block-size=1KiB content > $check.xz
done
xz -c -T4 --block-size=1KiB content > threads.xz # the block headers hold the sizes
xz -c -T1 --block-list=100,4000,1,0 content > uneven.xz
xz -c -T1 --lzma2=dict=4KiB,lc=0,lp=2,pb=1,nice=64 content > options.xz
xz -c -T1 --format=xz --x86 --lzma2 content > filter.xz # refused: a second filter
# Streams with padding between and after them; the content is there twice.
{ cat crc32.xz; head -c 8 /dev/zero; cat sha256.xz; head -c 4 /dev/zero; } > streams.xz
cp ./*.xz /out/
xz --version
