// Unit tests of the transfer harness helpers (node --test, no stack; TASK-0310).

import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { findEntries } from "./transfers.ts";

const DIR = "/srv/halvo-e2e-n2/run/servers/srv_x/data";
const gone = async () => false;
const there = async () => true;

describe("findEntries (T-X01: a claimed tree the daemon purges during the check)", () => {
  it("lists the entries of a successful walk", async () => {
    const r = { code: 0, stdout: `${DIR}/a\n${DIR}/b\n`, stderr: "" };
    assert.deepEqual(await findEntries(DIR, r, there), [`${DIR}/a`, `${DIR}/b`]);
  });

  it("is empty when the directory vanished before the walk (the CI failure)", async () => {
    const r = {
      code: 1,
      stdout: "",
      stderr: `find: ‘${DIR}’: No such file or directory\n`,
    };
    assert.deepEqual(await findEntries(DIR, r, gone), []);
  });

  it("keeps what the walk saw before the tree vanished, so the caller's check still fails", async () => {
    const r = {
      code: 1,
      stdout: `${DIR}/escaped\n`,
      stderr: `find: ${DIR}/escaped/x: No such file or directory\n`,
    };
    assert.deepEqual(await findEntries(DIR, r, gone), [`${DIR}/escaped`]);
  });

  it("throws when the directory still exists after a vanished-path error", async () => {
    const r = { code: 1, stdout: "", stderr: `find: ‘${DIR}/x’: No such file or directory\n` };
    await assert.rejects(findEntries(DIR, r, there), /listing .* failed \(exit 1\)/);
  });

  it("throws on any other error, even when the directory is gone", async () => {
    for (const stderr of [
      "Error response from daemon: container halvo-e2e-n2 is not running\n",
      `find: ‘${DIR}’: Permission denied\n`,
      "",
    ]) {
      await assert.rejects(findEntries(DIR, { code: 1, stdout: "", stderr }, gone), /failed/);
    }
  });
});
