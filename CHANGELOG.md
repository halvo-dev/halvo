# Changelog

Every published version of Halvo, newest first. The release notes of each
version, which are also the body of its GitHub release, are in
[docs/release/notes](docs/release/notes/). Versions follow
[Semantic Versioning](https://semver.org/); a version with a `-` is a
pre-release on the `beta` channel.

## 1.0.0-beta.3

The third public beta: an API for tools that were made for Pterodactyl or
Pelican, the default eggs of Pterodactyl, settings of a node in the panel,
rootless Docker, a Docker image of the daemon, more archive formats, and many
fixes for transfers, installations and backups. Two features of Pelican 1.0
and Pterodactyl 1.x are still missing.

This version fixes security problems in the panel and the daemon. Update both soon; details follow in security advisories.

Update from beta.1 or beta.2 on the Updates page, the panel first, then the
nodes.

Release notes, upgrade steps and the known gaps:
[docs/release/notes/1.0.0-beta.3.md](docs/release/notes/1.0.0-beta.3.md).

## 1.0.0-beta.2

The second public beta: a new design, pictures for servers and eggs, live
values every second, starts after a reboot of a node, container limits per
server, egg export and updates, more mail services, and many fixes for
backups, transfers and node connections. It does not yet have every feature
of Pelican 1.0 and Pterodactyl 1.x.

This version fixes security problems in the panel and the daemon. Update both soon; details follow in security advisories.

Update from beta.1 on the Updates page, the panel first, then the nodes. If a
data directory of a node is behind a symbolic link,
[check the links](docs/operator/configuration.md#check-the-links-before-an-update)
before you update.

Release notes, upgrade steps and the known gaps:
[docs/release/notes/1.0.0-beta.2.md](docs/release/notes/1.0.0-beta.2.md).

## 1.0.0-beta.1

The first public beta. It does not yet have every feature of Pelican 1.0 and
Pterodactyl 1.x; the release candidate and v1.0.0 follow at full parity.
Install it fresh with
`--channel beta --version 1.0.0-beta.1`; later betas and v1.0.0 update from
it through the Updates page.

Release notes, upgrade path and the known gaps:
[docs/release/notes/1.0.0-beta.1.md](docs/release/notes/1.0.0-beta.1.md).
