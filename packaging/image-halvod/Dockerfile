# Daemon image (SPEC-0017 D14; TASK-0684). Built by `release build` and
# `release image` (tools/release) like the panel image (packaging/image), from
# a context holding only this directory, the reproducible linux halvod binary,
# the pinned restic and LICENSE; never pushed by the build.
#
# Base: the distroless static image of the panel image (CA bundle, tzdata)
# plus the programs halvod runs: nft (firewall, S-15), nsenter (firewall of
# macvlan servers) and losetup (old loop volumes), copied with their shared
# libraries from Debian. The Debian copyright file of every package a copied
# file comes from ships unchanged in /usr/share/doc/<package>/
# (docs/licenses.md), and its dpkg entry in /var/lib/dpkg/status.d/, where the
# base has those of its own packages: so the SBOM and scanners see them all.
#
# Both bases are pinned by digest. nftables is not in the Debian base: apt
# takes it from the snapshot archive of the day the base was built, which
# never changes, and checks the archive's signature as always (only its
# expiry is over). Whatever apt finds, packages.txt decides.
#
# The container is no sandbox: halvod needs root and the namespaces of its
# host (docs/operator/docker-daemon.md).
ARG DEBIAN_IMAGE=debian:trixie-slim@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2
ARG BASE_IMAGE=gcr.io/distroless/static-debian13:nonroot@sha256:25ac8f0c3b2334a9eb05452266bd4697864a8c8ef0ef71e5e6480d7f92868329

FROM ${DEBIAN_IMAGE} AS tools
COPY packages.txt /tmp/packages.txt
# As in packaging/image/Dockerfile: the copied packages must be exactly the
# approved, pinned list, or the build fails; each library goes to its
# canonical directory under its soname.
RUN set -eu; \
	snapshot=http://snapshot.debian.org/archive; day=20261104T212339Z; \
	rm -f /etc/apt/sources.list.d/*; \
	{ \
		echo "deb [signed-by=/usr/share/keyrings/debian-archive-keyring.pgp check-valid-until=no] $snapshot/debian/$day trixie main"; \
		echo "deb [signed-by=/usr/share/keyrings/debian-archive-keyring.pgp check-valid-until=no] $snapshot/debian-security/$day trixie-security main"; \
	} > /etc/apt/sources.list; \
	apt-get -o Acquire::Retries=5 update; \
	apt-get -o Acquire::Retries=5 install -y --no-install-recommends nftables; \
	mkdir -p /out/usr/bin /out/usr/sbin /out/usr/lib/halvo /out/usr/share/doc/halvod /out/var/lib/dpkg/status.d; \
	: > /tmp/libs; : > /tmp/pkgs; \
	for b in /usr/sbin/nft /usr/bin/nsenter /usr/sbin/losetup; do \
		cp "$b" "/out$b"; \
		dpkg -S "$b" | cut -d: -f1 >> /tmp/pkgs; \
		ldd "$b" | awk '$2 == "=>" && $3 ~ /^\// { print $3 } $1 ~ /^\// { print $1 }' >> /tmp/libs; \
	done; \
	test -s /tmp/libs; \
	sort -u /tmp/libs | while read -r lib; do \
		dir="/out$(readlink -f "$(dirname "$lib")")"; \
		mkdir -p "$dir"; \
		cp -L "$lib" "$dir/$(basename "$lib")"; \
		{ dpkg -S "$(readlink -f "$lib")" 2>/dev/null || dpkg -S "$lib"; } | cut -d: -f1 >> /tmp/pkgs; \
	done; \
	sort -u /tmp/pkgs | while read -r pkg; do \
		mkdir -p "/out/usr/share/doc/$pkg"; \
		cp "/usr/share/doc/$pkg/copyright" "/out/usr/share/doc/$pkg/copyright"; \
		dpkg-query -s "$pkg" > "/out/var/lib/dpkg/status.d/$pkg"; \
	done; \
	dpkg-query -W -f '${Package} ${Version} ${source:Package} ${source:Version}\n' $(sort -u /tmp/pkgs) | sort > /tmp/actual; \
	sort /tmp/packages.txt > /tmp/want; \
	diff /tmp/want /tmp/actual

FROM ${BASE_IMAGE}
COPY --from=tools /out/ /
# Explicit modes and existing target directories, for the reasons in
# packaging/image/Dockerfile.
COPY --chmod=0755 halvod /usr/bin/halvod
# The default of --restic-path; halvod checks it against its built-in lock.
COPY --chmod=0755 restic /usr/lib/halvo/restic
COPY --chmod=0644 LICENSE /usr/share/doc/halvod/LICENSE
COPY --chmod=0644 packages.txt third-party-sources.txt restic-license.txt /usr/share/doc/halvod/
# halvod compares its container with the host at the start and refuses one
# without the host's namespaces, and never updates itself (SPEC-0017 D14).
ENV HALVOD_DEPLOYMENT=image
# The base's user is nonroot; halvod is root on a host, too.
USER 0:0
WORKDIR /
ENTRYPOINT ["/usr/bin/halvod"]
CMD ["run"]
