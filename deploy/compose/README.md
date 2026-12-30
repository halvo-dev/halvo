# Docker Compose deployment

The documented second install path of the panel (SPEC-0012 D14, P-BASE-11).
The one-command installer (`deploy/install/install.sh`) is the first.

A node is not part of this composition. There are two ways to run one:

1. `deploy/install/node.sh`, the recommended one. It installs halvod as a
   service of the host, and the panel can update it.
2. The Compose recipe in [`daemon/`](daemon/README.md), which runs halvod as
   a container. The [operator guide](../../docs/operator/docker-daemon.md)
   says what you do yourself then.

## Files

| File | Purpose |
|---|---|
| `compose.yaml` | PostgreSQL 18 (pinned by digest), a one-shot `migrate`, the panel |
| `init.sh` | generates `./secrets/` once (D45(4)); a re-run keeps every secret and corrects the owners |
| `postgres-init.sh` | creates the logins `halvo_owner` and `halvo` and the database on the first start (D43) |
| `env.example` | the settings (HALVO_PUBLIC_URL required), copied to `.env`; no secrets (named without the leading dot so the repository's `.env.*` ignore rule keeps it tracked) |

## Start

```sh
sudo ./init.sh
cp env.example .env    # required: set HALVO_PUBLIC_URL; optional: image digest, ports
docker compose up -d
docker compose exec panel /usr/bin/halvo setup code
```

`init.sh` writes six files to `./secrets/` (`0400`; the PostgreSQL ones
owned by UID 999 of the postgres image, the panel's by UID 65532): the
PostgreSQL superuser password, the passwords of the owner and the runtime
login, `database-owner-url`, `database-url` and the 32-byte `master.key`.
Keep a copy of `master.key` offline. The panel reads its secrets as
credentials (`CREDENTIALS_DIRECTORY=/run/secrets`); only the `migrate`
service gets the owner URL, the panel gets the runtime login and the master
key. Nothing secret is in `compose.yaml`, `.env` or the environment.

### Docker with userns-remap

`init.sh` asks Docker whether it runs containers with `userns-remap`. If it
does, the owners of the secret files are shifted by the first host ID of the
range, for example UID 165532 instead of 65532. Leave the services in the
remapped namespace: with `userns_mode: host` they cannot read their secrets.

Turning `userns-remap` on or off later makes Docker use another data
directory, in which the volumes of the panel do not exist. Move the data
first, then run `sudo ./init.sh` again: it keeps every secret and corrects
the owners.

## Updates

The image sets `HALVO_DEPLOYMENT=compose`: the panel never updates itself
and shows the update command instead:

```sh
# .env: HALVO_IMAGE=<registry>/halvo-panel:<new version>@sha256:<digest>
docker compose pull && docker compose up -d
```

[Docker Compose](../../docs/operator/updates.md#docker-compose) in the operator
guide says where the digest comes from and how to check the image.

Every start runs `halvo migrate --backup-dir /var/lib/halvo/backups/db`
first: it writes a `pg_dump -Fc` of the database (`halvo-<schema
version>-<time>.dump`) before migrating and refuses a database whose schema
is newer than the image (`schema_too_new`), so an older image never runs on
a newer schema. A second dump within the same second gets the name
`halvo-<schema version>-<time>_2.dump`.

After a successful start it keeps the newest 10 dumps, and the newest one of
each of the last three older schema versions, which a rollback may need. It
removes the other dumps, but no file with another name.

## Rollback

Migrations are expand-only (D38(10)): an older image usually runs on the
migrated database, and setting the previous `HALVO_IMAGE` and running
`docker compose up -d` is enough. When `migrate` refuses with
`schema_too_new` (or the update broke the data), restore the dump the
failed update's `migrate` wrote before migrating:

```sh
docker compose stop panel
docker compose run --rm -T --no-deps --entrypoint ls volume-init -l /var/lib/halvo/backups/db
# A new, empty database: pg_restore cannot replace tables that newer ones refer
# to. Nothing the panel changed after the dump is kept.
docker compose exec -T postgres dropdb -U postgres --force halvo
docker compose exec -T postgres createdb -U postgres -O halvo_owner halvo
# The owner login takes the activity owner role only while restoring. Both role
# statements run as halvo_owner: as postgres, the REVOKE would take away its
# right to grant the role.
docker compose exec -T postgres psql -U halvo_owner -d halvo -c 'GRANT halvo_activity_owner TO halvo_owner WITH INHERIT TRUE, SET TRUE'
docker compose run --rm -T --no-deps --entrypoint cat volume-init /var/lib/halvo/backups/db/<file>.dump |
  docker compose exec -T postgres pg_restore -U halvo_owner -d halvo --single-transaction --exit-on-error
docker compose exec -T postgres psql -U halvo_owner -d halvo -c 'REVOKE halvo_activity_owner FROM halvo_owner'
# .env: HALVO_IMAGE=<the previous version>
docker compose up -d
```

The steps of 1.0.0-beta.1 ran the `REVOKE` as `postgres`. After
them `migrate` fails with `permission denied to grant role
"halvo_activity_owner"`. Give the right back once, then follow the steps above
if you still need the rollback, or run `docker compose up -d`:

```sh
docker compose exec -T postgres psql -U postgres -d halvo -c 'GRANT halvo_activity_owner TO halvo_owner WITH ADMIN TRUE, INHERIT FALSE, SET FALSE'
```

## A failed first start

The postgres image runs `postgres-init.sh` only on an empty data volume. If
it failed (for example because `./secrets/` was missing or edited), the
volume is initialised without the Halvo logins and later starts skip the
script. Remove the new, empty database volume and start again:

```sh
docker compose down -v      # deletes postgres-data and halvo-data; only on a fresh install
sudo ./init.sh
docker compose up -d
```

## Removal

`docker compose down` keeps the volumes (`postgres-data`, `halvo-data`)
and `./secrets/`; `docker compose down -v` deletes the database and the
panel data.
