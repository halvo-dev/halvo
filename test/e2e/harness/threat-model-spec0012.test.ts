// SPEC-0012 wiring (TASK-0119): the release fuzz targets in `task attack`
// (D46(6)), the shellcheck and bats job on four distributions (D36), the
// fresh-VM job under KVM with the exact tooling of docs/licenses.md (D38(14),
// D46(7), D47(4)) and actionlint over every workflow (D46(3)).
//
// The threat-row byte and hash pins that lived here were removed by
// TASK-0350 (SPEC-0015 D35); tools/attackcheck checks the threat model and
// the walk-through structurally.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, it } from "node:test";
import { fullPlan } from "./ci-plan.ts";
import { REPO_ROOT } from "./run-state.ts";

const read = (path: string) => readFileSync(join(REPO_ROOT, path), "utf8");

/** The body of one top-level key (task or CI job): from its line to the next sibling. */
function block(text: string, name: string): string {
  const all = text.split("\n");
  const start = all.indexOf(`  ${name}:`);
  assert.notEqual(start, -1, `${name} exists`);
  const end = all.findIndex((l, i) => i > start && /^ {2}[a-z][\w:-]*:$/.test(l));
  return all.slice(start, end === -1 ? undefined : end).join("\n");
}

describe("SPEC-0012 wiring (AC-09, D36, D46, D47)", () => {
  const tasks = read("Taskfile.yml");
  const ci = read(".github/workflows/ci.yml");
  const licenses = read("docs/licenses.md");
  const script = read("test/install/fresh-vm.sh");

  it("task attack fuzzes the release verifier's three parsers (D46(6))", () => {
    const attack = block(tasks, "attack");
    for (const target of ["FuzzMinisignSignature", "FuzzReleaseManifest", "FuzzChannelIndex"]) {
      assert.match(attack, new RegExp(`^ {8}- ${target}$`, "m"), target);
      const fuzz = read("internal/shared/release/fuzz_test.go");
      assert.match(fuzz, new RegExp(`^func ${target}\\(f \\*testing\\.F\\)`, "m"), `${target} exists`);
    }
  });

  it("shellcheck 0.11.0 and bats run on the four distributions in containers (D36)", () => {
    const job = block(ci, "install-scripts");
    // TASK-0349: the planner's full distro list (harness/ci-plan.ts).
    assert.match(job, /distro: \$\{\{ fromJSON\(needs\.changes\.outputs\.distro\) \}\}/);
    assert.deepEqual(fullPlan("distro"), ["ubuntu:24.04", "ubuntu:26.04", "debian:12", "debian:13"]);
    assert.match(job, /run: task test:install DISTROS="\$DISTRO"/);
    assert.match(job, /sha256sum -c -/);
    assert.match(ci, /SHELLCHECK_VERSION: v0\.11\.0\n/);
    assert.ok(licenses.includes("`shellcheck` 0.11.0"), "the docs/licenses.md exception");
    const task = block(tasks, "test:install");
    assert.match(task, /grep -qx 'version: 0\.11\.0'/);
    assert.match(task, /shellcheck deploy\/install\/\*\.sh deploy\/compose\/\*\.sh test\/install\/\*\.sh/);
    assert.match(task, /bats deploy\/install\/test/);
    assert.match(task, /ubuntu:24\.04 ubuntu:26\.04 debian:12 debian:13/);
  });

  it("the fresh-VM job runs the same script under KVM with the listed tooling (D38(14), D46(7))", () => {
    const job = block(ci, "fresh-vm");
    assert.match(job, /run: task test:fresh-vm WORK=/);
    assert.match(job, /KERNEL=="kvm"/);
    const snapshot = "https://snapshot.ubuntu.com/ubuntu/20261208T000000Z/";
    assert.ok(job.includes(`"URIs: ${snapshot}"`), "the Ubuntu archive snapshot in CI");
    assert.ok(licenses.includes(`](${snapshot}dists/`), "the Ubuntu archive snapshot in docs/licenses.md");
    const packages = /^ {10}packages=\(([^\n]+)\)$/m.exec(job)?.[1];
    assert.ok(packages, "the fresh-VM tooling package pins");
    assert.ok(job.includes('install --download-only -y --no-install-recommends "${packages[@]}"'));
    assert.ok(job.includes('install --no-download -y --no-install-recommends "${packages[@]}"'));
    for (const [pkg, version] of [
      ["qemu-system-x86", "1:8.2.2+ds-0ubuntu1.20"],
      ["cloud-image-utils", "0.33-1"],
    ] as const) {
      assert.ok(packages.split(/\s+/).includes(`${pkg}=${version}`), `${pkg} pinned for download and install in CI`);
      assert.ok(licenses.includes(`\`${pkg}\` \`${version}\``), `${pkg} ${version} in docs/licenses.md`);
    }
    assert.match(block(tasks, "test:fresh-vm"), /test\/install\/fresh-vm\.sh all "\{\{\.WORK\}\}"/);
    // The cloud image is the one docs/licenses.md pins.
    const sha = /^IMAGE_SHA256="([0-9a-f]{64})"$/m.exec(script)?.[1];
    const url = /^IMAGE_URL="(\S+)"$/m.exec(script)?.[1];
    assert.ok(sha !== undefined && url !== undefined);
    assert.ok(licenses.includes(`SHA-256 \`${sha}\``), "image SHA-256 in docs/licenses.md");
    assert.ok(url.includes("release-20261017"), "image release 20261017");
    // KVM only, never TCG (D38(14)).
    assert.match(script, /accel=kvm/);
    assert.doesNotMatch(script, /accel=tcg/);
  });

  it("test keys stay test keys: tagged builds, the git-ignored key file removed, no production key", () => {
    assert.match(script, /-tags halvo_testkeys,halvo_e2e/);
    assert.match(script, /zz_testkeys\.go/);
    assert.match(script, /trap remove_testkeys EXIT/);
    assert.doesNotMatch(script, /HALVO_RELEASE_KEYS=\("RW/, "no key literal in the script");
    assert.doesNotMatch(ci, /secrets\.[A-Z_]*(MINISIGN|RELEASE|SIGN)/);
  });

  it("actionlint checks every workflow (D46(3), D47(4))", () => {
    assert.match(
      block(tasks, "lint"),
      /- go run github\.com\/rhysd\/actionlint\/cmd\/actionlint@v1\.7\.7 \.github\/workflows\/\*\.yml\n/,
    );
  });
});
