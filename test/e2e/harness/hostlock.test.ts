// Unit tests of the host lock's pure decisions (node --test, no Docker host).

import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { describeHolder, type Holder, holderLabels, isStale, parseHolder } from "./hostlock.ts";

const holder: Holder = {
  run: "32eb145c",
  pid: 4199,
  host: "mac",
  repo: "/work/halvo",
  since: "2026-11-26T15:19:13.000Z",
};

const asLabels = (h: Holder) =>
  Object.fromEntries(
    holderLabels(h).map((l) => [l.slice(0, l.indexOf("=")), l.slice(l.indexOf("=") + 1)]),
  );

describe("host lock", () => {
  it("reads back the holder it labels the lock with", () => {
    assert.deepEqual(parseHolder(asLabels(holder)), holder);
  });

  it("treats a lock without a valid holder as unlabelled", () => {
    assert.equal(parseHolder(null), undefined);
    assert.equal(parseHolder({}), undefined);
    assert.equal(parseHolder({ ...asLabels(holder), "halvo.e2e.pid": "x" }), undefined);
    assert.equal(parseHolder({ ...asLabels(holder), "halvo.e2e.run": "" }), undefined);
  });

  it("is stale only without a holder or with a dead process of this machine", () => {
    const dead = () => false;
    const living = () => true;
    assert.equal(isStale(undefined, "mac", living), true);
    assert.equal(isStale(holder, "mac", dead), true);
    assert.equal(isStale(holder, "mac", living), false);
    assert.equal(isStale(holder, "other", dead), false, "another machine's process is not judged");
  });

  it("names the holder in the waiting message", () => {
    assert.match(describeHolder(holder), /run 32eb145c \(pid 4199 on mac, \/work\/halvo, since /);
    assert.equal(describeHolder(undefined), "an unlabelled lock");
  });
});
