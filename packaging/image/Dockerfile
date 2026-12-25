# Panel image (SPEC-0012 D14, D46(2); TASK-0113). Built by `release build`
# (tools/release) from a context holding only this file, the reproducible
# linux halvo binary and LICENSE; never pushed by the build (D46(4)).
#
# Base: distroless static (CA bundle, tzdata, nonroot user) plus pg_dump and
# pg_restore for `halvo migrate --backup-dir` (D14) and the documented
# rollback, copied with their shared libraries from the official PostgreSQL
# 18 image. PostgreSQL is under the PostgreSQL License; the Debian copyright
# file of every package a copied file comes from (postgresql-client-18 and
# the shared libraries) ships unchanged in /usr/share/doc/<package>/
# (docs/licenses.md).
# Both bases are pinned by digest (ADR-0039 cooldown, docs/licenses.md).
ARG PG_IMAGE=postgres:18.6-trixie@sha256:e3d24f6906d0760bf4da0dae872415391ededefad23fd471c47dc53b0ddf3c42
ARG BASE_IMAGE=gcr.io/distroless/static-debian13:nonroot@sha256:25ac8f0c3b2334a9eb05452266bd4697864a8c8ef0ef71e5e6480d7f92868329

FROM ${PG_IMAGE} AS pg
COPY packages.txt /tmp/packages.txt
# The copied packages must be exactly the approved, pinned list
# (packages.txt, docs/licenses.md); the build fails on any difference. Each
# library goes to its canonical directory (both images use merged /usr, so
# /lib and /lib64 are symlinks into /usr) under its soname; cp -L copies the
# file a soname link points to.
RUN set -eu; \
	bin=/usr/lib/postgresql/18/bin; \
	mkdir -p /out/usr/bin /out/usr/share/doc/halvo; \
	cp "$bin/pg_dump" "$bin/pg_restore" /out/usr/bin/; \
	for b in pg_dump pg_restore; do ldd "$bin/$b"; done \
		| awk '$2 == "=>" && $3 ~ /^\// { print $3 } $1 ~ /^\// { print $1 }' \
		| sort -u > /tmp/libs; \
	test -s /tmp/libs; \
	echo postgresql-client-18 > /tmp/pkgs; \
	while read -r lib; do \
		dir="/out$(readlink -f "$(dirname "$lib")")"; \
		mkdir -p "$dir"; \
		cp -L "$lib" "$dir/$(basename "$lib")"; \
		{ dpkg -S "$(readlink -f "$lib")" 2>/dev/null || dpkg -S "$lib"; } | cut -d: -f1 >> /tmp/pkgs; \
	done < /tmp/libs; \
	sort -u /tmp/pkgs | while read -r pkg; do \
		mkdir -p "/out/usr/share/doc/$pkg"; \
		cp "/usr/share/doc/$pkg/copyright" "/out/usr/share/doc/$pkg/copyright"; \
	done; \
	dpkg-query -W -f '${Package} ${Version} ${source:Package} ${source:Version}\n' $(sort -u /tmp/pkgs) | sort > /tmp/actual; \
	sort /tmp/packages.txt > /tmp/want; \
	diff /tmp/want /tmp/actual

FROM ${BASE_IMAGE}
COPY --from=pg /out/ /
# Explicit modes: the image must not depend on the build context's
# permissions (release:sign compares modes with its own rebuild). Every
# target directory comes from /out above: a directory COPY --chmod has to
# create gets 0755 from older Docker versions and the file's mode from newer.
COPY --chmod=0755 halvo /usr/bin/halvo
COPY --chmod=0644 LICENSE /usr/share/doc/halvo/LICENSE
COPY --chmod=0644 packages.txt third-party-sources.txt /usr/share/doc/halvo/
# D14: Compose deployments never self-update; the UI shows the
# `docker compose pull && docker compose up -d` notice instead.
ENV HALVO_DEPLOYMENT=compose
USER 65532:65532
EXPOSE 8443
ENTRYPOINT ["/usr/bin/halvo"]
CMD ["serve"]
