// TASK-0744: sends the call sequences of the integrations
// (test/compat/sequences, described in its README) to the panel of the run.
// The Go replay (test/compat/replay/sequences_test.go) reads the same files
// for a panel with a stand-in node; a field that one of the two knows, the
// other has to know too.

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { expect } from "@playwright/test";
import { REPO_ROOT, registerSecret } from "../../harness/run-state.ts";
import { url } from "./stack.ts";

/** The dialects by the names that the steps use. */
export const DIALECTS = { pterodactyl: "pterodactyl-1.15.3", pelican: "pelican-1.0.0" } as const;
export type Dialect = keyof typeof DIALECTS;

/** The data set and what the steps saved; `key_<name>` are the API keys. */
export type Vars = Record<string, unknown>;

export interface Step {
  name: string;
  only?: string;
  basis: string;
  key?: string;
  request: string;
  body?: unknown;
  status: number;
  expect?: Record<string, unknown>;
  save?: Record<string, string>;
}

interface Sequence {
  integration: string;
  headers?: Record<string, string>;
  steps: Step[];
}

/** What a step of the file left on the node, by the name of the step. */
export type After = Record<string, () => Promise<void>>;

export const readSequence = (name: string): Sequence =>
  JSON.parse(
    readFileSync(join(REPO_ROOT, "test/compat/sequences", `${name}.json`), "utf8"),
  ) as Sequence;

const PLACEHOLDER = /\{([a-z0-9_]+)(\|text)?\}/g;

/** Puts the values in; a text that is only the name of one becomes the value itself. */
function fill(v: unknown, vars: Vars): unknown {
  if (Array.isArray(v)) return v.map((e) => fill(e, vars));
  if (typeof v === "object" && v !== null) {
    return Object.fromEntries(Object.entries(v).map(([k, e]) => [k, fill(e, vars)]));
  }
  if (typeof v !== "string") return v;
  const value = (name: string) => {
    if (!(name in vars)) throw new Error(`no value {${name}}`);
    return vars[name];
  };
  const whole = /^\{([a-z0-9_]+)\}$/.exec(v);
  if (whole !== null) return value(whole[1] as string);
  return v.replace(PLACEHOLDER, (_, name: string) => String(value(name)));
}

const fillText = (text: string, vars: Vars): string => String(fill(text, vars));

/** The value at a path such as data.0.attributes.id; undefined without one. */
function valueAt(answer: unknown, path: string): unknown {
  let now = answer;
  for (const part of path.split(".")) {
    if (Array.isArray(now)) {
      const [name, text] = part.split("=", 2) as [string, string?];
      if (text !== undefined) {
        now = now.find((e) => String(valueAt(e, `attributes.${name}`)) === text);
      } else {
        now = part === "length" ? now.length : now[Number(part)];
      }
    } else if (typeof now === "object" && now !== null && Object.hasOwn(now, part)) {
      now = (now as Record<string, unknown>)[part];
    } else {
      return undefined;
    }
  }
  return now;
}

/** One step: the request, its status, what the integration reads and saves. */
async function play(step: Step, headers: Record<string, string>, vars: Vars): Promise<void> {
  const request = fillText(step.request, vars);
  const [method, path] = request.split(" ", 2) as [string, string];
  const res = await fetch(new URL(path, url()), {
    method,
    headers: {
      Accept: "application/json",
      ...(step.body === undefined ? {} : { "Content-Type": "application/json" }),
      ...headers,
      Authorization: `Bearer ${String(vars[`key_${step.key ?? "app"}`])}`,
    },
    ...(step.body === undefined ? {} : { body: JSON.stringify(fill(step.body, vars)) }),
    redirect: "manual",
    signal: AbortSignal.timeout(60_000),
  });
  const text = await res.text();
  const answer: unknown = text === "" ? undefined : JSON.parse(text);
  // A ticket and a signed link are credentials; a failure below prints the answer.
  for (const secret of ["data.token", "attributes.url"]) {
    const value = valueAt(answer, secret);
    if (typeof value === "string") registerSecret("compat-ticket", value);
  }
  const shown = `${request}: ${text.slice(0, 600)}`;
  expect(res.status, shown).toBe(step.status);
  for (const [at, wanted] of Object.entries(step.expect ?? {})) {
    const got = valueAt(answer, fillText(at, vars));
    if (wanted === "*") expect(got ?? null, `${at} of ${shown}`).not.toBeNull();
    else expect(got, `${at} of ${shown}`).toStrictEqual(fill(wanted, vars));
  }
  for (const [name, at] of Object.entries(step.save ?? {})) {
    const got = valueAt(answer, at);
    expect(got, `${at} of ${shown}`).toBeDefined();
    vars[name] = got;
  }
}

/**
 * Sends the steps of a dialect in their order. After a step that `after` names
 * it waits for the node and looks at what is there, as the next request of a
 * shop or a bot comes later, too. Every name in `after` has to be a step.
 */
export async function playSequence(
  sequence: Sequence,
  dialect: Dialect,
  vars: Vars,
  after: After,
  step: (name: string, run: () => Promise<void>) => Promise<void>,
): Promise<void> {
  const steps = sequence.steps.filter((s) => s.only === undefined || s.only === DIALECTS[dialect]);
  const names = steps.map((s) => s.name);
  for (const name of Object.keys(after)) expect(names, "a step of the sequence").toContain(name);
  for (const s of steps) {
    await step(s.name, async () => {
      await play(s, sequence.headers ?? {}, vars);
      await after[s.name]?.();
    });
  }
}
