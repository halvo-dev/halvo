// node --test reporter for tools/accheck run (SPEC-0015 D15, TASK-0139):
// TAP 13 with a YAML block holding every test's type and location, which
// node's built-in TAP reporter prints only for failures. Suites (describe)
// are marked type 'suite'; skips and todos carry their directive.

function title(name) {
  return String(name).replace(/[\r\n]+/g, " ").replace(/\\/g, "\\\\").replace(/#/g, "\\#");
}

export default async function* tapWithLocations(source) {
  yield "TAP version 13\n";
  let n = 0;
  for await (const event of source) {
    if (event.type !== "test:pass" && event.type !== "test:fail") {
      continue;
    }
    const d = event.data;
    n++;
    let directive = "";
    if (d.skip !== undefined && d.skip !== false) {
      directive = " # SKIP";
    } else if (d.todo !== undefined && d.todo !== false) {
      directive = " # TODO";
    }
    const status = event.type === "test:pass" ? "ok" : "not ok";
    const type = d.details?.type === "suite" ? "suite" : "test";
    let out = `${status} ${n} - ${title(d.name)}${directive}\n  ---\n  type: '${type}'\n`;
    if (d.file !== undefined) {
      out += `  location: '${d.file}:${d.line ?? 0}:${d.column ?? 0}'\n`;
    }
    yield `${out}  ...\n`;
  }
  yield `1..${n}\n`;
}
