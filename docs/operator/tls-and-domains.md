# TLS and domains

Halvo never serves the panel or a node's data path in cleartext outside development mode (`--dev` on loopback). There are two certificates to think about:

- the **panel certificate** (browsers and nodes connect to the panel), and
- each node's **data-path certificate** (browsers connect to the node directly for the console, the file manager and downloads, ADR-0019).

## Panel certificate

The installer sets `HALVO_TLS_AUTO=true`. The panel then picks its certificate in this order:

| Situation | Certificate | Browser |
|---|---|---|
| `HALVO_TLS_CERT_FILE` and `HALVO_TLS_KEY_FILE` set | your files (for example from certbot) | trusted if your CA is |
| a domain set in the wizard's instance step | Let's Encrypt (ACME), cached in `/var/lib/halvo/acme` (`0700`), renewed 30 days before expiry | trusted |
| neither | self-signed (ECDSA P-256, valid 10 years) for `localhost` and the host of `app.public_url`, in `/var/lib/halvo/tls` | warns; compare the fingerprint `halvo setup code` printed |

ACME validates with TLS-ALPN-01 on the HTTPS port or HTTP-01 on the HTTP listener (`HALVO_HTTP_LISTEN`, the installer's `--http-port`, default 80), which also redirects to HTTPS. For ACME:

- the domain's DNS `A`/`AAAA` record points at the panel host;
- ports 80 and 443 (or your `--http-port`/`--https-port`) are reachable from the internet;
- `HALVO_ACME_EMAIL` (installer `--acme-email`) is the optional contact address for Let's Encrypt.

If you set `HALVO_TLS_CERT_FILE`, `HALVO_TLS_DIR` or `HALVO_ACME_DIR` by hand after the installation, also name the certificate locations in `HALVO_UPDATE_HEALTH_CERTS` in `/etc/halvo/update.env`. The update helper pins the panel's certificate during the health step and reads only that file; without the key every update rolls back (see [Health certificate pin](updates.md#health-certificate-pin)).

Only the configured domain is ever ordered; any other name in a TLS handshake gets a self-signed certificate (see [Self-signed certificate and a new public host](#self-signed-certificate-and-a-new-public-host)). `halvo doctor` reports the served certificate's expiry (`certificate`), every self-signed certificate with its names, SHA-256 fingerprint and expiry (`self_signed`), and the ACME state (`acme`).

### Setting the domain

The domain is set in the wizard's instance step. After ACME succeeds, the wizard writes `https://<domain>` to the database setting `app.public_url` and moves your browser there. Node commands, mail links, WebAuthn RP ID/origin, OAuth callbacks and the setup handover read the effective setting. Without a domain, the installer's initial URL stays.

Change **Public panel URL** (**Öffentliche Panel-URL**) under **System → Settings**, section **General** (**System → Einstellungen**, **Allgemein**), then select **Save** (**Speichern**) in the bar that appears at the bottom of the page (root admin, sudo mode). It must be an HTTPS origin, such as `https://panel.example.com:8443`, without credentials, a path, query or fragment. The URL cannot be cleared. New node commands, mail links and authentication ceremonies use it immediately, across running panel processes; no edit of `halvo.env` or panel restart is required for those consumers. Existing passkeys remain bound to the domain where they were registered; enroll a new passkey after changing domains.

Configure DNS and a certificate for the new origin before changing it. The URL setting does not itself order a new certificate or change listener ports. The wizard still owns its ACME domain; to serve a different name after setup, configure certificate files (`HALVO_TLS_CERT_FILE`, `HALVO_TLS_KEY_FILE`, readable by `halvo`) or terminate TLS at your reverse proxy. Certificate/listener configuration follows the existing service restart procedure.

If you know the domain before installing, pass `--public-url https://panel.example.com` to `install.sh`. Both explicit and detected installer URLs seed the DB through `HALVO_INITIAL_PUBLIC_URL`; they do not lock the field. An explicit `HALVO_PUBLIC_URL` in the environment or `halvo.env` locks it and makes the wizard's domain write fail with `setting_locked`; completing the step without a domain keeps that override. Older installations that already set `HALVO_PUBLIC_URL` keep that intentional override until the operator removes it and restarts the service.

### Changing the public URL safely (SPEC-0012 D58)

The stored origin uses browser serialization: lowercase ASCII/IDNA host, no default port or trailing slash. Numeric IP aliases and trailing-dot hosts are refused. A domain change returns `409 public_url_root_login_required` until every active root has a verified login fallback on the new RP ID (for example password plus TOTP). Passkeys from the previous domain remain listed as requiring re-registration; add a new passkey on the new domain before removing the old one. The change records `admin:public-url.change` with old/new origins and the affected passkey count.

The same checks run before startup accepts a changed or removed `HALVO_PUBLIC_URL` override. PostgreSQL retains the last accepted effective origin independently of the underlying setting. A refused startup leaves that origin, node bindings and passkey RP IDs intact. Restore the previous override (or undo its removal), start the panel at the previous origin, upgrade enrolled daemons and verify each root's fallback login before retrying. The startup error names the previous origin and the failed check. Repeated starts with the same override do not create new change events.

Accepted origins are limited to 16: the current and previous origin plus origins still used by enrolled nodes. Unreferenced older origins are pruned during a successful transition. If the limit is reached, re-point nodes before adding another origin. Enrollment and public-origin transitions share a transaction lock, so a node cannot enroll between the capability check and the committed change.

Removing a passkey also checks this account's usable login methods on the current RP ID. Old-domain and suspect credentials do not count as replacements. A refusal returns `409 identity_last_login_method` or `409 mfa_last_factor`; register another usable credential or verify a permitted fallback first. Recovery codes do not replace the last enrolled factor when MFA is required.

Upgrade every enrolled daemon first and wait for its Hello; otherwise the change returns `409 node_capability_missing`. Existing nodes keep their own enrolled panel address and exact Hello identity. Keep the old DNS, listener and certificate reachable until each node is deliberately re-pointed. The authenticated NodeSettings snapshot distributes the current and previous browser origins (bounded to 16) durably for console/file access, including after a daemon restart. Allow the settings delivery to complete before moving browser traffic.

On the node's page, in the section **Change the panel address or certificate pin** (**Panel-Adresse oder Zertifikatbindung ändern**), choose **Prepare re-point and re-pin command** (**Befehl für neue Adresse und Zertifikatbindung vorbereiten**), verify the destination and certificate, run its `halvod enroll --force` command as root, then `sudo systemctl restart halvod`. Preparing a token does not disconnect the current node; re-enrollment rotates its epoch and adopts the current public URL. A new ACME endpoint must be reachable and correctly certified first. Mail links remain fragment-only.

### Self-signed certificate and a new public host

Nodes pin the panel's self-signed certificate, so Halvo never replaces it because **Public panel URL** changed. When the panel starts and no self-signed certificate in `/var/lib/halvo/tls` (`HALVO_TLS_DIR`) covers a new DNS name, it creates an additional certificate for that name (`self-signed-2.crt`/`.key`, then `-3` and so on, in the same `0700` directory) and logs both fingerprints at WARN. The existing files stay unchanged. Panel processes that start at the same time (for example during an update) take turns through a lock file (`.lock`) in that directory, so they create one pair, not several.

The panel picks the self-signed certificate per connection:

- A client that sends no name (TLS SNI) or an IP address gets the main certificate (`self-signed.crt`). This does not depend on the address the connection arrives on, so port forwarding and NAT do not change it.
- A client that names a DNS host gets the oldest certificate valid for that name, otherwise the main one.

Example: the panel was installed as `https://203.0.113.7` and the public URL changes to `https://panel.example.com` (for example behind a proxy). Nodes enrolled at `https://203.0.113.7` keep getting the certificate they pinned. Clients of `panel.example.com` get the additional certificate. New node commands, the **Enroll {name}** dialog and `halvo setup code` show its fingerprint for that URL. Each node command pins the certificate its own `--panel` URL serves.

An IP address never gets an additional certificate, because clients of an address always get the main one. If the public URL changes to an address the main certificate does not name, the panel logs a warning and keeps the main certificate; nodes cannot verify that address. Use a DNS name for the new URL instead.

Each new DNS name you configure as the public URL adds one pair. Halvo never removes pairs on its own; `halvo doctor` lists them all (`self_signed`).

To retire the main certificate deliberately:

1. Re-point and re-pin every node to the new URL and its fingerprint ([Changing the public URL safely](#changing-the-public-url-safely-spec-0012-d58)), and check that each node is online.
2. Check with `halvo doctor` which file holds the old certificate (`self-signed.crt`, listed first).
3. Stop the panel, move `self-signed.crt` and `self-signed.key` out of the directory together, and start the panel. The oldest additional pair then becomes `self-signed.crt`/`.key` with its fingerprint unchanged, and `halvo setup code` prints that fingerprint. If the panel stops during this step, the next start finishes it (a `.promote` file marks the step in progress).

To retire an additional certificate (`self-signed-<n>`): set the public URL to another name first, re-pin every node that uses the old name, then stop the panel, move both files of that pair out of the directory and start the panel. While the public URL still names its host, the panel creates a new pair for it, with a new fingerprint.

Never remove only one file of a pair: an incomplete main pair is moved aside as `*.broken-<time>` and replaced by a new certificate with a new fingerprint.

### Nodes and a self-signed panel certificate

A node verifies the panel's certificate. For a self-signed panel, copy the install command from the **Add a node** dialog ([Adding a node](nodes.md#adding-a-node)): it includes `--fingerprint <sha256>` and prompts for the enrollment token (or accepts `--token-file`). `halvo setup code` also prints the fingerprint. `node.sh` checks it before installation and passes it to `halvod enroll`, which checks it again before sending the token. The daemon stores the certificate in `/var/lib/halvod/panel.pem` and its SHA-256 fingerprint as `panel_fingerprint` in `node.json`. This pins the exact certificate for enrollment and every panel connection; system roots cannot authorize a replacement. Without `--fingerprint`, enrollment and the panel link use system roots, so normal ACME renewals continue to work.

Any replacement of a pinned certificate, including switching the panel from self-signed to ACME, leaves pinned nodes offline. halvod keeps retrying and logs the old and new fingerprints with a re-pin command. Verify the replacement through a trusted channel (the **Enroll {name}** dialog shows a self-signed panel's fingerprint under **Panel certificate**; for ACME compare the certificate through your verified panel connection), create a fresh enrollment token with **New enrollment token** on the node's card under **Infrastructure → Nodes**, and run:

```sh
sudo halvod enroll --force --panel https://panel.example.com --fingerprint <new-sha256> --token-file /root/halvo-token
sudo systemctl restart halvod
```

Re-pinning an ACME certificate also pins that exact certificate, so its next renewal needs another re-pin. To adopt normal CA trust instead, verify that the panel now serves a publicly trusted certificate and re-enroll with `--force` and a fresh token, omitting `--fingerprint`, then restart halvod. This removes the old pin.

Older installers stored `panel.pem` in `/etc/halvo/panel-trust/` and added `SSL_CERT_DIR` to `halvod.env`. Re-running `node.sh` removes the exact legacy setting and root-owned certificate once the daemon holds its own pin (or no node is enrolled). It preserves unknown files and warns if the directory cannot be removed. An enrolled node without its own pin keeps the legacy trust and receives migration instructions.

## Node data-path certificate

`halvod` always serves TLS on its data-path port (default `:8443`, `HALVOD_LISTEN`); it never falls back to cleartext or creates a certificate itself (SPEC-0012 D52). `node.sh` sets the certificate up once, in one of three ways:

| `node.sh` option | Result in `/etc/halvo/halvod.env` |
|---|---|
| `--tls-cert FILE --tls-key FILE` | `HALVOD_TLS_CERT`/`HALVOD_TLS_KEY` point at your files. The script refuses a pair `halvod` could not load (not PEM, an encrypted key, a key of another certificate) and warns if the key is readable by others or the certificate does not name `--public-host`. Renewed files are picked up without a restart. |
| `--tls-acme-domain NAME` | `HALVOD_TLS_ACME_DOMAIN=NAME` and `HALVOD_LISTEN=:443`. `halvod` obtains and renews a Let's Encrypt certificate for exactly `NAME` (cache `/var/lib/halvod/acme`, `0700`). |
| neither | A self-signed certificate (ECDSA P-256, valid 10 years) for the node's public host, in `/etc/halvo/halvod-tls/` (directory `0700`, key `0600`), and `HALVOD_TLS_CERT`/`HALVOD_TLS_KEY` pointing at it. The script prints its SHA-256 fingerprint. |

`--tls-acme-domain` makes `halvod` listen on `:443`; that port must be free and reachable from the internet, and `NAME` must resolve to the node. The node's public URL in the panel is then `https://NAME`. To keep another port, see [Let's Encrypt on another port than 443](#lets-encrypt-on-another-port-than-443).

A failed order is retried after 20 minutes, doubling up to 6 hours, at most 3 orders an hour; the schedule survives restarts. Until a new certificate arrives, `halvod` keeps the one it has.

The self-signed certificate names `--public-host` (the install command from the panel passes the host of the node's public URL), else the first address of `hostname -I`; the script warns which address it used. A re-run keeps an existing TLS setting and the certificate files and warns if the kept certificate does not name a new `--public-host`.

To switch a node from self-signed to ACME or your own files: remove the `HALVOD_TLS_*` lines from `/etc/halvo/halvod.env` (a re-run keeps them), re-run `node.sh` with the new option, and update the node's public URL in the panel with `sudo halvo node update --public-url URL NODE_ID` (the node page has no field for it).

### Let's Encrypt on another port than 443

Let's Encrypt checks a domain in one of two ways. `HALVOD_TLS_ACME_CHALLENGE` (`--tls-acme-challenge`) selects it:

| Value | How the domain is checked | Needs |
|---|---|---|
| `auto` (default) | `tls-alpn-01` if `HALVOD_LISTEN` has port 443, otherwise `http-01` | |
| `tls-alpn-01` | on the data-path port itself | `HALVOD_LISTEN` on port 443 |
| `http-01` | with a request to `http://NAME/.well-known/acme-challenge/…` | port 80 of `NAME` reaches the node |

For a node on port 8443, put these lines into `/etc/halvo/halvod.env` in place of its other `HALVOD_TLS_*` lines, then run `sudo systemctl restart halvod.service`:

```sh
HALVOD_LISTEN=:8443
HALVOD_TLS_ACME_DOMAIN=node1.example.com
```

`node.sh --tls-acme-domain` only sets up port 443, and a later run of the script keeps these lines. The node's public URL in the panel is `https://node1.example.com:8443`.

For `http-01`, `halvod` opens port 80 itself, only while an order is running and for at most 10 minutes. It answers the one request of Let's Encrypt and `404` to everything else. Open port 80 in the firewall and leave it open, because the certificate is renewed the same way 30 days before it expires. No game server and no web server on the node may use port 80 of the same address then.

If a web server already runs on port 80, let `halvod` answer on a local address and forward the path there:

```sh
HALVOD_TLS_ACME_HTTP_LISTEN=127.0.0.1:8081
```

```nginx
location /.well-known/acme-challenge/ {
    proxy_pass http://127.0.0.1:8081;
}
```

Let's Encrypt always asks port 80 of the domain, so another port in this setting only works behind such a web server or a port forwarding. If the address is in use when an order is due, `halvod` does not start the order, keeps its certificate, logs `the HTTP-01 address cannot be used` and tries again after 20 minutes or at the next restart. `sudo halvod doctor` shows the result of the last order under `acme_http01`.

### Panel and nodes on different host names

In production, give the panel and every node their own host name, for example `panel.example.com` for the panel and `node1.example.com` for a node, even when both run on one server. Browsers keep cookies per host name, not per port: when the node's public URL uses the panel's host name (`https://panel.example.com:8443`, or the same IP address as the panel, which is what the setup wizard suggests for `node.sh --local` on an IP-only install), the browser sends the panel's cookies, including the login session, with every console connection and file download to that node.

`halvod` drops every cookie except its own download cookie before handling a request and never logs request headers, so an unmodified node does not see or keep them. A node whose host is compromised could still read the panel session from such requests. On a single server with `--local` this changes little, because the node and the panel then share one host and one operator; it matters when a different machine answers on the panel's host name (for example a router that forwards port `8443` of the panel's address to another server).

The panel warns about it: the node's page, the "Add a node" dialog and the setup wizard's node step show a notice while a node's public URL uses the panel's host name (compared without the port, case-insensitive, IDNA names in their `xn--` form, IPv6 without brackets). It does not block anything; in the setup wizard, which sets up the node on the panel's own server, it says that this is expected there.

To move a node to its own host name: point a DNS record such as `node1.example.com` at the node, switch its certificate to that name as described above (remove the `HALVOD_TLS_*` lines, then re-run `node.sh` with `--public-host node1.example.com` for a self-signed certificate, or with your own files), and change the node's public URL in the panel to `https://node1.example.com:8443` (`sudo halvo node update --public-url https://node1.example.com:8443 NODE_ID`). On a single server the panel already holds port 443, so the node keeps port `8443` and cannot use `--tls-acme-domain`; a different host name on the same address is enough, because cookies follow the name, not the address. Users then accept a self-signed certificate once more for the new name ([One-time browser trust](#one-time-browser-trust)).

### One-time browser trust

With the self-signed data-path certificate, browsers do not trust the node. They show no certificate warning for the console's WebSocket or for file requests; those requests just fail (the same residual as the panel's self-signed certificate, T-I04). The panel notices this: when the console socket fails twice in a row before it opens, or a file request fails with a network error, the browser probes the node's address once (`GET https://<node>:<port>/health/live`, no credentials; any HTTP answer, even 404, counts as reachable). If that probe fails too, the console and the file manager stop retrying and show **Your browser does not trust this node yet** (**Ihr Browser vertraut diesem Knoten noch nicht**), with the node's address, a button that opens it in a new tab and a **Try again** button. A failed probe also happens when the node is switched off or a firewall blocks its port, so the message names those causes as well. Once per browser, and again after the certificate is replaced:

1. Select **Open {host} in a new tab** (**{host} in einem neuen Tab öffnen**) (or open the node's public URL yourself, for example `https://203.0.113.7:8443/`).
2. Compare the SHA-256 fingerprint the browser shows with the one `node.sh` printed.
3. If they match, accept the certificate for this site, return to the panel tab and select **Try again** (**Erneut versuchen**).

Browsers such as Firefox keep certificate exceptions per host and port, so accepting the panel's certificate does not cover the node's port.

#### Safari: trust the node certificate in the keychain

In current Safari, accepting the node's certificate in a tab is not enough. The console works afterwards, but the file manager still shows **Your browser does not trust this node yet**. Since WebKit 325133@main (WebKit pull request 78613, also merged into the `safari-7625` release branch; sources in TASK-0255), requests without cookies, such as the File API's, use their own TLS connection, and Safari does not apply the accepted exception to it. The console's WebSocket sends cookies, uses the connection that has the exception and keeps working. When the console reached the node in the same tab, the hint says so ("the console has reached the node …, but file requests to it fail"). In Safari on a Mac, and on iPhone or iPad, it shows the steps below instead of the accept-in-a-new-tab steps.

On a Mac, once per user account:

1. Open the node's public URL in Safari (for example `https://203.0.113.7:8443/`), select **Show Details** and then **view the certificate**. If Safari opens the page without a warning, click **Not Secure** in the address bar and then **Show Certificate**.
2. Compare the SHA-256 fingerprint with the one `node.sh` printed. Continue only if they match.
3. Drag the certificate icon to the desktop and open the file. Keychain Access adds it to the login keychain.
4. Double-click the certificate in Keychain Access, open **Trust** and set **When using this certificate** to **Always Trust**. Confirm with the Mac password.
5. Quit and reopen Safari, then select **Try again** in the panel.

Instead of steps 3 and 4, you can fetch the certificate, check it and trust it in Terminal:

```sh
openssl s_client -connect 203.0.113.7:8443 </dev/null 2>/dev/null | openssl x509 -outform PEM -out node.pem
openssl x509 -in node.pem -noout -fingerprint -sha256   # compare with node.sh
security add-trusted-cert -r trustRoot -k ~/Library/Keychains/login.keychain-db node.pem
```

To undo it, delete the certificate from the login keychain in Keychain Access.

On iPhone and iPad, give the user the certificate file (for example `node.pem` from the command above, sent by mail or AirDrop). They install the profile under **Settings › General › VPN & Device Management** and turn on full trust under **Settings › General › About › Certificate Trust Settings**.

Trust only certificates whose fingerprint you checked. A certificate trusted this way is trusted for every site that presents it, so do this only for your own node's self-signed certificate.

Every user of that node has to do this. To remove the step for everyone, give the node a DNS name and use [Let's Encrypt](#node-data-path-certificate) or a certificate from your CA.

## SFTP

SFTP (`:2022` by default, `HALVOD_SFTP_LISTEN`; empty disables it) uses SSH host keys, not TLS. The client shows the node's host key fingerprint on the first connection.
