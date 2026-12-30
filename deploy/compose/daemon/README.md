# The node daemon in a container

The second, documented way to run `halvod` (SPEC-0017 D14). The first is the
node script (`deploy/install/node.sh`), which installs it as a service of the
host. The container has the same rights as the service and is no additional
protection.

| File | Purpose |
|---|---|
| `compose.yaml` | the container of `halvod` with the options and the directories that it needs from its host |
| `env.example` | the image (`HALVOD_IMAGE`, required), copied to `.env` |

The installation, updates, the meaning of every option and the removal of the
node are in the operator guide:
[The node daemon in a container](../../../docs/operator/docker-daemon.md).

`halvod` compares its container with the host at every start and names the
option that is missing. A test in `tools/release` compares `compose.yaml` with
the tables of the operator guide.
