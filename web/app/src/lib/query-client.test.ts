// TASK-0434 AC-05: a failing read shows its error within ~3 s. Two retries
// (network and 5xx only, unchanged), 500 ms and 1 s apart.

import { type Problem, problems } from "@halvo/api-client";
import { QueryObserver } from "@tanstack/react-query";
import { describe, expect, it } from "vitest";
import { ApiError } from "@/lib/api";
import { createQueryClient, retryDelay, shouldRetry } from "@/lib/query-client";

function problem(code: "internal" | "not_found" | "maintenance"): Problem {
  return { ...problems[code], code } as Problem;
}

describe("query client retries", () => {
  // Task: TASK-0434 AC-05
  it("waits 500 ms, then 1 s: 1.5 s of waiting in all", () => {
    expect(retryDelay(0)).toBe(500);
    expect(retryDelay(1)).toBe(1_000);
    expect(retryDelay(0) + retryDelay(1)).toBeLessThanOrEqual(1_500);
    const defaults = createQueryClient().getDefaultOptions().queries;
    expect(defaults?.retryDelay).toBe(retryDelay);
    expect(defaults?.retry).toBe(shouldRetry);
  });

  // Task: TASK-0434 AC-05
  it("still retries only network errors and 5xx, at most twice", () => {
    const network = new TypeError("Failed to fetch");
    expect(shouldRetry(0, network)).toBe(true);
    expect(shouldRetry(1, network)).toBe(true);
    expect(shouldRetry(2, network)).toBe(false);
    const internal = new ApiError(500, problem("internal"));
    expect(shouldRetry(0, internal)).toBe(true);
    expect(shouldRetry(0, new ApiError(404, problem("not_found")))).toBe(false);
    expect(shouldRetry(0, new ApiError(503, problem("maintenance")))).toBe(false);
  });
});

describe("a failed read that loads again", () => {
  /** One read; `answers` are its tries in order. */
  function open(...answers: (string | Error)[]) {
    const queryClient = createQueryClient();
    const observer = new QueryObserver(queryClient, {
      queryKey: ["read"],
      queryFn: async () => {
        const answer = answers.shift();
        if (answer instanceof Error) throw answer;
        return answer ?? "";
      },
      retry: false,
    });
    return {
      queryClient,
      observer,
      show: () => observer.subscribe(() => undefined),
      now: () => {
        const { status, fetchStatus, error } = observer.getCurrentResult();
        return [status, fetchStatus, error?.message];
      },
    };
  }

  // Task: TASK-0760 AC-02
  it("stays failed with its error until the answer, whoever asked", async () => {
    const { queryClient, observer, show, now } = open(
      new Error("first"),
      new Error("second"),
      "data",
    );
    show();
    expect(now()).toEqual(["pending", "fetching", undefined]);
    await expect.poll(now).toEqual(["error", "idle", "first"]);

    const again = observer.refetch();
    expect(now()).toEqual(["error", "fetching", "first"]);
    await again;
    expect(now()).toEqual(["error", "idle", "second"]);

    const reload = queryClient.invalidateQueries({ queryKey: ["read"] });
    expect(now()).toEqual(["error", "fetching", "second"]);
    await reload;
    expect(now()).toEqual(["success", "idle", undefined]);
  });

  // Task: TASK-0760 AC-02
  it("starts over after a reset, and when nothing had shown it any more", async () => {
    const { queryClient, show, now } = open(new Error("first"), new Error("second"), "data");
    const leave = show();
    await expect.poll(now).toEqual(["error", "idle", "first"]);
    const reset = queryClient.resetQueries({ queryKey: ["read"] });
    expect(now()).toEqual(["pending", "fetching", undefined]);
    await reset;
    expect(now()).toEqual(["error", "idle", "second"]);

    leave();
    show();
    expect(now()).toEqual(["pending", "fetching", undefined]);
    await expect.poll(now).toEqual(["success", "idle", undefined]);
  });
});
