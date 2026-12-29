import assert from "node:assert/strict";
import { test } from "node:test";
import { checkEntryBudget, LOGIN_BYTES_LIMITS, staticGraph } from "./entry-budget.ts";

function chunk(fileName, ids, imports = [], code = "") {
  return {
    fileName,
    isEntry: fileName === "entry.js",
    code,
    imports,
    dynamicImports: [],
    modules: Object.fromEntries(ids.map((id) => [id, { renderedLength: 0 }])),
  };
}
function bundle() {
  return [
    chunk("entry.js", ["/src/main.tsx"], ["shared.js"]),
    chunk("shared.js", ["/react.js", "/src/routes/-app-entry.tsx"]),
    chunk("login.js", ["/src/routes/login/index.tsx?tsr-split=component"], ["shared.js"]),
    chunk("en.js", ["/src/locales/en/messages.po?signed-out"]),
    chunk("de.js", ["/src/locales/de/messages.po?signed-out"]),
    chunk("en-signed-in.js", ["/src/locales/en/messages.po?signed-in"]),
    chunk("de-signed-in.js", ["/src/locales/de/messages.po?signed-in"]),
    chunk("console.js", ["/node_modules/@xterm/xterm/lib/xterm.mjs"]),
  ];
}

// Task: TASK-0437 AC-01
// Task: TASK-0437 AC-02
test("counts shared and transitive scripts once; leaves route-only modules lazy", () => {
  assert.deepEqual(checkEntryBudget(bundle()).scripts, { en: 4, de: 4 });
  assert.deepEqual(
    [...staticGraph(bundle(), ["entry.js", "login.js"])],
    ["entry.js", "shared.js", "login.js"],
  );
});

test("accepts the exact decoded-byte boundary and refuses the next byte", () => {
  const chunks = bundle();
  chunks[0].code = "x".repeat(350_000);
  assert.equal(checkEntryBudget(chunks).entryBytes, 350_000);
  chunks[0].code += "x";
  assert.throws(() => checkEntryBudget(chunks), /350001 decoded bytes > 350000/);
});

test("also limits the application chunk behind the bootstrap", () => {
  const chunks = bundle();
  chunks[1].code = "x".repeat(350_001);
  assert.throws(() => checkEntryBudget(chunks), /Application budget/);
});

// Task: TASK-0437 AC-02
test("limits each complete decoded graph at the exact boundary, including catalog and shared chunks", () => {
  for (const locale of ["en", "de"]) {
    const chunks = bundle();
    chunks[1].imports.push("shared-a.js", "shared-b.js");
    chunks.push(chunk("shared-a.js", [], [], "x".repeat(300_000)));
    const shared = chunk("shared-b.js", [], [], "x".repeat(300_000));
    chunks.push(shared);
    const catalog = chunks.find((item) => item.fileName === `${locale}.js`);
    catalog.code = "x".repeat(LOGIN_BYTES_LIMITS[locale] - 600_000);
    assert.equal(checkEntryBudget(chunks).decodedBytes[locale], LOGIN_BYTES_LIMITS[locale]);
    // Every ordinary chunk remains under 350 KB and the graph below 40
    // requests: only the total guard can reject this one-byte regression.
    shared.code += "x";
    assert.throws(() => checkEntryBudget(chunks), new RegExp(`Login bytes budget \\(${locale}\\)`));
  }
});

test("accepts 40 scripts and refuses 41, including transitive dependencies", () => {
  const chunks = bundle();
  for (let n = 0; n < 36; n++) {
    const name = `part-${n}.js`;
    chunks[1].imports.push(name);
    chunks.push(chunk(name, []));
  }
  assert.equal(checkEntryBudget(chunks).scripts.en, 40);
  chunks[1].imports.push("extra.js");
  chunks.push(chunk("extra.js", []));
  assert.throws(() => checkEntryBudget(chunks), /41 scripts > 40/);
});

// Task: TASK-0688 AC-01
test("rejects eager console, editor, chart and font modules and the activity catalog", () => {
  for (const module of [
    "/node_modules/@xterm/xterm/index.js",
    "/node_modules/@codemirror/view/index.js",
    "/src/components/charts/chart.tsx",
    "/src/features/console/fonts/fira.ts",
    "/web/api-client/src/activity.ts",
  ]) {
    const chunks = bundle();
    chunks[1].modules[module] = { renderedLength: 1 };
    assert.throws(() => checkEntryBudget(chunks), /route-only module loaded/);
  }
});

test("inspects inlined module IDs as well as modules with rendered lengths", () => {
  const chunks = bundle();
  chunks[1].moduleIds = ["/src/components/charts/chart.tsx"];
  assert.throws(() => checkEntryBudget(chunks), /route-only module loaded/);
});

test("rejects production mocks, missing split boundaries and eager catalogs", () => {
  const mocks = bundle();
  mocks.push(chunk("mock.js", ["/src/mocks/browser.ts"]));
  assert.throws(() => checkEntryBudget(mocks), /contains mock code/);
  // Task: TASK-0602 AC-02
  for (const locale of ["en-XA", "ar-XB"]) {
    const pseudo = bundle();
    pseudo[1].code = `const locale=${JSON.stringify(locale)};`;
    assert.throws(() => checkEntryBudget(pseudo), /contains a pseudo-locale: shared.js/);
  }
  assert.throws(
    () => checkEntryBudget(bundle().filter((item) => item.fileName !== "login.js")),
    /lazy login component missing/,
  );
  // Task: TASK-0690 AC-03
  for (const file of ["de.js", "de-signed-in.js"]) {
    assert.throws(
      () => checkEntryBudget(bundle().filter((item) => item.fileName !== file)),
      /separate de catalog missing/,
    );
  }
  const whole = bundle().filter((item) => item.fileName !== "en-signed-in.js");
  whole[3].modules["/src/locales/en/messages.po?signed-in"] = { renderedLength: 1 };
  assert.throws(() => checkEntryBudget(whole), /separate en catalog missing/);
  for (const file of ["en.js", "en-signed-in.js"]) {
    const eager = bundle();
    eager[0].imports.push(file);
    assert.throws(() => checkEntryBudget(eager), /en catalog is eagerly loaded/);
  }
});
