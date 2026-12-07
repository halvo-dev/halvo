import assert from "node:assert/strict";
import { test } from "node:test";
import { licenseAllowed, readAllowedLicenses } from "./bot-license-policy.mjs";

test("D81 permits exactly the two non-shipped vec3 versions", () => {
  for (const key of ["vec3@0.1.10", "vec3@0.2.0"]) {
    assert.equal(licenseAllowed(key, "BSD", ["MIT"], "non-shipped-tooling"), true);
    assert.equal(licenseAllowed(key, "BSD", ["MIT"]), false);
    assert.equal(licenseAllowed(key, "unknown", ["MIT"]), false);
  }
});

test("ambiguous BSD is rejected for every other package and version", () => {
  for (const key of ["vec3@0.1.9", "vec3@0.2.1", "vec3@0.3.0", "other@0.1.10", "@other/vec3@0.2.0", "vec3@0.2.0-extra"]) {
    assert.equal(licenseAllowed(key, "BSD", ["MIT"]), false);
    assert.equal(licenseAllowed(key, "BSD", ["MIT", "BSD"]), false);
    assert.equal(licenseAllowed(key, "BSD", ["MIT", "BSD"], "non-shipped-tooling"), false);
  }
  assert.equal(licenseAllowed("other@1.0.0", "MIT", ["MIT"]), true);
  assert.equal(licenseAllowed("other@1.0.0", "CC0-1.0", ["MIT"]), false);
  assert.equal(licenseAllowed("other@1.0.0", "CC0-1.0", ["MIT", "CC0-1.0"]), false);
  assert.equal(licenseAllowed("other@1.0.0", "CC0-1.0", ["MIT", "CC0-1.0"], "non-shipped-tooling"), true);
});

test("allowlist parser uses only the first table column", () => {
  const markdown = "## Allowed licenses\n\nProse mentions `GPL-3.0`.\n\n| License | Note |\n|---|---|\n| `MIT` | note mentions `BSD` |\n| `BSD-2-Clause`, `BSD-3-Clause` | `Other` is not approved |\n\n## Components chosen so far\n| `Unlicense` | unrelated table |\n";
  assert.deepEqual(readAllowedLicenses(markdown), ["MIT", "BSD-2-Clause", "BSD-3-Clause"]);
  assert.throws(() => readAllowedLicenses("## Other\n| `MIT` | text |"));
});

test("D83 keeps CC0 out of shipped code and 0BSD generally allowed", () => {
  for (const scope of [undefined, "shipped", "non-shipped-tooling"]) {
    assert.equal(licenseAllowed("tool@1.0.0", "0BSD", ["0BSD"], scope), true);
    assert.equal(licenseAllowed("tool@1.0.0", "CC0-1.0", ["CC0-1.0"], scope), scope === "non-shipped-tooling");
  }
});
