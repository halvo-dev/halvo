// Audit WEB-03 (TASK-0244): React Compiler leaves a function uncompiled (no
// memoization) when it hits a construct it does not support, for example
// `try … finally`, and the build says nothing. This script builds the app with
// the compiler logger (HALVO_REACT_COMPILER_LOG, vite.config.ts), counts the
// skipped functions per file and reason, and fails when a file skips more
// functions for a reason than the committed baseline allows. Fewer is fine;
// `--update` writes the new counts so the baseline only ever shrinks.
//
// Usage: node scripts/compiler-check.mjs [--update]
// Exit codes: 0 = no new skips, 1 = new skips (listed), 2 = build failed.
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const appDir = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const baselinePath = join(appDir, "scripts", "compiler-baseline.json");
const update = process.argv.includes("--update");

/** The reason without call-site details, so the key is stable across edits. */
function reasonKey(reason) {
  return String(reason ?? "unknown")
    .split("\n")[0]
    .replace(/\s+\(\d+:\d+\)$/u, "")
    .slice(0, 120);
}

const work = mkdtempSync(join(tmpdir(), "halvo-compiler-check-"));
try {
  const log = join(work, "events.jsonl");
  writeFileSync(log, "");
  const vite = join(appDir, "node_modules", "vite", "bin", "vite.js");
  const build = spawnSync(
    process.execPath,
    [vite, "build", "--logLevel", "error", "--emptyOutDir", "--outDir", join(work, "dist")],
    {
      cwd: appDir,
      env: { ...process.env, HALVO_REACT_COMPILER_LOG: log },
      stdio: ["ignore", "ignore", "inherit"],
    },
  );
  if (build.status !== 0) {
    console.error(`compiler-check: vite build failed (exit ${build.status})`);
    process.exit(2);
  }

  // The router's code splitting compiles some files twice; count each function once.
  const seen = new Set();
  const counts = {};
  let compiled = 0;
  for (const line of readFileSync(log, "utf8").split("\n")) {
    if (line === "") continue;
    const event = JSON.parse(line);
    const file = relative(appDir, String(event.file ?? "unknown").split("?")[0]);
    const key = `${event.kind}\0${file}\0${event.line}\0${event.reason}`;
    if (seen.has(key)) continue;
    seen.add(key);
    if (event.kind === "CompileSuccess") {
      compiled += 1;
      continue;
    }
    const reason = reasonKey(event.reason);
    counts[file] ??= {};
    counts[file][reason] = (counts[file][reason] ?? 0) + 1;
  }
  const skipped = Object.values(counts)
    .flatMap((byReason) => Object.values(byReason))
    .reduce((sum, n) => sum + n, 0);
  console.log(`compiler-check: ${compiled} functions compiled, ${skipped} skipped`);

  const sorted = Object.fromEntries(
    Object.keys(counts)
      .sort()
      .map((file) => [
        file,
        Object.fromEntries(
          Object.keys(counts[file])
            .sort()
            .map((r) => [r, counts[file][r]]),
        ),
      ]),
  );
  if (update) {
    writeFileSync(baselinePath, `${JSON.stringify(sorted, null, 2)}\n`);
    console.log(`compiler-check: wrote ${relative(appDir, baselinePath)}`);
    process.exit(0);
  }

  const baseline = JSON.parse(readFileSync(baselinePath, "utf8"));
  const regressions = [];
  let improved = 0;
  for (const [file, byReason] of Object.entries(sorted)) {
    for (const [reason, n] of Object.entries(byReason)) {
      const allowed = baseline[file]?.[reason] ?? 0;
      if (n > allowed) regressions.push(`${file}: ${n} > ${allowed} × ${reason}`);
    }
  }
  for (const [file, byReason] of Object.entries(baseline)) {
    for (const [reason, n] of Object.entries(byReason)) {
      if ((sorted[file]?.[reason] ?? 0) < n) improved += 1;
    }
  }
  if (regressions.length > 0) {
    console.error("compiler-check: functions the compiler now skips (new against the baseline):");
    for (const line of regressions) console.error(`  ${line}`);
    console.error(
      "Rewrite them so they compile (for try/finally: move the mutation into useMutation or a helper outside the component).",
    );
    process.exit(1);
  }
  if (improved > 0) {
    console.log(
      `compiler-check: ${improved} baseline entries improved; run with --update to lock them in`,
    );
  }
} finally {
  rmSync(work, { recursive: true, force: true });
}
