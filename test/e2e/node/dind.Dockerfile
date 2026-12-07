# halvo/e2e-node2:local — the second node of `task e2e:transfers`
# (SPEC-0011 D43, TASK-0110). Two daemons cannot share one dockerd, so the
# harness runs the second halvod in a privileged container of docker:dind
# (Apache-2.0, test-only, never distributed, pinned by digest; listed in
# docs/licenses.md) with its own dockerd, network namespace, `inet halvo`
# table and `halvo` network (harness/node.ts). The base image is the same
# multi-arch index as harness/node.ts DIND_IMAGE.
#
# Added only what halvod and the harness call there (SPEC-0002 D47):
# nft, mkfs.ext4 ≥ 1.47 (volumes), mkfs.xfs, util-linux's losetup, mount and
# nsenter, and halvo-e2e-loop-nodes for the loop device nodes a container's
# /dev snapshot lacks. No Halvo binary is baked in; the harness mounts the
# freshly built linux halvod and nodenet read-only at /opt/halvo.
FROM docker@sha256:4bbc7223f81db790097c6dea42fb93e05b8fead4f0431fbe6ccaba6e8473201c
RUN apk add --no-cache nftables e2fsprogs xfsprogs util-linux coreutils findutils
COPY halvo-e2e-loop-nodes /usr/local/sbin/halvo-e2e-loop-nodes
RUN chmod 0755 /usr/local/sbin/halvo-e2e-loop-nodes
