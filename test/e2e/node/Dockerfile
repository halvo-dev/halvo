# halvo/e2e-node:local — the Linux node of the E2E suites on a macOS dev
# host (TASK-0027). OrbStack runs Docker in a Linux VM; the harness runs
# halvod as root in a privileged container of this image on that VM, with
# the VM's host network, the Docker socket and a shared bind of /var/tmp,
# so loop mounts made by halvod propagate to dockerd (harness/node.ts).
# Only the tools halvod and the root cleanup call (SPEC-0002 D47): mkfs.ext4
# ≥ 1.47 (also the ext4 data filesystems of SPEC-0004 D37), mkfs.xfs for the
# XFS prjquota data filesystem (harness/datafs.ts), losetup/mount/umount, nft,
# pkill, and halvo-e2e-loop-nodes, which creates the loop device nodes a
# container's /dev snapshot lacks. No Halvo
# binary is baked in; the harness mounts the freshly built linux halvod
# read-only.
FROM debian@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2
RUN apt-get update \
 && apt-get install -y --no-install-recommends e2fsprogs xfsprogs nftables util-linux mount procps ca-certificates \
 && rm -rf /var/lib/apt/lists/*
COPY halvo-e2e-loop-nodes /usr/local/sbin/halvo-e2e-loop-nodes
RUN chmod 0755 /usr/local/sbin/halvo-e2e-loop-nodes
CMD ["sleep", "infinity"]
