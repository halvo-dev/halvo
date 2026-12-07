// TASK-0030: audit the complete standalone lockfile closure against the
// repository allowlist, npm's exact-version metadata and the 14-day cooldown.
// Run from the repository root after installing test/perf/bots.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { licenseAllowed, readAllowedLicenses } from "./bot-license-policy.mjs";

const rootPolicy = await readFile("pnpm-workspace.yaml", "utf8");
const botPolicy = await readFile("test/perf/bots/pnpm-workspace.yaml", "utf8");
const age = Number(rootPolicy.match(/^minimumReleaseAge: (\d+)$/m)?.[1]);
assert.equal(Number(botPolicy.match(/^minimumReleaseAge: (\d+)$/m)?.[1]), age);
assert.equal(age, 20160);
const asOf = new Date(process.argv[2] ?? new Date().toISOString());
assert.ok(Number.isFinite(asOf.getTime()));
const cutoff = asOf.getTime() - age * 60_000;

const text = await readFile("test/perf/bots/pnpm-lock.yaml", "utf8");
// pnpm 12 keeps package-manager pins in the first YAML document; the last
// document is the standalone production dependency graph, including optionals.
const documents = text.split(/^---\s*$/m).filter(part => part.trim());
assert.equal(documents.length, 2, "expected package-manager and dependency documents");
const rootLock = await readFile("pnpm-lock.yaml", "utf8");
assert.equal(documents[0], rootLock.split(/^---\s*$/m).filter(part => part.trim())[0], "inherited pnpm toolchain must match the root exactly");
const keys = documents.flatMap((graph, document) => {
  const packages = graph.split(/^packages:\s*$/m)[1]?.split(/^snapshots:\s*$/m)[0];
  assert.ok(packages, "missing lockfile package graph");
  const entries = [...packages.matchAll(/^  (?:'([^']+)'|([^\s]+)):\n([\s\S]*?)(?=^  \S|$(?![\s\S]))/gm)];
  assert.ok(entries.length > 0, "empty lockfile closure");
  return entries.map(match => ({ match, inherited: document === 0 }));
});
const licenses = await readFile("docs/licenses.md", "utf8");
const allowed = readAllowedLicenses(licenses);
assert.ok(allowed.length > 0, "empty Allowed licenses table");
assert.ok(!allowed.includes("BSD"), "ambiguous BSD must never become generally allowed");
for (const key of ["vec3@0.1.10", "vec3@0.2.0"]) assert.ok(licenses.includes(key), `D81 exception ${key} must be documented`);
const manifest = JSON.parse(await readFile("test/perf/bots/package.json", "utf8"));
assert.equal(manifest.dependencies.mineflayer, "4.39.0");
const metadata = new Map();
const rows = [];
const errors = [];
for (const { match, inherited } of keys) {
  const key = match[1] ?? match[2];
  const at = key.lastIndexOf("@");
  const name = key.slice(0, at), version = key.slice(at + 1);
  assert.match(version, /^\d+\.\d+\.\d+(?:[-+][\w.-]+)?$/);
  const integrity = match[3].match(/integrity: (sha(?:1|256|384|512)-[^}\s]+)/)?.[1];
  assert.ok(integrity, `${key} has no pinned integrity`);
  let data = metadata.get(name);
  if (!data) {
    const response = await fetch(`https://registry.npmjs.org/${encodeURIComponent(name)}`, { signal: AbortSignal.timeout(30_000) });
    assert.equal(response.status, 200, `registry metadata for ${name}`);
    data = await response.json(); metadata.set(name, data);
  }
  const entry = data.versions[version];
  assert.ok(entry, `missing published ${key}`);
  assert.equal(integrity, entry.dist.integrity, `${key} lockfile integrity differs from npm`);
  const released = data.time[version];
  assert.ok(Number.isFinite(Date.parse(released)), `${key} has no release timestamp`);
  // pnpm itself is the existing root toolchain (verified byte-for-byte above),
  // not a newly chosen mineflayer dependency; all its licenses are still audited.
  if (!inherited) assert.ok(Date.parse(released) <= cutoff, `${key} violates the cooldown`);
  const license = entry.license;
  if (!licenseAllowed(key, license, allowed, "non-shipped-tooling")) errors.push(`${key}: ${license} has neither an approved SPDX license nor an exact-version exception`);
  rows.push([name, version, released, license, `https://registry.npmjs.org/${encodeURIComponent(name)}/${version}`, inherited ? "inherited pnpm toolchain" : "benchmark dependency"]);
}
rows.sort((a,b) => a[0].localeCompare(b[0], "en") || a[1].localeCompare(b[1], "en"));
console.log("package\tversion\treleased_at\tlicense\tsource\tscope");
for (const row of rows) console.log(row.join("\t"));
console.error(`Checked ${rows.length} lockfile packages (${keys.filter(k => !k.inherited).length} benchmark dependencies, ${keys.filter(k => k.inherited).length} inherited pnpm toolchain); as of ${asOf.toISOString()}; minimumReleaseAge ${age}.`);
for (const error of errors) console.error(error);
assert.equal(errors.length, 0, "lockfile licenses outside docs/licenses.md allowlist");
