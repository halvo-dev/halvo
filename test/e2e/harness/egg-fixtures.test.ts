// Unit tests of the egg fixtures in test/eggs (node --test, no stack).
//
// The one-byte hidden value of the egg flow is drawn from characters these
// files never contain, so the anchored artifact scan cannot be confused by
// the fixtures themselves (redact.ts, SPEC-0002 AC-43).

import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, it } from "node:test";
import { EGG_FIXTURES_DIR } from "./run-state.ts";

const files = readdirSync(EGG_FIXTURES_DIR).filter((f) => f.endsWith(".json"));
const ONE_BYTE_CHOICES = ["~", "`"];

describe("test/eggs fixtures", () => {
  it("exist", () => {
    assert.deepEqual(files.sort(), [
      "halvo-test-server.egg.json",
      "test-ptdl-v2-failing.json",
      "test-ptdl-v2.json",
    ]);
  });

  for (const file of files) {
    const text = readFileSync(join(EGG_FIXTURES_DIR, file), "utf8");
    const doc = JSON.parse(text) as Record<string, unknown>;

    it(`${file} contains none of the one-byte secret characters`, () => {
      for (const c of ONE_BYTE_CHOICES) {
        assert.ok(!text.includes(c), `${file} contains ${JSON.stringify(c)}`);
      }
    });

    it(`${file} uses only the local test images`, () => {
      const refs = text.match(/halvo\/test-[a-z]+:[a-z0-9]+/g) ?? [];
      assert.ok(refs.length > 0);
      for (const ref of refs) {
        assert.ok(["halvo/test-server:m1", "halvo/test-installer:m2"].includes(ref), ref);
      }
      assert.ok(!/ghcr\.io|docker\.io|https?:\/\//.test(text), `${file} reaches the internet`);
    });

    it(`${file} has an LF-only install script, if any`, () => {
      const scripts = doc.scripts as { installation?: { script?: string } } | undefined;
      const script =
        scripts?.installation?.script ??
        (doc.install as { script?: string } | null | undefined)?.script;
      if (script !== undefined) {
        assert.ok(!script.includes("\r"));
        assert.ok(script.startsWith("#!/bin/ash\n"));
      }
    });
  }

  it("the PTDL_v2 egg prints both hidden values for the redaction checks", () => {
    const doc = JSON.parse(readFileSync(join(EGG_FIXTURES_DIR, "test-ptdl-v2.json"), "utf8")) as {
      scripts: { installation: { script: string } };
      variables: Array<{ env_variable: string; user_viewable: boolean }>;
    };
    const script = doc.scripts.installation.script;
    assert.match(script, /^echo "long=\$\{HALVO_E2E_HIDDEN_LONG\}"$/m);
    assert.match(script, /^echo "one=\$\{HALVO_E2E_HIDDEN_ONE\}"$/m);
    const hidden = doc.variables.filter((v) => !v.user_viewable).map((v) => v.env_variable);
    assert.deepEqual(hidden, ["HALVO_E2E_HIDDEN_LONG", "HALVO_E2E_HIDDEN_ONE"]);
  });
});
