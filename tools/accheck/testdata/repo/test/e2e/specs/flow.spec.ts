import { expect, test } from "@playwright/test";

test.describe("flow", () => {
  // AC: SPEC-0101 AC-13
  test("online egg", async ({ page }) => {
    await page.goto("/");
  });

  // AC: SPEC-0101 AC-14
  // AC: SPEC-0101 AC-17
  test("deterministic flow", async ({ page }) => {
    test.skip(process.env.X === "1", "not with X");
    expect(/a\/b/.test("a/b")).toBe(true);
    const s = `template ${"(" + ")"} with ) paren`;
    await test.step("step", async () => {
      expect(s).toContain(")");
    });
  });

  test("pending", async () => {
    // AC: SPEC-0101 AC-15
    test.fixme(true, "pending on TASK-0000");
  });
});
