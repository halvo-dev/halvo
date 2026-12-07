# test/eggs – egg fixtures of the deterministic E2E suite

Fixtures of SPEC-0002 AC-40 and AC-42 (TASK-0020). They use only local test
images, which the daemon runs as exact, local-only images (`--allowed-image`,
D15); nothing is pulled. `task test:image` builds both images.

| File | Format | Used by |
|---|---|---|
| `halvo-test-server.egg.json` | `halvo.egg/v1` (native) | M1 flow (AC-42) and the egg flow: `halvo/test-server:m1`, no install script, `server.properties` patched with `server-port = {{server.container_port}}` |
| `test-ptdl-v2.json` | `PTDL_v2` | egg flow (AC-40): install script in `halvo/test-installer:m2` that prints two hidden values (`HALVO_E2E_HIDDEN_LONG`, `HALVO_E2E_HIDDEN_ONE`) for the redaction checks (D41, AC-43), and a `HALVO_TEST_GREETING` variable that sets the test server's ready line |
| `test-ptdl-v2-failing.json` | `PTDL_v2` | failure path of AC-40: the install script exits 3 until the egg is edited |

Rules for these files (checked by `test/e2e/harness/egg-fixtures.test.ts`):

- They contain no `~` and no backtick: the suite draws the one-byte hidden value from these characters, and the artifact scan looks for it next to the variable's name (`harness/redact.ts`).
- Install scripts use LF only and are never templated (SPEC-0002 D3).
- They are written for Halvo's tests; no community egg is copied here. The community eggs of the online suite come from the importer corpus (`internal/panel/eggs/importer/testdata/corpus/`, TASK-0017).
