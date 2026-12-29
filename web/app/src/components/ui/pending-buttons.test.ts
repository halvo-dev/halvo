// TASK-0758: a button that waits for the answer to its own press must not be
// natively `disabled`. The browser takes the focus away from a disabled button,
// so after a failure Enter does nothing and the next Tab starts at the top of
// the page (WCAG 2.4.3). Such a button is `aria-busy` and `aria-disabled`, and
// its handler returns while the request runs.
//
// The check reads the source: the condition of `disabled`, also behind a
// `const` of the same file. It looks at elements that render a native button.
// Form fields stay out of it (nobody presses Enter in one to try again), and so
// do menu items, which are no native buttons and close with their menu.
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { type NodePath, parseSync, traverse, types as t } from "@babel/core";
import { describe, expect, it } from "vitest";

const SRC = join(import.meta.dirname, "../..");

/** `file: condition` → why the button does not wait for its own press. */
const ALLOWED: Record<string, string> = {
  "features/files/editor-page.tsx: !connected || restoring":
    "a restore of the server; the save itself is aria-disabled",
  "features/resources/resource-edit-dialog.tsx: busy":
    "a change that the node still applies; the focus moves to the note about it",
};

const BUTTON = /^button$|(?:Button|Trigger|Switch|Toggle)$/;
/** `pending`, `busy`, `issuing`, `isFetching`, … as a name or as a state's text. */
const WAITING = /(?:pending|busy|ing)$/i;

/** The parts of a condition that switch it on; what is behind a `!` switches it off. */
function parts(path: NodePath, on = true): NodePath[] {
  const both = (...keys: string[]) => keys.flatMap((key) => parts(path.get(key) as NodePath, on));
  if (path.isLogicalExpression()) return both("left", "right");
  if (path.isConditionalExpression()) return both("test", "consequent", "alternate");
  if (path.isUnaryExpression({ operator: "!" })) return parts(path.get("argument"), !on);
  if (path.isBinaryExpression()) {
    const differs = path.node.operator.startsWith("!");
    // `state.kind === "pending"`: the text names the wait.
    if (path.get("right").isStringLiteral()) return on !== differs ? [path.get("right")] : [];
    // `issuing !== undefined`: the name does.
    const empty = path.get("right").isNullLiteral() || path.get("right").isIdentifier();
    return empty && on === differs ? parts(path.get("left") as NodePath) : [];
  }
  if (path.isIdentifier()) {
    const source = path.scope.getBinding(path.node.name)?.path;
    const value = source?.isVariableDeclarator() ? source.get("init") : undefined;
    const plain = source?.isVariableDeclarator() === true && t.isIdentifier(source.node.id);
    if (plain && value?.isExpression() && !value.isCallExpression()) {
      return [...(on ? [path] : []), ...parts(value, on)];
    }
  }
  return on ? [path] : [];
}

function nameOf(path: NodePath): string {
  if (path.isStringLiteral()) return path.node.value;
  if (path.isIdentifier()) return path.node.name;
  if (path.isMemberExpression() && t.isIdentifier(path.node.property)) {
    return path.node.property.name;
  }
  return "";
}

/** The conditions of `disabled` in `source` that wait for the button itself. */
function waitingButtons(source: string): { line: number; condition: string }[] {
  const file = parseSync(source, {
    babelrc: false,
    configFile: false,
    parserOpts: { plugins: ["jsx", "typescript"] },
  });
  const found: { line: number; condition: string }[] = [];
  if (file === null) return found;
  traverse(file, {
    JSXOpeningElement(path) {
      const { name } = path.node;
      const tag = t.isJSXIdentifier(name) ? name.name : "";
      if (!BUTTON.test(tag)) return;
      const condition = (attribute: string) => {
        for (const entry of path.get("attributes")) {
          if (!entry.isJSXAttribute() || entry.node.name.name !== attribute) continue;
          const value = entry.get("value");
          if (value.isJSXExpressionContainer()) return value.get("expression") as NodePath;
        }
        return undefined;
      };
      const disabled = condition("disabled");
      if (disabled === undefined) return;
      const busy = condition("aria-busy");
      const busyParts = new Set(busy === undefined ? [] : parts(busy).map(String));
      if (parts(disabled).some((part) => WAITING.test(nameOf(part)) || busyParts.has(`${part}`))) {
        found.push({ line: path.node.loc?.start.line ?? 0, condition: String(disabled) });
      }
    },
  });
  return found;
}

function sourceFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return sourceFiles(path);
    return /\.tsx$/.test(entry.name) && !/\.test\.tsx$/.test(entry.name) ? [path] : [];
  });
}

describe("buttons that wait keep the focus", () => {
  const conditions = (source: string) => waitingButtons(source).map((found) => found.condition);

  // Task: TASK-0758 AC-03
  it("finds a button that is disabled by its own wait, in any shape", () => {
    for (const source of [
      `<Button disabled={pending}>Save</Button>`,
      `<button type="button" disabled={signOut.pending} />`,
      `<Button aria-label="Save" disabled={!ready || action.pending} />`,
      `<Button disabled={issuing !== undefined} />`,
      `<Button disabled={state.kind === "loading"} />`,
      `<Button disabled={ready ? query.isFetching : false} />`,
      `<Button aria-busy={sent} disabled={sent || !valid} />`,
      `<DialogTrigger render={<Button disabled={busy} />} />`,
      `<DialogTrigger disabled={busy} />`,
      `function Form() { const off = !valid || saving; return <Button disabled={off} />; }`,
    ]) {
      expect(conditions(source), source).toHaveLength(1);
    }
  });

  // Task: TASK-0758 AC-02
  it("leaves a button alone that is disabled for another reason or not natively", () => {
    for (const source of [
      `<Button aria-busy={pending} aria-disabled={pending} />`,
      `<Button aria-busy={pending} aria-disabled={pending} disabled={!ready} />`,
      `<Button disabled={blocked !== undefined} />`,
      `<Button disabled={confirmDisabled && !pending} />`,
      `<Button disabled={report.data === undefined} />`,
      `<Button disabled={state.kind !== "pending"} />`,
      `<Button disabled={items.length <= min} />`,
      `<input type="checkbox" disabled={pending} />`,
      `function Row() { const blocked = missing.length > 0; return <Button disabled={blocked} />; }`,
    ]) {
      expect(conditions(source), source).toEqual([]);
    }
  });

  // Task: TASK-0758 AC-03
  it("no button of the app is natively disabled while it waits", () => {
    const offenders: string[] = [];
    const allowed = new Set<string>();
    let scanned = 0;
    for (const path of sourceFiles(SRC)) {
      const text = readFileSync(path, "utf8");
      if (!/\sdisabled=/.test(text)) continue;
      scanned += 1;
      for (const { line, condition } of waitingButtons(text)) {
        const file = relative(SRC, path);
        const key = `${file}: ${condition}`;
        if (ALLOWED[key] === undefined) offenders.push(`${file}:${line} disabled={${condition}}`);
        else allowed.add(key);
      }
    }
    expect(scanned).toBeGreaterThan(50);
    expect(
      offenders,
      "Use aria-busy and aria-disabled, and return early in the handler while the request runs. " +
        "A button that waits for something else than its own press goes into ALLOWED, with the reason.",
    ).toEqual([]);
    // An exception that is gone must leave the list.
    expect([...allowed].sort()).toEqual(Object.keys(ALLOWED).sort());
  });
});
