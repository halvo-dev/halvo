# Running the panel

The dashboard shows the state of the instance and what needs your attention. This page covers the tools behind it: the health checks, monitoring, logs, the audit log, webhooks and the maintenance commands.

## Health

**System → Health** (**Zustand**) lists checks that the panel runs every five minutes. A failed one shows as a badge in the navigation. **Run checks now** (**Prüfungen jetzt ausführen**) starts them at once, at most once a minute per admin. Results older than 15 minutes count as stale.

| Area | A check warns or fails when |
|---|---|
| Services | the database needs 500 ms or more to answer, a job is stuck for more than 15 minutes, 100 or more jobs wait for another try, the scheduler has not run for 2 minutes, or mail is not set up or not delivered |
| Nodes and daemons | a node has been offline for more than 5 minutes, or its version does not fit the panel |
| Data and storage | less than 1 GiB or 5 % is free in the data or log directory, a backup target was not reachable in the last 24 hours, a backup repository failed its check, or a backup looks suspicious |
| Security | an admin has no second factor, no backup recovery key is set up, or debug logging is on |

On the host, the same results are one command away:

```sh
sudo halvo health
```

It exits with 0 if all is well, 1 for a warning and 2 if a check failed or the results are stale. For the state of the installation itself, use [`halvo doctor`](doctor.md#halvo-doctor).

## Monitoring from outside

A monitoring tool can ask the panel for its health:

```sh
# monitoring.conf, mode 0600, holds one line:
#   header = "X-Halvo-Health-Token: YOUR_TOKEN"
curl --config monitoring.conf https://panel.example.com/health
```

| Answer | Meaning |
|---|---|
| 200 | every check passes |
| 503 | a check failed or the results are stale; the answer holds only the IDs of the failed checks |
| 404 | the token is missing or wrong |

Create the token as a root admin on the health page under **Monitoring endpoint** (**Monitoring-Endpunkt**), or with `sudo halvo health token rotate`. It is shown once, and a new one replaces the old one at once.

`GET /health/live` needs no token. It only says that the panel process answers, not that the database works, so use it for a load balancer. It answers up to 60 requests a minute per address.

## Panel log

**System → Panel logs** (**Panel-Protokolle**) shows the log files of the panel, one per UTC day. Filter by level or text, or select **Only errors (whole day)** (**Nur Fehler (ganzer Tag)**). You can download or delete a day. The page needs the permission `admin.logs.read`. Files older than [`logs.retention_days`](settings.md#logs-activity-and-webhooks) are deleted.

The files are in `/var/log/halvo`. For journald and the logs of a node, see [Configuration](configuration.md#logs).

## Audit log

**Audit log** (**Auditprotokoll**) in the sidebar records what admins and the panel did, with the account, the time and the client address. It needs the permission `admin.audit.read`; the addresses also need `admin.activity.ips`. You can filter by event and by address. Who reads the password of a server database is [recorded too](security.md#client-ip-addresses-and-account-privacy). How long entries stay is [`activity.retention_days`](settings.md#logs-activity-and-webhooks).

## Webhooks

A webhook under **Access → Webhooks** (**Zugriff → Webhooks**) sends events of the whole instance to another service. A panel can have 100 of them. Owners have their own webhooks for the events of one server ([user guide](../user/activity-and-webhooks.md)).

1. Select **New webhook** (**Neuer Webhook**) and enter the `https` address that receives the events. The panel stores it encrypted, shows only its host later and follows no redirects.
2. Choose the format: JSON, or a Discord message for the webhook address of a Discord channel.
3. Choose up to 128 events. Up to 16 headers of your own and a payload template with placeholders are optional.
4. After saving, copy the signing secret. It is shown once.

**Send a test event** (**Testereignis senden**) shows the answer of the receiver.

**Checking the signature.** Every delivery has the headers `X-Halvo-Timestamp` (Unix seconds) and `X-Halvo-Signature`. The signature is an HMAC-SHA256 over the timestamp, a period and the exact body. The key is the 32 bytes that the base64url secret decodes to. **Rotate the secret** (**Geheimnis erneuern**) replaces it at once.

**Failed deliveries.** The panel tries again after a rate limit or a connection error. The delivery log shows each attempt, and you can send a delivery again. After 50 failed deliveries in a row the panel turns the webhook off.

A receiver in your own network needs the setting [`webhooks.allow_private_network`](settings.md#logs-activity-and-webhooks). `GET /api/application/webhooks/events` lists all events with their placeholders.

## Maintenance commands

The panel does this work by itself. The commands are for a script, or for when you do not want to wait. Run them on the panel host.

| Command | Effect |
|---|---|
| `sudo halvo info` | Prints the version, the state of the database, how many users, servers and nodes there are, the job queue and the health. |
| `sudo halvo maintenance cleanup` | Deletes everything whose retention has ended, now instead of with the next run, and prints how much it was. The audit log records it. |
| `sudo halvo schedules run-due` | Queues the schedules of servers that are due. |
| `sudo halvo backups prune --older-than 6h` | Settles backups that started more than this time ago and never reported an end. |

On a node, `sudo halvod maintenance image-prune` removes images that Halvo pulled and no container uses, and `sudo halvod maintenance cleanup` removes leftover containers and records of finished file operations. Both print what they do; try `image-prune` with `--dry-run` first. The page of a node offers the first one too ([Docker storage](nodes.md#docker-storage)).

`halvo version` and `halvod version` print the installed version.
