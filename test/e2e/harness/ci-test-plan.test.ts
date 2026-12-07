import assert from "node:assert/strict";
import { it } from "node:test";
import { assertE2ERunners, assertFuzzTarget, assertSelfHostedGoCachePolicy, assertTaggedSuite, assertVerifiedBefore, invocation, shellWords } from "./ci-test-plan.ts";

// Task: TASK-0351 AC-06
it("reads tagged suite properties through sudo and AC instrumentation", () => {
  const command = 'go run ./tools/accheck run -format gotest -- sudo -n env "HALVO_EXPECT_USERLAND_PROXY=${HALVO_EXPECT_USERLAND_PROXY:-}" go test ./internal/daemon/... -tags=halvo_restic,halvo_root -count=1';
  assert.equal(assertTaggedSuite([command], "./internal/daemon/...", "halvo_root,halvo_restic", true), 0);
  assert.equal(invocation(command).env.HALVO_EXPECT_USERLAND_PROXY, "${HALVO_EXPECT_USERLAND_PROXY:-}");
  assert.deepEqual(shellWords('env NAME="space value" go test -run \'^TestA$\''), ["env", "NAME=space value", "go", "test", "-run", "^TestA$"]);
  assertTaggedSuite(['env SETTING=value sudo -u root go test -count 1 -tags halvo_root -timeout=2400s ./internal/daemon/...'], "./internal/daemon/...", "halvo_root", true, "40m");
});

// Task: TASK-0351 AC-06
it("keeps the dedicated real-engine fuzz target and tag independent of flag ordering", () => {
  assertFuzzTarget(['go test ./internal/panel/databases -fuzz=\'^FuzzDatabaseIdentifiers$\' -tags=halvo_dbhost -run \'^$\''], "./internal/panel/databases", "halvo_dbhost", "FuzzDatabaseIdentifiers");
  assert.throws(() => assertFuzzTarget(['go test ./internal/panel/databases -fuzz \'^FuzzOther$\' -tags=halvo_dbhost -run \'^$\''], "./internal/panel/databases", "halvo_dbhost", "FuzzDatabaseIdentifiers"));
});

// Task: TASK-0351 AC-02
it("checks cache policy per runner and setup step instead of counting YAML strings", () => {
  const step = { uses: "actions/setup-go@fixture", with: { cache: "false" } };
  assertSelfHostedGoCachePolicy([{ jobs: { local: { "runs-on": ["self-hosted"], steps: [step] } } }]);
  assertSelfHostedGoCachePolicy([{ jobs: { hosted: { "runs-on": "ubuntu-24.04", steps: [{ uses: "actions/setup-go@fixture" }] } } }]);
  assert.throws(() => assertSelfHostedGoCachePolicy([{ jobs: { local: { "runs-on": ["self-hosted"], steps: [{ uses: "actions/setup-go@fixture" }] } } }]));
});

// Task: TASK-0351 AC-06
it("refuses lost tags, stale cache policy, root execution or suite scope", () => {
  for (const command of [
    "go test -count=1 ./internal/daemon/...",
    "sudo go test -tags halvo_root ./internal/daemon/...",
    "go test -tags halvo_root -count=1 ./internal/daemon/...",
    "sudo go test -tags halvo_root -count=1 ./internal/shared/...",
  ]) assert.throws(() => assertTaggedSuite([command], "./internal/daemon/...", "halvo_root", true), command);
});

// Task: TASK-0351 AC-06
it("refuses unverified tests and resolves the real external-state policy", () => {
  const commands = ["go run ./tools/binaries fetch", "sudo env PATH=$PATH go run ./tools/ci/testselect go -tags halvo_root,halvo_restic -- ./internal/daemon/..."];
  const suite = assertTaggedSuite(commands, "./internal/daemon/...", "halvo_root,halvo_restic", true);
  assertVerifiedBefore(commands, suite);
  assert.throws(() => assertVerifiedBefore([...commands].reverse(), 0));
  assert.throws(() => assertVerifiedBefore([commands[1] ?? ""], 0));
  assertE2ERunners("e2e");
});
