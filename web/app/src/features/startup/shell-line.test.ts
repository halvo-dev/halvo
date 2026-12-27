// Task: TASK-0597 AC-01
import { describe, expect, it } from "vitest";
import {
  knownServerValue,
  knownVariable,
  lineProblem,
  previewLine,
} from "@/features/startup/shell-line";
import { makeServer } from "@/mocks/fixtures";

describe("the server's own startup line", () => {
  // The vectors of the template location startup_shell (gen/egg LocationVectors).
  it.each([
    [
      './RustDedicated -batchmode +server.port {{var.SERVER_PORT_GAME}} +server.hostname "{{var.HOSTNAME_TEXT}}"',
      ["SERVER_PORT_GAME", "HOSTNAME_TEXT"],
    ],
    ["{{var.A}}{{var.A}}-{{var.B}}", ["A", "B"]],
    [
      "if [ -f ./update.sh ]; then ./update.sh && echo $(date); fi; exec ./srcds_run $SRCDS_ARGS | tee log.txt",
      [],
    ],
    [
      "--ip {{server.ip}} --port {{server.container_port}} --mem {{server.memory_mib}} --id {{server.id}} --gw {{node.gateway_ipv4}}",
      [],
    ],
    ["[{{server.primary_ip}}]:{{server.primary_port}}\t{{server.bridge_host}} }}", []],
  ])("accepts %s", (line, declared) => {
    expect(lineProblem(line, declared)).toBeUndefined();
  });

  it.each([
    ["java {{JVM_OPTS}} -jar server.jar", { kind: "unknown_key", key: "JVM_OPTS" }],
    ["./start {{config.token}}", { kind: "unknown_key", key: "config.token" }],
    ["./start {{SERVER_PORT}}", { kind: "unknown_key", key: "SERVER_PORT" }],
    ["./start {{var.MISSING}}", { kind: "undeclared", key: "MISSING" }],
    ["./start {{var.A", { kind: "syntax" }],
    ["./start {{}}", { kind: "syntax" }],
    ["./start {{a {{var.A}}", { kind: "syntax" }],
    ["  \t ", { kind: "empty" }],
    ["./start\n./other", { kind: "control" }],
    ["./start \u0000", { kind: "control" }],
    ["ä".repeat(2049), { kind: "too_long" }],
    ["{{var.A}}".repeat(65), { kind: "too_many" }],
  ])("refuses %s", (line, problem) => {
    expect(lineProblem(line, ["A"])).toEqual(problem);
  });

  it("fills in what it knows, hides hidden values and never scans a value again", () => {
    const variables = [
      { env_name: "MAP", user_access: "write" },
      { env_name: "TOKEN", user_access: "hidden" },
      { env_name: "SECRET", user_access: "write" },
    ] as const;
    const values = { MAP: "$(id) {{server.id}}", TOKEN: "top-secret", SECRET: "also-secret" };
    const parts = previewLine(
      "./run {{var.MAP}} {{var.TOKEN}}{{var.SECRET}} {{server.memory_mib}} {{node.gateway_ipv4}}",
      (key) =>
        key.startsWith("var.")
          ? knownVariable(key, variables, values, ["SECRET"])
          : knownServerValue(key, makeServer({ id: "srv_a_b" })),
    );
    expect(parts.filter((part) => part.kind !== "text")).toEqual([
      { kind: "value", text: "$(id) {{server.id}}" },
      { kind: "hidden", text: "[redacted]" },
      { kind: "hidden", text: "[redacted]" },
      { kind: "value", text: String(makeServer().limits.memory_mib) },
      { kind: "open", text: "{{node.gateway_ipv4}}" },
    ]);
    expect(parts.map((part) => part.text).join("")).not.toMatch(/top-secret|also-secret/);
  });

  it("shows an unfinished line as it is", () => {
    expect(previewLine("./run {{var.", () => undefined)).toEqual([
      { kind: "text", text: "./run {{var." },
    ]);
  });
});
