// Read the execution policy from its command builders, and configuration from
// YAML. Tests below inspect invocations, scopes and ordering rather than shell
// whitespace or the spelling of an instrumentation wrapper.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { REPO_ROOT } from "./run-state.ts";

type Command = string | { task?: string; cmd?: string };
interface Workflow { jobs: Record<string, { "runs-on"?: string | string[]; steps: Array<{ run?: string; uses?: string; with?: Record<string, string> }> }> }
interface Snapshot {
  taskfile: { tasks: Record<string, { cmds?: Command[]; deps?: Array<string | { task: string }>; env?: Record<string, string>; vars?: Record<string, unknown> }> };
  workflow: Workflow;
  online_workflow: Workflow;
  tagged_flags: string[];
  harness: string[];
  playwright: string[];
}
let cached: Snapshot | undefined;
function plan(): Snapshot {
  if (cached === undefined) {
    const result = spawnSync("go", ["run", "-p=1", "./tools/ci/testselect", "wiring"], {
      cwd: REPO_ROOT, encoding: "utf8", maxBuffer: 2 * 1024 * 1024,
    });
    assert.equal(result.status, 0, result.stderr);
    cached = JSON.parse(result.stdout) as Snapshot;
  }
  return cached;
}

/** Tokenize argv without executing shell expressions or expanding variables. */
export function shellWords(source: string): string[] {
  const words: string[] = [];
  let word = "", quote = "", active = false;
  for (let i = 0; i < source.length; i++) {
    const c = source[i] ?? "";
    if (c === "\\" && quote !== "'") { word += source[++i] ?? ""; active = true; continue; }
    if (quote !== "") { if (c === quote) quote = ""; else word += c; continue; }
    if (c === "'" || c === '"') { quote = c; active = true; continue; }
    if (/\s/.test(c)) { if (active) words.push(word); word = ""; active = false; }
    else { word += c; active = true; }
  }
  assert.equal(quote, "", "unterminated shell quote");
  if (active) words.push(word);
  return words;
}

function flag(args: string[], name: string): string | undefined {
  const index = args.indexOf(name);
  return index < 0 ? args.find((arg) => arg.startsWith(name + "="))?.slice(name.length + 1) : args[index + 1];
}

interface Invocation { argv: string[]; root: boolean; env: Record<string, string>; formats: string[] }
export function invocation(source: string | string[]): Invocation {
  let argv = typeof source === "string" ? shellWords(source) : [...source];
  let root = false;
  const env: Record<string, string> = {}, formats: string[] = [];
  for (;;) {
    if (argv[0] === "sudo") {
      argv.shift(); let user = "root";
      while (argv[0]?.startsWith("-")) { const option = argv.shift(); if (option === "-u" || option === "--user") user = argv.shift() ?? ""; }
      root = user === "root"; continue;
    }
    if (argv[0] === "env") { argv.shift(); while (argv[0]?.startsWith("-")) argv.shift(); }
    while (/^[A-Za-z_][A-Za-z0-9_]*=/.test(argv[0] ?? "")) { const entry = argv.shift() ?? ""; const at = entry.indexOf("="); env[entry.slice(0, at)] = entry.slice(at + 1); }
    if (argv[0] === "sudo" || argv[0] === "env") continue;
    if (argv[0] === "go" && argv[1] === "run" && argv[2] === "./tools/accheck") {
      const end = argv.indexOf("--"); assert.ok(end >= 0, "AC wrapper forwards a command");
      const format = flag(argv.slice(0, end), "-format"); if (format !== undefined) formats.push(format);
      argv = argv.slice(end + 1); continue;
    }
    if (argv[0] === "go" && argv[1] === "run" && argv[2] === "./tools/ci/testselect") {
      if (argv[3] === "harness") { argv = [...plan().harness, ...argv.slice(4)]; continue; }
      if (argv[3] === "playwright") { argv = [...plan().playwright]; continue; }
      if (argv[3] === "go") {
        const options = argv.slice(4), end = options.indexOf("--"), tags = flag(options, "-tags");
        assert.ok(tags, "tagged external-state selector invocation");
        const policy = [...plan().tagged_flags];
        const tagIndex = policy.indexOf("-tags"); assert.ok(tagIndex >= 0); policy[tagIndex + 1] = tags;
        const timeout = flag(options, "-timeout"); if (timeout !== undefined) policy[policy.indexOf("-timeout") + 1] = timeout;
        argv = ["go", "test", ...policy, ...(end < 0 ? [] : options.slice(end + 1))];
      }
    }
    return { argv, root, env, formats };
  }
}

export function taskCommands(name: string): string[] {
  const task = plan().taskfile.tasks[name]; assert.ok(task, `task ${name} exists`);
  return (task.cmds ?? []).map((cmd) => typeof cmd === "string" ? cmd : cmd.task !== undefined ? `task ${cmd.task}` : cmd.cmd ?? "");
}
export function jobCommands(name: string): string[] {
  const job = plan().workflow.jobs[name]; assert.ok(job, `job ${name} exists`);
  return job.steps.flatMap((step) => step.run === undefined ? [] : [step.run]);
}
export function assertTaggedSuite(commands: string[], scope: string, tags: string, root = false, timeout?: string): number {
  const index = commands.findIndex((command) => {
    const words = shellWords(command);
    return words.includes(scope) && (words.includes("test") || words.includes("./tools/ci/testselect"));
  });
  assert.ok(index >= 0, `suite includes ${scope}`);
  const call = invocation(commands[index] ?? "");
  assert.deepEqual(call.argv.slice(0, 2), ["go", "test"]);
  assert.deepEqual(flag(call.argv, "-tags")?.split(",").sort(), tags.split(",").sort());
  assert.equal(flag(call.argv, "-count"), "1", "external-state suites bypass the Go result cache");
  assert.equal(call.root, root, "root suites execute through sudo");
  if (timeout !== undefined) assert.equal(durationSeconds(flag(call.argv, "-timeout") ?? ""), durationSeconds(timeout));
  return index;
}

function durationSeconds(value: string): number {
  let seconds = 0, consumed = "";
  for (const [part, number, unit] of value.matchAll(/([0-9]+(?:\.[0-9]+)?)(h|m|s)/g)) {
    consumed += part;
    seconds += Number(number) * (unit === "h" ? 3600 : unit === "m" ? 60 : 1);
  }
  assert.equal(consumed, value, `supported Go duration ${value}`);
  assert.ok(consumed !== "");
  return seconds;
}

export function assertFuzzTarget(commands: string[], scope: string, tags: string, target: string): void {
  const call = commands.map(invocation).find(({ argv }) => flag(argv, "-fuzz") === `^${target}$` && argv.includes(scope));
  assert.ok(call, `fuzz target ${target} runs in ${scope}`);
  assert.deepEqual(call.argv.slice(0, 2), ["go", "test"]);
  assert.deepEqual(flag(call.argv, "-tags")?.split(",").sort(), tags.split(",").sort());
  assert.equal(flag(call.argv, "-run"), "^$", "the dedicated real-engine fuzz leg excludes unit tests");
}
export function assertVerifiedBefore(commands: string[], suiteIndex: number): void {
  const fetched = commands.findIndex((command) => {
    const call = invocation(command);
    return call.argv.slice(0, 4).join(" ") === "go run ./tools/binaries fetch";
  });
  assert.ok(fetched >= 0 && fetched < suiteIndex, "verified binaries are fetched before tests");
}
export function assertTaskDependency(name: string, dependency: string): void {
  const task = plan().taskfile.tasks[name]; assert.ok(task);
  assert.ok((task.deps ?? []).some((dep) => (typeof dep === "string" ? dep : dep.task) === dependency));
}
export function assertE2ERunners(name: string): void {
  const calls = taskCommands(name).map(invocation);
  assert.ok(calls.some(({ argv, formats }) => argv[0] === "node" && argv.includes("--test") && argv.includes("test/e2e/harness/*.test.ts") && formats.includes("node-tap")), "the full harness runs with AC evidence");
  assert.ok(calls.some(({ argv, formats }) => argv[0] === "pnpm" && flag(argv, "--dir") === "test/e2e" && argv.includes("test") && formats.includes("playwright")), "Playwright runs the selected suite with AC evidence");
}

export function assertSelfHostedGoCachePolicy(workflows: Workflow[] = [plan().workflow, plan().online_workflow]): void {
  for (const workflow of workflows) for (const [name, job] of Object.entries(workflow.jobs)) {
    const runner = job["runs-on"];
    if (typeof runner === "string" && /^(ubuntu|windows|macos)-/.test(runner)) continue;
    for (const step of job.steps) {
      if (!step.uses?.startsWith("actions/setup-go@")) continue;
      const cache = step.with?.cache?.replaceAll(/\s/g, "");
      // TASK-0627: ci.yml also leaves the cache out when the CI plan says so.
      const hosted = ["${{runner.environment!='self-hosted'}}", "${{runner.environment!='self-hosted'&&needs.changes.outputs.go_cache=='true'}}"];
      assert.ok(cache === "false" || hosted.includes(cache ?? ""), `${name}: self-hosted Go caches must remain local`);
    }
  }
}
