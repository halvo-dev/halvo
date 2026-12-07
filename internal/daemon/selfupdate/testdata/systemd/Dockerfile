# The privileged systemd test node of the halvo_systemd self-update test
# (SPEC-0012 AC-05, D47(3)): Ubuntu 24.04 (pinned by digest) with systemd as
# PID 1, so the test runs the real transient updater unit, dpkg and the
# daemon restart. Docker is the host's, through its socket, so the test can
# show that a container keeps running across the swap. Test-only fixture,
# never distributed (SPEC-0012 D46(7)); it runs on OrbStack or halvo-test,
# never on the VM host.
FROM ubuntu@sha256:562111b88caa79c71391c0c4d3c2114a7d5c35915c20561fd893cb1e07929e6b
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
 && apt-get install -y --no-install-recommends systemd systemd-sysv dbus \
 && rm -rf /var/lib/apt/lists/* \
 && systemctl mask getty.target console-getty.service systemd-logind.service systemd-udevd.service systemd-resolved.service systemd-networkd.service
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
