// TASK-0200: exercise the real Taskfile and Git checks in isolated copies.
// External generators are stubbed here; reproducibility is checked with task gen.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";

const REPO_ROOT = fileURLToPath(new URL("../../../", import.meta.url));
const read = (path: string) => readFileSync(join(REPO_ROOT, path), "utf8");
const stores = [...read("internal/panel/sqlc.yaml").matchAll(/^\s+out: (\S+)/gm)].map(
  (match) => `internal/panel/${match[1]}`,
);

function fixture() {
  const root = mkdtempSync(join(tmpdir(), "halvo-sqlc-check-"));
  const bin = join(root, "bin");
  mkdirSync(bin);
  copyFileSync(join(REPO_ROOT, "Taskfile.yml"), join(root, "Taskfile.yml"));
  // Keep the actual task runner and Git, replacing only the expensive generators.
  writeFileSync(
    join(bin, "go"),
    `#!${process.execPath}\nconst args = process.argv.slice(2).join(" ");\n` +
      `if (!["run ./tools/gen", "generate ./internal/panel"].includes(args)) process.exit(91);\n` +
      `console.log("generator: " + args);\n`,
    { mode: 0o755 },
  );
  const env = { ...process.env, PATH: `${bin}:${process.env.PATH}` };
  function git(...args: string[]) {
    const result = spawnSync("git", args, { cwd: root, env, encoding: "utf8" });
    assert.equal(result.status, 0, result.stderr);
  }
  function write(path: string, content = "package store\n") {
    mkdirSync(dirname(join(root, path)), { recursive: true });
    writeFileSync(join(root, path), content);
  }
  git("init", "--quiet");
  for (const store of stores) write(`${store}/models.go`);
  git("add", "Taskfile.yml", "internal");
  git(
    "-c",
    "user.name=Generator test",
    "-c",
    "user.email=test@example.invalid",
    "commit",
    "--quiet",
    "-m",
    "baseline",
  );
  return {
    root,
    git,
    write,
    check() {
      const result = spawnSync("task", ["gen:check"], { cwd: root, env, encoding: "utf8" });
      const output = result.stdout + result.stderr;
      assert.equal(result.error, undefined, output);
      assert.match(output, /generator: run \.\/tools\/gen/);
      assert.match(output, /generator: generate \.\/internal\/panel/);
      return { status: result.status, output };
    },
    close: () => rmSync(root, { recursive: true, force: true }),
  };
}

describe("panel sqlc generation gate (TASK-0200)", () => {
  it("uses the existing pinned sqlc directive in the same CI check", () => {
    assert.ok(stores.length > 0, "sqlc output directories discovered");
    assert.match(
      read("internal/panel/doc.go"),
      /\/\/go:generate go tool -modfile=\.\.\/\.\.\/tools\/gen\/toolchain.mod sqlc generate -f sqlc.yaml/,
    );
    assert.match(read("tools/gen/toolchain.mod"), /github.com\/sqlc-dev\/sqlc v1\.31\.1\s/);
    assert.match(read(".github/workflows/ci.yml"), /- run: task gen:check\n/);
  });

  it("accepts a clean copy after both generators ran", () => {
    const f = fixture();
    try {
      assert.equal(f.check().status, 0);
    } finally {
      f.close();
    }
  });

  it("rejects a newly staged output removed during regeneration", () => {
    const f = fixture();
    try {
      const path = `${stores[0]}/obsolete.sql.go`;
      f.write(path);
      f.git("add", path);
      rmSync(join(f.root, path));
      const result = f.check();
      assert.notEqual(result.status, 0, result.output);
    } finally {
      f.close();
    }
  });

  for (const store of stores) {
    for (const drift of ["modified", "staged", "deleted", "untracked"] as const) {
      it(`rejects ${drift} output in ${store}`, () => {
        const f = fixture();
        try {
          const path = `${store}/models.go`;
          if (drift === "untracked") f.write(`${store}/new.sql.go`);
          else if (drift === "deleted") rmSync(join(f.root, path));
          else f.write(path, "package store\n// regenerated output\n");
          if (drift === "staged") f.git("add", path);
          const result = f.check();
          assert.notEqual(result.status, 0, result.output);
          assert.match(result.output, /git diff|git ls-files/);
        } finally {
          f.close();
        }
      });
    }
  }
});
