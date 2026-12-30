#!/bin/sh
# Regenerates the zip archives with ZIP64 records of TestZipDirectoryReaders, in
# a golang:1.27 container:
#
#   docker run --rm -v "$PWD":/out golang:1.27 sh /out/generate.sh
#
# Info-ZIP writes such records also for a small archive: when they are asked
# for, and when the content comes from its standard input, whose size it does
# not know. The entry has the type of that input: a pipe or a file.
set -eu
command -v zip >/dev/null || { apt-get update -qq >/dev/null && apt-get install -y -qq zip >/dev/null; }
work=$(mktemp -d)
cd "$work"
printf 'hello\n' > a
printf 'world\n' > b
touch -d '2026-12-30 12:00:00' a b
zip -q -X -fz zip64.zip a b
cat a | zip -q -X pipe.zip -
zip -q -X stdin.zip - < a
cp zip64.zip pipe.zip stdin.zip /out/
zip -v 2>/dev/null | sed -n 2p
