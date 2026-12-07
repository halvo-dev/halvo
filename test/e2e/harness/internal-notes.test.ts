import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, it } from "node:test";
import { internalFile, internalPath } from "./internal-notes.ts";

const saved = process.env["HALVO_INTERNAL_DIR"];
afterEach(() => {
  if (saved === undefined) delete process.env["HALVO_INTERNAL_DIR"];
  else process.env["HALVO_INTERNAL_DIR"] = saved;
});

function tree(files: Record<string, string>): string {
  const root = mkdtempSync(join(tmpdir(), "halvo-notes-"));
  for (const [p, text] of Object.entries(files)) {
    mkdirSync(join(root, p, ".."), { recursive: true });
    writeFileSync(join(root, p), text);
  }
  return root;
}

// Task: TASK-0324 AC-01
it("resolves a private path at the root first, then under internal-notes", () => {
  delete process.env["HALVO_INTERNAL_DIR"];
  const root = tree({ "specs/a.md": "root", "internal-notes/specs/a.md": "notes", "internal-notes/specs/b.md": "only notes" });
  assert.equal(internalFile("specs/a.md", root).text, "root");
  assert.deepEqual(internalFile("specs/b.md", root), { text: "only notes", skip: false });
  process.env["HALVO_INTERNAL_DIR"] = "elsewhere";
  assert.equal(internalPath("specs/b.md", root), undefined);
});

// Task: TASK-0324 AC-01
it("skips with the tools' line in public mode", () => {
  delete process.env["HALVO_INTERNAL_DIR"];
  const root = tree({ "README.md": "public" });
  assert.deepEqual(internalFile("specs/SPEC-0006-backups.md", root), {
    text: "",
    skip: "internal notes not present: specs/SPEC-0006-backups.md skipped",
  });
});
