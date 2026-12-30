# halvo/e2e-shell:local: the image of the shell mode servers of the NodeLink
# v1.13 flow (harness/v113.ts). Its entrypoint does with the startup line what
# the images of the community eggs do. busybox is the same digest as in
# test/images/halvo-test-installer. Tagged locally and run as an exact,
# local-only image; never pulled from a registry at run time.
FROM busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
COPY entrypoint.sh /entrypoint.sh
RUN chmod 0755 /entrypoint.sh
# What an egg with the native stop gets; no other egg of the suites uses it.
STOPSIGNAL SIGQUIT
ENTRYPOINT ["/entrypoint.sh"]
