# Automating Halvo with the API

Billing systems, provisioning scripts and bots use the same HTTP API as the web interface. This page covers the parts an operator needs for that: keys, external IDs, accounts that another system manages, the first start of a new server, and console commands. The complete description of every operation is the OpenAPI file [`contracts/openapi/panel.yaml`](../../contracts/openapi/panel.yaml). An operation that a version does not implement yet answers 501 `not_implemented`.

Tools that were written for Pterodactyl or Pelican can use the [compatible API](api-compat.md) with keys of its own.

## Two kinds of API keys

| Key | Starts with | Where to create it | What it can do |
|---|---|---|---|
| Application key | `halvo_a_` | **Application API keys** (**Anwendungs-API-Schlüssel**) in the administration; needs `admin.api_keys.manage` | Administration under `/api/application/`: users, servers, nodes |
| Account key | `halvo_k_` | **API keys** (**API-Schlüssel**) in the user's own account | One user's servers under `/api/client/` |

- Send the key as `Authorization: Bearer …` over HTTPS. A request that also carries a session cookie is refused.
- The panel shows a key once and stores only its hash. Keep it in the other system's secret store, not in a script or a command line.
- An application key has a fixed list of admin permissions. The creator must still hold a permission, and `admin.api_keys.manage`, when the key is used: if the creator loses a permission or is suspended, the key can no longer use it. Give the key only the permissions the other system needs.
- A key can be limited to IP addresses. A request from elsewhere answers 403 `api_key_ip_denied`.
- A key cannot create keys, and it cannot do actions that need a fresh password confirmation.
- The request limits per minute are the settings [`api.rate_limit.application` and `api.rate_limit.client`](settings.md#api-rate-limits). Beyond them the panel answers 429 `rate_limited`.

The examples below read the key from a file that only the calling user can read, so that it does not appear in the process list:

```sh
# api.conf, mode 0600, holds one line:
#   header = "Authorization: Bearer YOUR_KEY"
curl --config api.conf https://panel.example.com/api/application/users
```

## What a key can ask about itself and the panel

| Request | Answer |
|---|---|
| `GET /api/client/permissions` | Every permission that a subuser can have, grouped as in the user interface |
| `GET /api/application/webhooks/events` | The events a [webhook of the instance](operations.md#webhooks) can send, with their placeholders |
| `GET /api/client/servers/{server_id}/webhooks/events` | The same for the webhooks of one server |

The activity lists take the filters `event` and `ip`; filtering by address in the audit log needs `admin.activity.ips`.

## External IDs

Users and servers have an optional `external_id` of up to 64 characters: letters, digits, `.`, `_`, `:` and `-`. Store the other system's customer or contract number there. It is unique among users and among servers and is compared exactly; a value that is already in use answers 409 `conflict`.

To find the object again without storing Halvo's own ID:

| Request | Permission |
|---|---|
| `GET /api/application/users/by-external-id/{external_id}/lookup` | `admin.users.read` |
| `GET /api/application/servers/by-external-id/{external_id}/lookup` | `admin.servers.read` |

An unknown ID and one outside the key's reach both answer 404 `not_found`.

## Accounts managed by another system

Set `is_managed_externally` to `true` when another system owns the customer's master data. The user can then no longer change their username or email address in their account, so the two systems cannot drift apart; an attempt answers 409 `conflict`. Setting the flag also cancels an email change that is still waiting for confirmation. Password, second factor, keys and preferences stay under the user's control, and an administrator or an application key with `admin.users.manage` can still change the account.

```sh
curl --config api.conf -H 'Content-Type: application/json' \
  -d '{"username":"customer1042","email":"customer@example.com","external_id":"crm-1042","is_managed_externally":true}' \
  https://panel.example.com/api/application/users
```

Without a `password` the user gets an email to set one, which needs a configured mail server (otherwise 409 `mail_not_configured`). To change the flag later, send it with `PATCH /api/application/users/{user_id}`.

## Start a new server after its installation

`POST /api/application/servers` creates a server that stays off until someone starts it. With `"start_on_completion": true` the panel queues one start as soon as the server is ready, also when the install script is skipped. No start follows if the creation or installation fails, or if the server is suspended, being transferred or being restored at that moment. The option covers only this first start and needs no permission beyond `admin.servers.create`.

## Send a console command

`POST /api/client/servers/{server_id}/command` writes one line to the console of a server that is **running**, or that stays **starting** after its start is done ([how a start ends](eggs.md#how-long-a-server-may-take-to-start-and-to-stop)). It needs an account key of a user with `server.console.command` on the server.

```sh
curl --config api.conf -H 'Content-Type: application/json' -H 'Idempotency-Key: restart-notice-2026-01-10' \
  -d '{"line":"say Restart in five minutes"}' \
  https://panel.example.com/api/client/servers/SERVER_ID/command
```

- 204 means the line was written to the server. The answer never contains the server's output.
- A line has at most 1024 bytes and no control characters.
- 409 `server_not_running` means the line was not written: the server is in another state, its start or restart is not done yet, or it is being installed. A node that still runs the previous release answers the same for a server that stays **starting**.
- 502 `console_write_uncertain` means the panel cannot tell whether the line arrived. It does not send the line again by itself; check the console before you repeat a command that must not run twice.
- With an `Idempotency-Key`, a repeated request with the same key and body does not send the line a second time. The panel remembers a key for at least seven days; after that, the same key counts as a new request.
- The activity log records that a command was sent and how long it was, not its text.
