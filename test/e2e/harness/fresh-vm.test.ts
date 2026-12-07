// TASK-0234: test/install/fresh-vm.sh returns values through command
// substitution (img=$(cloud_image)); a progress line on stdout ended up in
// the backing-image path on a cold cache ("Unknown protocol '[fresh-vm 11'").
// The helpers are taken from the script and run with stubbed curl and
// sha256sum, so the cache-miss path is exercised without a download.

import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { it } from "node:test";
import { REPO_ROOT } from "./run-state.ts";

const script = readFileSync(join(REPO_ROOT, "test/install/fresh-vm.sh"), "utf8");

// fn returns the definition of a top-level shell function: one line, or up
// to the first closing brace in column 0.
function fn(name: string): string {
  const lines = script.split("\n");
  const start = lines.findIndex((l) => l.startsWith(`${name}() {`));
  assert.ok(start >= 0, `${name}() in fresh-vm.sh`);
  if (lines[start].trimEnd().endsWith("}")) return lines[start];
  const end = lines.findIndex((l, i) => i > start && l === "}");
  assert.ok(end > start, `end of ${name}()`);
  return lines.slice(start, end + 1).join("\n");
}

it("cloud_image prints only the image path on stdout, also on a cache miss", () => {
  const dir = mkdtempSync(join(tmpdir(), "halvo-fresh-vm-"));
  try {
    const bin = join(dir, "bin");
    spawnSync("mkdir", ["-p", bin]);
    writeFileSync(
      join(bin, "curl"),
      '#!/usr/bin/env bash\nwhile (($#)); do [[ $1 == -o ]] && { shift; printf img >"$1"; }; shift; done\n',
    );
    writeFileSync(join(bin, "sha256sum"), "#!/usr/bin/env bash\ncat >/dev/null\nexit 0\n");
    chmodSync(join(bin, "curl"), 0o755);
    chmodSync(join(bin, "sha256sum"), 0o755);
    const body = [
      "set -euo pipefail",
      fn("say"),
      fn("die"),
      fn("cloud_image"),
      `CACHE=${JSON.stringify(join(dir, "cache"))}`,
      "IMAGE_URL=https://example.invalid/noble.img",
      "IMAGE_SHA256=0",
      'img=$(cloud_image); printf "%s" "$img"',
    ].join("\n");
    const run = spawnSync("bash", ["-c", body], {
      encoding: "utf8",
      env: { ...process.env, PATH: `${bin}:${process.env.PATH}` },
    });
    assert.equal(run.status, 0, run.stderr);
    assert.equal(run.stdout, join(dir, "cache", "noble.img"));
    assert.match(run.stderr, /\[fresh-vm \d\d:\d\d:\d\d\] downloading the Ubuntu 24\.04 cloud image/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

it("say logs to stderr", () => {
  assert.match(fn("say"), />&2; }$/);
});
