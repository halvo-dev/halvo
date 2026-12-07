#!/bin/sh
set -eu
umask 077
# Reuse the E2E image's device setup. Everything below lives inside our dind.
halvo-e2e-loop-nodes
if [ ! -e /disk/root.img ]; then
  truncate --size 32G -- /disk/root.img
  mkfs.ext4 -F -q -- /disk/root.img
fi
mkdir -p /srv/halvo-demo
mount -o loop -- /disk/root.img /srv/halvo-demo
chmod 0700 /srv/halvo-demo
mkdir -p /srv/halvo-demo/bin /run/halvo-demo
install -m 0755 -o root -g root -- /opt/halvo/restic /srv/halvo-demo/bin/restic
# Unix socket only. No outer Docker socket or VM namespaces are shared.
exec dockerd-entrypoint.sh dockerd --host=unix:///var/run/docker.sock
