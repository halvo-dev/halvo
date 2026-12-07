# halvo/test-installer:m2 — the deterministic installer image of SPEC-0002:
# busybox pinned by digest runs ordinary ash install scripts. halvo-fill
# writes zeros until the write fails and prints the error (ENOSPC, EROFS).
# Tagged locally and run as an exact, local-only image (D15); never pulled
# from a registry at run time.
FROM busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
COPY halvo-fill /usr/local/bin/halvo-fill
RUN chmod 0755 /usr/local/bin/halvo-fill
