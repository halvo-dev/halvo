// Redacting reporter (TASK-0011 criterion 7: the test log).
//
// The only reporter of the suite. Every line it prints or writes to
// artifacts/runner.log goes through the secrets registered for the run
// first, so an assertion message that quotes page text (e.g. the
// enrollment command) cannot leak a secret into the CI log.

import { appendFileSync, mkdirSync } from "node:fs";
import { dirname } from "node:path";
import { stripVTControlCharacters } from "node:util";
import type {
  FullConfig,
  FullResult,
  Reporter,
  Suite,
  TestCase,
  TestError,
  TestResult,
} from "@playwright/test/reporter";
import { redactText } from "./redact.ts";
import { RUNNER_LOG, readSecrets } from "./run-state.ts";

function emit(text: string): void {
  // Secrets are re-read on every line: workers register them during the run.
  const clean = redactText(stripVTControlCharacters(text), readSecrets());
  process.stdout.write(`${clean}\n`);
  mkdirSync(dirname(RUNNER_LOG), { recursive: true });
  appendFileSync(RUNNER_LOG, `${clean}\n`, { mode: 0o600 });
}

function describeError(error: TestError): string {
  const message = error.message ?? error.value ?? "unknown error";
  // Playwright's stack repeats the message; print it once.
  return error.stack?.startsWith(message) === true
    ? error.stack
    : [message, error.stack ?? ""].join("\n");
}

export default class RedactingReporter implements Reporter {
  private failures = 0;

  printsToStdio(): boolean {
    return true;
  }

  onBegin(_config: FullConfig, suite: Suite): void {
    emit(`Running ${suite.allTests().length} E2E tests`);
  }

  onTestEnd(test: TestCase, result: TestResult): void {
    const title = test
      .titlePath()
      .filter((t) => t !== "")
      .join(" › ");
    const mark =
      result.status === "passed" ? "ok  " : result.status === "skipped" ? "skip" : "FAIL";
    emit(`${mark} ${title} (${result.duration} ms)`);
    if (result.status === "skipped") {
      // Pending SPEC-0004 steps name the tasks they wait for (harness/pending.ts).
      for (const a of test.annotations) {
        if ((a.type === "fixme" || a.type === "skip") && a.description !== undefined) {
          emit(`     ${a.description}`);
        }
      }
    }
    if (result.status !== "passed" && result.status !== "skipped") {
      this.failures++;
      for (const error of result.errors) {
        emit(describeError(error));
      }
    }
  }

  onStdOut(chunk: string | Buffer): void {
    emit(`[stdout] ${chunk.toString().trimEnd()}`);
  }

  onStdErr(chunk: string | Buffer): void {
    emit(`[stderr] ${chunk.toString().trimEnd()}`);
  }

  onError(error: TestError): void {
    this.failures++;
    emit(`ERROR ${describeError(error)}`);
  }

  onEnd(result: FullResult): void {
    emit(
      `E2E ${result.status} (${this.failures} failure(s)); logs and redacted traces in test/e2e/artifacts/`,
    );
  }
}
