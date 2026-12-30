# Uploads and telemetry

Two integrations can send data out of the panel. Both are off after the installation, and while they are off the panel makes no request for them. Halvo ships no address for either: data goes only to the address you enter under **Settings → Integrations** (**Einstellungen → Integrationen**). Only a root admin in a browser session can change these settings.

| Integration | Sends | When |
|---|---|---|
| Uploads to a paste service | the panel log of a day or the diagnostics bundle of a node | when an admin reads the preview and confirms it |
| Telemetry | counts and versions of this installation | once a day |

Every switch, every upload and every telemetry transmission is in the activity log, without the content and without the share link.

## Uploads to a paste service

After you have entered an address and turned the uploads on, **System → Panel logs** (**Panel-Protokolle**) and the diagnostics bundle on the page of a node offer **Upload as a link…**. The dialog shows the whole text and the address it goes to. The panel sends exactly that text. If the text has changed in the meantime, for example because today's log has grown, the panel sends nothing and shows the new text.

- A log upload holds the last 1,000 lines of the day, or of its errors when **Only errors (whole day)** is on. An upload is at most 1 MiB; the oldest lines go first.
- Passwords, tokens and keys are blacked out before the preview. Not removed are email addresses, user names and other names in log lines, IP addresses, and names of images. Read the text before you confirm.
- The panel shows the link of the paste service once and does not store it. Whoever has the link can usually read the text until it expires. The panel cannot delete an upload; use the paste service for that.
- An upload needs `admin.logs.read` for a log and `admin.nodes.manage` for a node, the confirmation with a password or second factor, and is limited to 10 per hour and admin. The button is visible only to admins who may read the settings (`admin.settings.read`), because the dialog shows the address.

`halvod doctor` on a node never uploads anything.

### What the paste service must do

The panel sends one `POST` request to the address, as `multipart/form-data`:

| Field | Value |
|---|---|
| `c` | the text |
| `e` | when it expires: `1h`, `1d` or `14d` |

With an access token in the settings, the request has the header `Authorization: Bearer <token>`. The service answers with status 200 and a JSON object whose `url` is the link:

```json
{"url": "https://paste.example.com/s/abc123"}
```

The link must be an `https` address of at most 2,048 characters. The panel waits 10 seconds, reads at most 64 KiB and follows no redirect. Anything else is shown as a failed upload with the status of the answer. An upload can have arrived although it failed here, so the activity log records it as soon as the text was sent.

## Telemetry

Telemetry is for operators who collect the state of their own installations. **Turn telemetry on…** shows the exact JSON first. `halvo telemetry preview` prints the same on the panel host and sends nothing.

The JSON (`halvo-telemetry-v1`, at most 64 KiB) holds:

- versions, operating system family and architecture of the panel and the main version of PostgreSQL
- how many nodes, servers, users, root admins, eggs, allocations, backups, mounts and database hosts there are, and the size of all backups in GiB, rounded up to a power of two
- which captcha, two-factor requirement, kinds of sign-in providers and source of profile pictures are set, and how many nodes have a macvlan pool
- for each node the versions of the daemon, the node protocol, Docker, runc and the kernel, the operating system family, the architecture, the number of CPUs and the memory in GiB, rounded up to a power of two

A node reports its versions itself, so the panel takes over only what has the form of a version, and only known names of systems and architectures; anything else is empty.

The JSON holds no names, addresses, email addresses, texts or IDs from the database. Two fields are empty in the preview and set when the panel sends: `instance_id`, a random ID, and `sent_at`, the date and hour in UTC.

The panel sends the JSON as a `POST` request once a day, at a minute it draws when you turn telemetry on. Any `2xx` answer is a success. After a failure it tries again on the next day. The settings show the time and the result of the last transmission. If the panel was not running at that minute, it sends once when it runs again.

Turning telemetry off deletes the ID and the minute. Turning it on again draws new ones, so the receiver cannot link the two periods by the ID.

A restored database does not turn telemetry on. The panel keeps the ID a second time in the file `telemetry-consent` in `/var/lib/halvo/panel` (next to the master key file, if you moved that), and sends only while both are the same. If they differ, for example after the restore of an older dump, the panel turns telemetry off, and the log and the activity log show it. Leave this file out of copies you make for a restore on another host.

If the panel cannot write to that directory, for example because it is mounted read-only or belongs to another user, both switches answer with an internal error. Turning telemetry on then changes nothing. Turning it off works, but the file stays, and an older dump could still fit it; the panel removes the file by itself as soon as it can. The panel log names the directory: look for `The panel cannot write the consent to telemetry`.

## A service in your own network

The address must begin with `https://`, and the certificate must be valid for the panel host. By default the panel connects to public addresses only. For a service on a private or loopback address, turn on **Allow a paste service on a private network** or the same switch of telemetry. The exception applies only to the host and port of that one address, and never to the panel's own ports or its database.

## Settings from the environment

The settings can also come from the [environment](reference/config.md), with one exception: `HALVO_INTEGRATIONS_TELEMETRY_ENABLED` can only force telemetry off. With `false` nothing is sent, whatever is stored. The value `true` is ignored, and the panel writes a warning at the start: telemetry starts only after a root admin has seen the preview and confirmed it.
