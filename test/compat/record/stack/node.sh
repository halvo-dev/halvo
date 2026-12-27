#!/bin/sh
# Runs inside the Docker-in-Docker container of one Wings: its own Docker
# daemon, then Wings once stack.sh has written the node configuration.
set -eu
dockerd-entrypoint.sh dockerd --host=unix:///var/run/docker.sock >/var/log/dockerd.log 2>&1 &
until docker info >/dev/null 2>&1; do sleep 1; done
until [ -s /node/config.yml ]; do sleep 1; done
exec /node/wings --config /node/config.yml
