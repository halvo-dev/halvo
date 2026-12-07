import { describe, expect, it, vi } from "vitest";
import { attempt } from "@/lib/attempt";

// Task: TASK-0299 AC-01
describe("attempt (try/catch/finally as a call)", () => {
  it("returns run's result and settles", async () => {
    const order: string[] = [];
    const result = await attempt(
      async () => {
        order.push("run");
        return 7;
      },
      { onError: () => -1, onSettled: () => void order.push("settled") },
    );
    expect(result).toBe(7);
    expect(order).toEqual(["run", "settled"]);
  });

  it("hands a failure to onError, returns its result and settles after it", async () => {
    const order: string[] = [];
    const failure = new Error("boom");
    const result = await attempt(() => Promise.reject(failure), {
      onError: async (error) => {
        order.push("error");
        return error === failure ? "handled" : "other";
      },
      onSettled: async () => {
        order.push("settled");
      },
    });
    expect(result).toBe("handled");
    expect(order).toEqual(["error", "settled"]);
  });

  it("catches a synchronous throw from run", async () => {
    const result = await attempt(
      () => {
        throw new Error("sync");
      },
      { onError: (error) => (error as Error).message },
    );
    expect(result).toBe("sync");
  });

  it("rethrows without onError, after settling", async () => {
    const onSettled = vi.fn();
    await expect(attempt(() => Promise.reject(new Error("x")), { onSettled })).rejects.toThrow("x");
    expect(onSettled).toHaveBeenCalledOnce();
  });

  it("rejects when onError itself throws, still settling", async () => {
    const onSettled = vi.fn();
    await expect(
      attempt(() => Promise.reject(new Error("first")), {
        onError: () => {
          throw new Error("second");
        },
        onSettled,
      }),
    ).rejects.toThrow("second");
    expect(onSettled).toHaveBeenCalledOnce();
  });
});
