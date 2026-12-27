// TASK-0590 (F2-UI-07, F2-UI-04): the server page with a sample every second
// and block I/O, and the account's own font in the terminal. In the mock build:
// the scenario `console-live` (mocks/console-stats.ts) streams like a node with
// the faster stats; a test then sends its own frames, so nothing waits for time.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { expect, type Page, test } from "@playwright/test";
import { expectNoAxeViolations, expectNoHorizontalScroll } from "./axe";
import { recordCspViolations, unexpectedCspViolations } from "./helpers";

const LOBBY = "/servers/srv_01jd0000000000000000000001";
const PREFERENCES = "/account/preferences";
const KIB = 1024;
const MIB = 1024 * KIB;
const GIB = 1024 * MIB;

const FONTS = join(import.meta.dirname, "../node_modules/@fontsource");
const font = (name: string) =>
  readFileSync(join(FONTS, name, "files", `${name}-latin-400-normal.woff2`));

const rate = (page: Page, id: string) => page.locator(`[data-rate="${id}"]`);
const blockIo = (page: Page) => page.locator('[data-usage="block-io"]');
const output = (page: Page) => page.locator("[data-console-font].halvo-terminal");

interface Load {
  /** Milliseconds since the frame before. */
  after?: number;
  /** Bytes per second of every counter; `reset` starts them again at zero. */
  rate: number;
  reset?: boolean;
  cpu?: number;
  memory?: number;
}

/** Takes the console over: the frames follow each other from one second after the last one on. */
async function driver(page: Page) {
  let at = (await page.evaluate(() => Date.now())) + 5_000;
  let count = 0;
  return async (...loads: Load[]) => {
    const frames = loads.map(
      ({ after = 1_000, rate: perSecond, reset, cpu = 900, memory = GIB }) => {
        at += after;
        count = reset === true ? 0 : count + Math.round((perSecond * after) / 1_000);
        return {
          type: "stats",
          sampled_at: new Date(at).toISOString(),
          cpu_usage_permille: cpu,
          memory_current_bytes: Math.round(memory),
          memory_max_bytes: 8 * GIB,
          network_rx_bytes: count,
          network_tx_bytes: count,
          disk_used_bytes: 6 * GIB,
          disk_state: "ok",
          block_io: { read_bytes: count, write_bytes: count },
        };
      },
    );
    await page.evaluate((detail) => {
      window.dispatchEvent(new CustomEvent("halvo:mock-console", { detail }));
    }, frames);
  };
}

async function openLive(page: Page) {
  await page.goto(`${LOBBY}?mock=console-live`);
  await expect(rate(page, "write")).toContainText(/\d/);
}

// Task: TASK-0590 AC-01
test.describe("live values every second", () => {
  test("shows new values with units at the pace of the node", async ({ page }) => {
    await openLive(page);
    await expect(blockIo(page)).toContainText("Disk access");
    await expect(rate(page, "write")).toHaveText(/^Written\d[\d.]* MiB\/s$/);
    // The mock sends one frame a second by itself: the value changes without a reload.
    const before = await rate(page, "write").textContent();
    await expect(rate(page, "write")).not.toHaveText(before ?? "");

    const send = await driver(page);
    await send({ rate: 0, reset: true }, { rate: 1.5 * MIB });
    for (const id of ["rx", "tx", "read", "write"]) {
      await expect(rate(page, id)).toContainText("1.5 MiB/s");
    }
  });

  test("a restart, a gap or a bundle of late samples never shows a peak", async ({ page }) => {
    await openLive(page);
    const send = await driver(page);
    await send({ rate: 0, reset: true }, { rate: 2 * KIB });
    await expect(rate(page, "read")).toContainText("2 KiB/s");
    // The container starts again: no rate, then the new one.
    await send({ rate: 0, reset: true });
    await expect(rate(page, "read")).toContainText("—");
    await expect(rate(page, "rx")).toContainText("—");
    await send({ rate: 3 * KIB });
    await expect(rate(page, "read")).toContainText("3 KiB/s");
    // Two minutes without a sample, with a lot of traffic meanwhile.
    await send({ after: 120_000, rate: 50 * MIB });
    await expect(rate(page, "rx")).toContainText("—");
    await send({ rate: 4 * KIB });
    await expect(rate(page, "rx")).toContainText("4 KiB/s");
    // A hidden tab catches up at once: the samples have their own times.
    await send(...Array.from({ length: 30 }, () => ({ rate: 5 * KIB })));
    await expect(rate(page, "read")).toContainText("5 KiB/s");
  });

  for (const [width, locale] of [
    [1440, "de-DE"],
    [1280, "en-US"],
    [820, "de-DE"],
    [390, "de-DE"],
    [320, "de-DE"],
  ] as const) {
    test.describe(`${width} px, ${locale}`, () => {
      test.use({ viewport: { width, height: 900 }, locale });

      test("no value moves anything", async ({ page }) => {
        await openLive(page);
        const send = await driver(page);
        const boxes = () =>
          page
            .locator(
              "[data-live-charts], [data-live-charts] [data-usage], [data-rate], [data-console-box]",
            )
            .evaluateAll((parts) =>
              parts.map((part) => {
                const { x, y, width: w, height: h } = part.getBoundingClientRect();
                const name =
                  part.getAttribute("data-usage") ?? part.getAttribute("data-rate") ?? part.tagName;
                return `${name} ${[x, y, w, h].map(Math.round).join(" ")}`;
              }),
            );
        const number = new Intl.NumberFormat(locale, { maximumFractionDigits: 1 });
        await send({ rate: 0, reset: true });
        await expect(rate(page, "read")).toContainText("—");
        const still = await boxes();
        expect(still.length).toBeGreaterThan(8);
        for (const [perSecond, text, cpu, memory] of [
          [0, `${number.format(0)} B/s`, 0, 0],
          [1023 * KIB, `${number.format(1023)} KiB/s`, 39_999, 7.7 * GIB],
          [888.8 * MIB, `${number.format(888.8)} MiB/s`, 12_345, 5.55 * GIB],
          [7, `${number.format(7)} B/s`, 1, 100 * MIB],
        ] as const) {
          await send({ rate: perSecond, cpu, memory });
          await expect(rate(page, "read")).toContainText(text);
          expect(await boxes()).toEqual(still);
        }
        await expectNoHorizontalScroll(page);
      });
    });
  }

  test("says nothing to a screen reader and animates nothing", async ({ page }) => {
    await openLive(page);
    const meters = page.locator("[data-live-charts]");
    expect(
      await meters.evaluate((block) => ({
        inside: block.querySelectorAll("[aria-live], [role=status], [role=log], [role=alert]")
          .length,
        around: block.closest("[aria-live], [role=status], [role=log], [role=alert]") !== null,
      })),
    ).toEqual({ inside: 0, around: false });
    const send = await driver(page);
    await send({ rate: 0, reset: true }, { rate: 6 * KIB, memory: 7 * GIB });
    await expect(rate(page, "read")).toContainText("6 KiB/s");
    expect(await meters.evaluate((block) => block.getAnimations({ subtree: true }).length)).toBe(0);
  });

  test("a node without block I/O shows no row for it, at its own pace", async ({ page }) => {
    await page.goto(`${LOBBY}?mock=usage-busy`);
    await expect(rate(page, "rx")).toContainText(/\d (KiB|MiB)\/s/);
    await expect(blockIo(page)).toHaveCount(0);
    await expect(page.locator("[data-live-charts]")).not.toContainText("Disk access");
  });
});

/** Uploads `file` on the preferences page and turns its use on, for the page's lifetime. */
async function useOwnFont(page: Page, file: Buffer) {
  await page.goto(`${PREFERENCES}?mock=console-live`);
  const section = page.getByRole("region", { name: "Server console" });
  await section.getByLabel("Font", { exact: true }).selectOption({ label: "Fira Code" });
  const chooser = page.waitForEvent("filechooser");
  await section.getByRole("button", { name: "Upload a font" }).click();
  await (await chooser).setFiles({ name: "own.woff2", mimeType: "font/woff2", buffer: file });
  await section.getByRole("switch", { name: "Use your own font" }).press("Space");
  const bar = page.getByRole("region", { name: "Unsaved changes" });
  await bar.getByRole("button", { name: "Save" }).press("Enter");
  await expect(bar).toHaveCount(0);
  await expect(page.locator("[data-save-status]")).toHaveText("Your preferences were saved.");
}

/** To Lobby without a reload: the mock panel forgets the font with the page. */
async function followToLobby(page: Page) {
  await page
    .getByRole("navigation", { name: "Main", exact: true })
    .getByRole("link", { name: "Servers", exact: true })
    .click();
  await page.getByRole("link", { name: "Lobby", exact: true }).first().click();
  await expect(output(page)).toContainText("Halvo test server ready");
}

/** Makes the answer for the font wait (`hold`) or fail; `release` lets it through. */
async function breakFont(page: Page, how: "hold" | "fail") {
  await page.addInitScript((mode) => {
    const original = window.fetch;
    const gate = new Promise<void>((resolve) => {
      Object.assign(window, { releaseFont: resolve });
    });
    window.fetch = async (input, init) => {
      const request = new Request(input, init);
      if (request.method === "GET" && request.url.endsWith("/account/console-font")) {
        if (mode === "fail") throw new TypeError("Failed to fetch");
        await gate;
      }
      return original(request);
    };
  }, how);
}

const families = (page: Page) =>
  page.evaluate(() =>
    [...document.fonts].map((face) => face.family).filter((name) => name.includes("Halvo Own")),
  );
const rows = (page: Page) => page.locator(".halvo-terminal .xterm-rows");
/**
 * Width and height of a "W" in the terminal's font and in the font of `file`.
 * Every platform rounds the outlines differently, so the tests compare the two.
 */
const letters = (page: Page, file: Buffer) =>
  rows(page).evaluate(
    async (element, bytes) => {
      const context = document.createElement("canvas").getContext("2d");
      if (context === null) throw new Error("no canvas");
      const reference = await new FontFace("Reference", new Uint8Array(bytes)).load();
      document.fonts.add(reference);
      const measure = (family: string) => {
        context.font = `1000px ${family}`;
        const size = context.measureText("W");
        return [size.width, size.actualBoundingBoxAscent];
      };
      const measured = {
        terminal: measure(getComputedStyle(element).fontFamily),
        reference: measure("Reference"),
      };
      document.fonts.delete(reference);
      return measured;
    },
    [...file],
  );

// Task: TASK-0590 AC-02
test.describe("the own console font", () => {
  test("is used by the terminal and comes from the panel only", async ({ page, baseURL }) => {
    const violations = await recordCspViolations(page);
    const requests: string[] = [];
    page.on("request", (request) => requests.push(request.url()));
    await useOwnFont(page, font("source-code-pro"));
    await expect(page.getByText(/Not used yet/)).toHaveCount(0);
    // Not before a console needs it.
    expect(await families(page)).toEqual([]);
    await followToLobby(page);
    await expect(output(page)).toHaveAttribute("data-console-font", "own");
    await expect(rows(page)).toHaveCSS("font-family", /^"Halvo Own Console Font \d+", "Fira Code"/);
    expect(await families(page)).toHaveLength(1);
    const { terminal, reference } = await letters(page, font("source-code-pro"));
    expect(terminal).toEqual(reference);
    // The font of the list differs, or this would prove nothing.
    expect((await letters(page, font("fira-code"))).reference).not.toEqual(terminal);
    for (const url of requests) {
      expect(url.startsWith("data:") ? url : new URL(url).origin).toBe(
        new URL(baseURL ?? "").origin,
      );
    }
    expect(unexpectedCspViolations(await violations())).toEqual([]);

    // Away from the console the page has no such font any more.
    await page.getByRole("link", { name: "Servers", exact: true }).first().click();
    await expect(output(page)).toHaveCount(0);
    expect(await families(page)).toEqual([]);
  });

  test("a failed load leaves the font of the list", async ({ page }) => {
    await breakFont(page, "fail");
    await useOwnFont(page, font("source-code-pro"));
    await followToLobby(page);
    await expect(output(page)).toHaveAttribute("data-console-font", "fira_code");
    await expect(rows(page)).toHaveCSS("font-family", /^"Fira Code"/);
    const { terminal, reference } = await letters(page, font("fira-code"));
    expect(terminal).toEqual(reference);
    expect(await families(page)).toEqual([]);
  });

  test("a file that is no font leaves the font of the list", async ({ page }) => {
    // The mock panel checks only the beginning; the browser refuses the rest.
    await useOwnFont(page, Buffer.concat([Buffer.from("wOF2"), Buffer.alloc(60)]));
    await followToLobby(page);
    await expect(output(page)).toHaveAttribute("data-console-font", "fira_code");
    expect(await families(page)).toEqual([]);
  });

  test("a slow font shows the one of the list and does not disturb reading", async ({ page }) => {
    await breakFont(page, "hold");
    await useOwnFont(page, font("source-code-pro"));
    await followToLobby(page);
    await expect(output(page)).toHaveAttribute("data-console-font", "fira_code");
    const follow = page.getByRole("button", { name: /^Follow/ });
    await follow.click();
    await expect(follow).toHaveAttribute("aria-pressed", "false");
    await page.evaluate(() => (window as unknown as { releaseFont: () => void }).releaseFont());
    // Something that takes longer than the font: the next samples on the page.
    const before = await rate(page, "write").textContent();
    await expect(rate(page, "write")).not.toHaveText(before ?? "");
    await expect(output(page)).toHaveAttribute("data-console-font", "fira_code");
    await follow.click();
    await expect(output(page)).toHaveAttribute("data-console-font", "own");
  });

  test("follows a replacement and a removal in another tab", async ({ page }) => {
    await useOwnFont(page, font("source-code-pro"));
    await followToLobby(page);
    await expect(output(page)).toHaveAttribute("data-console-font", "own");
    const [first] = await families(page);
    const announce = () =>
      page.evaluate(() => {
        const channel = new BroadcastChannel("halvo.account");
        channel.postMessage({ type: "account-changed", from: "other-tab", font: true });
        channel.close();
      });
    // What the other tab sends to the panel; the mock panel lives in this page.
    await page.evaluate(
      async (bytes) => {
        await fetch("/api/client/account/console-font", {
          method: "PUT",
          headers: { "Content-Type": "application/octet-stream" },
          body: new Uint8Array(bytes),
        });
      },
      [...font("ibm-plex-mono")],
    );
    await announce();
    await expect.poll(() => families(page)).not.toEqual([first]);
    expect(await families(page)).toHaveLength(1);
    await expect(output(page)).toHaveAttribute("data-console-font", "own");

    await page.evaluate(() => fetch("/api/client/account/console-font", { method: "DELETE" }));
    await announce();
    await expect(output(page)).toHaveAttribute("data-console-font", "fira_code");
    expect(await families(page)).toEqual([]);
  });
});

/** More output than any window shows; long lines wrap anew at every width. */
async function fillOutput(page: Page) {
  await page.evaluate(() => {
    const lines = Array.from(
      { length: 300 },
      (_, index) => `line ${index} ${"with a text that wraps in small windows ".repeat(index % 4)}`,
    ).concat("the last line");
    window.dispatchEvent(
      new CustomEvent("halvo:mock-console", { detail: [{ type: "output", lines }] }),
    );
  });
  await expect(rows(page)).toContainText("the last line");
}

/** xterm corrects its scroll position some frames after a new size. */
const frames = (page: Page, count = 20) =>
  page.evaluate(async (total) => {
    for (let done = 0; done < total; done += 1) {
      await new Promise((resolve) => requestAnimationFrame(resolve));
    }
  }, count);

// Task: TASK-0590 AC-02
test.describe("the end of the output after a new size", () => {
  const follow = (page: Page) => page.locator("[data-console-follow]");
  const quickSizes = async (page: Page) => {
    for (const [width, height] of [
      [1280, 900],
      [330, 300],
    ] as const) {
      await page.setViewportSize({ width, height });
      // One frame: xterm is in the middle of its own correction then.
      await frames(page, 1);
    }
  };

  test("several window sizes in a row do not end the following", async ({ page }) => {
    await openLive(page);
    await fillOutput(page);
    // Whether xterm slips depends on its frames: one round alone often went well.
    for (let round = 0; round < 8; round += 1) {
      await quickSizes(page);
      await frames(page);
      await expect(rows(page)).toContainText("the last line");
      await expect(follow(page)).toHaveAttribute("data-console-follow", "on");
    }

    // A reader who went up is not led back to the end.
    await output(page).press("Home");
    await expect(rows(page)).not.toContainText("the last line");
    await quickSizes(page);
    await frames(page);
    await expect(follow(page)).toHaveAttribute("data-console-follow", "off");
    await expect(rows(page)).not.toContainText("the last line");
  });

  test("the own font does not end the following", async ({ page }) => {
    await breakFont(page, "hold");
    await useOwnFont(page, font("source-code-pro"));
    await followToLobby(page);
    await expect(output(page)).toHaveAttribute("data-console-font", "fira_code");
    await fillOutput(page);
    await page.evaluate(() => (window as unknown as { releaseFont: () => void }).releaseFont());
    await quickSizes(page);
    await expect(output(page)).toHaveAttribute("data-console-font", "own");
    await frames(page);
    await expect(rows(page)).toContainText("the last line");
    await expect(follow(page)).toHaveAttribute("data-console-follow", "on");
  });
});

for (const colorScheme of ["light", "dark"] as const) {
  for (const width of [1280, 390] as const) {
    test(`axe: live values and the own font (${colorScheme}, ${width} px)`, async ({ page }) => {
      await page.emulateMedia({ colorScheme });
      await useOwnFont(page, font("source-code-pro"));
      await followToLobby(page);
      await page.setViewportSize({ width, height: 900 });
      await expect(output(page)).toHaveAttribute("data-console-font", "own");
      await expect(rate(page, "read")).toContainText(/\d/);
      await expectNoAxeViolations(page);
      await expectNoHorizontalScroll(page);
    });
  }
}
