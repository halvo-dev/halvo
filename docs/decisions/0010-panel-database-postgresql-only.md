# ADR-0010: The panel database is PostgreSQL only

- **Status:** accepted
- **Date:** 2026-11-22
- **Decided by:** Jonas (interview, item "Architecture 4")

## Context

PostgreSQL was already in 01. For the panel, Pelican additionally supports SQLite, MySQL and MariaDB, Pterodactyl only MySQL/MariaDB. SQLite makes small installations very easy, but every additional database doubles tests and migrations.

## Decision

As its own database, the panel supports exclusively **PostgreSQL**.

## Rejected alternatives

- **PostgreSQL + SQLite:** single-file installation for beginners, but every query has to be tested on both.
- **Additionally MySQL/MariaDB:** users who switch keep their database; the most effort and hardly any benefit without data migration.

## Consequences

- Installation for small users via Docker Compose with PostgreSQL. *(Amended by [ADR-0021](0021-one-command-install-panel-native.md): the default is a native `.deb` with PostgreSQL from PGDG; Docker Compose is the second path.)*
- Applies only to the panel database. The **database hosts for game servers** (parity: Pelican/Pterodactyl manage MySQL/MariaDB databases per server there) are independent of this; which engines Halvo offers there is open (parity requires at least MySQL/MariaDB).
- Local buffers in the daemon (in Wings, SQLite for activity) are likewise not affected.
