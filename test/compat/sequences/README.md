# Call sequences of the integrations

Each file has the requests that one integration sends to a panel, from an empty shop or bot to the end of a service. `test/compat/replay` sends them to Halvo in both dialects (SPEC-0016 § Test strategy). `test/e2e/specs/parity-v1-admin-integrations.spec.ts` sends those of WHMCS and Nodeactyl to a shipped panel whose node is a real daemon with real containers.

Nobody recorded these requests, with one exception: a real Pelican 1.0.0 was asked on 2026-12-29 what it does with limits outside of `limits`. It answers 200 and ignores them, while Pterodactyl 1.15.3 applies them. `sources` lists the public documentation that was read (2026-12-29), `documented` what it says and `assumed` what had to be filled in. The basis of a single step is one of:

| `basis` | Meaning |
|---|---|
| `documented` | The documentation of the integration names this action. |
| `SPEC-0016` | The method and the path are in the call list of SPEC-0016, not in the documentation. |
| `assumed` | Neither names it. The step checks the state after the one before, or fills a gap. |

The other fields of a step:

- `only`: the dialect of the step, both without it
- `key`: a key of the recorder's data set, by default `app`, which may do everything on the application API
- `request`, `body`, `status`: the request and the status of the answer
- `expect`: values by their path in the answer. `*` is any value but null, `length` at the end of a path the length of a list, and `id=7` in a path the element of a list with this attribute.
- `save`: values of the answer for later steps

`{name}` stands for a saved value or one of the data set, `{name|text}` for the same value as text. The data set has what differs from one run to the next, such as the `image` of the servers, the `node_count` and the `admin_email`.
