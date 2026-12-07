# The halvo_systemd test image (SPEC-0012 D36, D46(7), D47(3); TASK-0114):
# Ubuntu 24.04 with systemd, pinned by digest, and PostgreSQL 18 from the
# PGDG repository (the installer's source, D18; Halvo's schema needs 18,
# coordinator decision msg_6de60b2dc1e9). The PGDG signing key is checked
# against its pinned full fingerprint and the PostgreSQL packages are pinned
# to exact versions (PGDG eventually drops old versions; then the pins move
# in a reviewed change). A test-only fixture: never distributed, run
# privileged on OrbStack or halvo-test, never on the VM host. The test builds
# the halvo binaries on the host and the .deb packages inside the container
# with dpkg-deb.
FROM ubuntu:24.04@sha256:562111b88caa79c71391c0c4d3c2114a7d5c35915c20561fd893cb1e07929e6b
ARG PGDG_FINGERPRINT=B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8
ARG PG_VERSION=18.7-1.pgdg24.04+5
ARG LIBPQ_VERSION=19.0-2.pgdg24.04+1
ENV DEBIAN_FRONTEND=noninteractive container=docker
RUN apt-get update \
 && apt-get install -y --no-install-recommends systemd systemd-sysv dbus ca-certificates curl gnupg util-linux postgresql-common \
 && install -d /usr/share/postgresql-common/pgdg \
 && curl -fsSL -o /tmp/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc \
 && test "$(gpg --show-keys --with-colons /tmp/pgdg.asc | awk -F: '$1 == "pub" { n++ } END { print n }')" = 1 \
 && test "$(gpg --show-keys --with-colons /tmp/pgdg.asc | awk -F: '$1 == "fpr" { print $10; exit }')" = "$PGDG_FINGERPRINT" \
 && mv /tmp/pgdg.asc /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc \
 && echo "deb [signed-by=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc] https://apt.postgresql.org/pub/repos/apt noble-pgdg main" > /etc/apt/sources.list.d/pgdg.list \
 && apt-get update \
 && apt-get install -y --no-install-recommends "postgresql-18=$PG_VERSION" "postgresql-client-18=$PG_VERSION" "libpq5=$LIBPQ_VERSION" \
 && apt-get clean && rm -rf /var/lib/apt/lists/* /root/.gnupg \
 && systemctl mask getty.target systemd-logind.service console-getty.service \
 && systemctl enable postgresql.service
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
