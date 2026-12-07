# halvod.env as node.sh writes it

The `halvod.env` files `node.sh` writes on a fresh node for the three
data-path TLS choices of SPEC-0012 D52, with the test root removed:

- `self-signed.env`: no TLS option (the self-signed certificate in
  `/etc/halvo/halvod-tls/`),
- `files.env`: `--tls-cert /srv/tls/node.crt --tls-key /srv/tls/node.key`,
- `acme.env`: `--tls-acme-domain node1.example.com` (listener on port 443).

`node.bats` checks that `node.sh` writes exactly these bytes, and
`internal/daemon/platform/config` (`TestNodeShEnvParses`) checks that
`halvod run` accepts each of them, so a fresh node never restart-loops on
its TLS settings.
