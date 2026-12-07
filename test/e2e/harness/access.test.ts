// Unit tests of the AC-39 scan coverage (harness/access.ts; node --test, no
// stack): every session of the specs declares its access, only privileged
// sessions skip the hidden-value scan, and only the admin may use them.

import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import { loginRefusal, scansHiddenValues, sessionAccess, undeclaredSessions } from "./access.ts";

const SPECS = fileURLToPath(new URL("../specs/", import.meta.url));

describe("AC-39 scan coverage", () => {
  it("every openSession call of the specs declares its access", () => {
    const missing: string[] = [];
    let calls = 0;
    for (const name of readdirSync(SPECS).filter((f) => f.endsWith(".spec.ts"))) {
      const source = readFileSync(join(SPECS, name), "utf8");
      calls += source.match(/\bopenSession\(/g)?.length ?? 0;
      missing.push(...undeclaredSessions(source).map((u) => `${name}:${u}`));
    }
    assert.deepEqual(missing, []);
    assert.ok(calls > 0, "the specs open sessions");
  });

  it("finds a call without access, also across lines and with nested calls", () => {
    const source = [
      'const a = await openSession("a", { access: "nonPrivileged" });',
      'const b = await openSession("b");',
      "const c = await openSession(`c-${tag(1)}`, {",
      '  access: "privileged",',
      "});",
      "const d = await openSession(`d-${tag(2)}`, { nonPrivileged: true });",
    ].join("\n");
    assert.deepEqual(undeclaredSessions(source), [
      '2: openSession("b")',
      "6: openSession(`d-${tag(2)}`, { nonPrivileged: true })",
    ]);
  });

  it("has no default access", () => {
    assert.throws(() => sessionAccess("s", undefined), /needs \{ access/);
    assert.throws(() => sessionAccess("s", {}), /needs \{ access/);
    assert.throws(() => sessionAccess("s", { nonPrivileged: true }), /needs \{ access/);
    assert.throws(() => sessionAccess("s", { access: "admin" }), /needs \{ access/);
    assert.equal(sessionAccess("s", { access: "privileged" }), "privileged");
    assert.equal(sessionAccess("s", { access: "nonPrivileged" }), "nonPrivileged");
  });

  it("scans every session but the privileged ones", () => {
    assert.equal(scansHiddenValues("nonPrivileged"), true);
    assert.equal(scansHiddenValues("privileged"), false);
  });

  it("lets only the admin into a privileged session, and never into a scanned one", () => {
    assert.equal(loginRefusal("s", "privileged", "root", "root"), null);
    assert.equal(loginRefusal("s", "nonPrivileged", "owner", "root"), null);
    assert.match(loginRefusal("s", "privileged", "owner", "root") ?? "", /must be nonPrivileged/);
    assert.match(loginRefusal("s", "nonPrivileged", "root", "root") ?? "", /only to a privileged/);
  });
});
