#!/bin/sh
# Non-shipped Syft 1.57.1. The checksum manifest itself is pinned, so neither
# redirects nor a replacement release asset can silently change the tool.
set -eu
version=1.57.1
manifest_sha=92466b2b1a4695ee908f8a1567f4ff074e0fbb4f34da28463927a2630901fe2c
case "$(uname -s)" in Darwin) platform=darwin ;; Linux) platform=linux ;; *) echo 'Unsupported Syft host' >&2; exit 1 ;; esac
case "$(uname -m)" in arm64|aarch64) arch=arm64 ;; x86_64) arch=amd64 ;; *) echo 'Unsupported Syft architecture' >&2; exit 1 ;; esac
tool_dir=".task/release-gates/syft-$version-$platform-$arch"
mkdir -p "$tool_dir"
asset="syft_${version}_${platform}_${arch}.tar.gz"
base="https://github.com/anchore/syft/releases/download/v$version"
if [ ! -f "$tool_dir/$asset" ]; then
  curl -fsSL --proto '=https' --proto-redir '=https' "$base/$asset" -o "$tool_dir/$asset"
fi
curl -fsSL --proto '=https' --proto-redir '=https' "$base/syft_${version}_checksums.txt" -o "$tool_dir/checksums.txt"
printf '%s  %s\n' "$manifest_sha" "$tool_dir/checksums.txt" | shasum -a 256 -c -
expected=$(awk -v asset="$asset" '$2 == asset {print $1}' "$tool_dir/checksums.txt")
[ "${#expected}" -eq 64 ]
printf '%s  %s\n' "$expected" "$tool_dir/$asset" | shasum -a 256 -c -
tar -xzf "$tool_dir/$asset" -C "$tool_dir" syft
# Config and environment cannot exclude dependencies: conversion consumes the
# complete checked inventory, with an explicit empty configuration file.
printf '{}\n' > "$tool_dir/config.yaml"
exec "$tool_dir/syft" convert -c "$tool_dir/config.yaml" .task/release-gates/source.spdx.json -o spdx-json=.task/release-gates/sbom.spdx.json
