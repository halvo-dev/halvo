import { expect, type Locator, test } from "@playwright/test";
import { buttonVariants } from "../src/components/ui/button";
import {
  expectNoAxeViolations,
  expectNoAxeViolationsWithOpenMenu,
  expectNoHorizontalScroll,
} from "./axe";

// Computed CSS can be oklab/color(srgb), not just rgb(). Canvas resolves it
// and composites the actual alpha against the rendered ancestor surface.
async function focusContrast(control: Locator) {
  await control.focus();
  await expect(control).toBeFocused();
  await expect(control).toHaveCSS("outline-width", "2px");
  await expect(control).toHaveCSS("outline-style", "solid");
  return control.evaluate((element) => {
    const style = getComputedStyle(element);
    const canvas = document.createElement("canvas");
    canvas.width = canvas.height = 1;
    const ctx = canvas.getContext("2d");
    if (ctx === null) throw new Error("2D canvas unavailable");
    const ancestors: Element[] = [];
    for (let parent = element.parentElement; parent !== null; parent = parent.parentElement)
      ancestors.unshift(parent);
    ctx.fillStyle = "white";
    ctx.fillRect(0, 0, 1, 1);
    for (const ancestor of ancestors) {
      ctx.fillStyle = getComputedStyle(ancestor).backgroundColor;
      ctx.fillRect(0, 0, 1, 1);
    }
    const bg = [...ctx.getImageData(0, 0, 1, 1).data].slice(0, 3);
    ctx.fillStyle = style.outlineColor;
    ctx.fillRect(0, 0, 1, 1);
    const fg = [...ctx.getImageData(0, 0, 1, 1).data].slice(0, 3);
    const luminance = (rgb: number[]) =>
      rgb.reduce((sum, channel, index) => {
        const value = channel / 255;
        return (
          sum +
          (value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4) *
            ([0.2126, 0.7152, 0.0722][index] ?? 0)
        );
      }, 0);
    const a = luminance(bg);
    const b = luminance(fg);
    return {
      contrast: (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05),
      width: style.outlineWidth,
      style: style.outlineStyle,
      visible: element.matches(":focus-visible"),
      bg,
      fg,
    };
  });
}

for (const colorScheme of ["light", "dark"] as const) {
  // Task: TASK-0436 AC-01
  test(`opaque focus on checkbox, input, button and combobox (${colorScheme})`, async ({
    page,
  }, testInfo) => {
    await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
    await page.goto("/login?mock=fresh");
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    await page.keyboard.press("Tab");
    for (const control of [
      page.getByRole("checkbox"),
      page.getByLabel("Username or email address"),
      page.getByRole("button", { name: "Sign in", exact: true }),
    ]) {
      const result = await focusContrast(control);
      console.log(colorScheme, await control.getAttribute("name"), result);
      expect(result.visible).toBe(true);
      expect(result.width).toBe("2px");
      expect(result.style).toBe("solid");
      expect(result.contrast).toBeGreaterThanOrEqual(3);
      if ((await control.getAttribute("type")) === "checkbox")
        await page.screenshot({ path: testInfo.outputPath(`checkbox-focus-${colorScheme}.png`) });
    }
    await expectNoAxeViolations(page);
    await page.goto("/account/preferences?mock=servers");
    const combo = page.getByRole("combobox", { name: "Time zone", exact: true });
    await expect(combo).toBeVisible();
    // Task: TASK-0436 AC-06
    const surface = combo.locator("..");
    const appearance = await surface.evaluate((element, theme) => {
      const style = getComputedStyle(element);
      const canvas = document.createElement("canvas").getContext("2d");
      if (canvas === null) throw new Error("2D canvas unavailable");
      const rgb = (color: string) => {
        canvas.fillStyle = color;
        return canvas.fillStyle;
      };
      const trigger = element.querySelector("button");
      const chevron = trigger?.querySelector("svg");
      if (trigger === null || chevron === null || chevron === undefined)
        throw new Error("Missing timezone trigger/chevron");
      const group = element.getBoundingClientRect();
      const arrow = chevron.getBoundingClientRect();
      return {
        background: rgb(style.backgroundColor),
        expected: rgb(style.getPropertyValue(theme === "dark" ? "--subtle" : "--card")),
        radius: style.borderRadius,
        height: group.height,
        border: style.borderTopWidth,
        arrowAtRight: arrow.x > group.x + group.width / 2,
      };
    }, colorScheme);
    expect(appearance.background).toBe(appearance.expected);
    expect(appearance.radius).toBe("8px");
    expect(appearance.height).toBe(40);
    expect(appearance.border).toBe("1px");
    expect(appearance.arrowAtRight).toBe(true);
    for (const control of [combo, page.getByRole("button", { name: "Show all time zones" })]) {
      const result = await focusContrast(control);
      console.log(colorScheme, "timezone", result);
      expect(result.width).toBe("2px");
      expect(result.style).toBe("solid");
      expect(result.contrast).toBeGreaterThanOrEqual(3);
    }
    await combo.focus();
    await page.keyboard.press("ArrowDown");
    await expect(page.getByRole("listbox")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(combo).toBeFocused();
    await surface.screenshot({ path: testInfo.outputPath(`timezone-surface-${colorScheme}.png`) });
    // The invalid state shares controlSurface: an opaque destructive outline
    // and border, with no translucent group shadow.
    // Clone the rendered surface for the CSS state fixture: React owns the
    // real input invalid prop; preferences.test.tsx covers its validation flow.
    await surface.evaluate((group) => {
      const fixture = group.cloneNode(true);
      if (!(fixture instanceof HTMLElement) || group.parentElement === null)
        throw new Error("Missing field parent");
      fixture.dataset.timezoneInvalidFixture = "";
      const input = fixture.querySelector("input");
      if (input === null) throw new Error("Missing timezone input");
      input.removeAttribute("id");
      input.setAttribute("aria-label", "Invalid time zone fixture");
      input.setAttribute("aria-invalid", "true");
      group.parentElement.append(fixture);
    });
    const invalidSurface = page.locator("[data-timezone-invalid-fixture]");
    const invalidInput = invalidSurface.locator("input");
    expect((await focusContrast(invalidInput)).contrast).toBeGreaterThanOrEqual(3);
    const invalid = await invalidInput.evaluate((input) => {
      const canvas = document.createElement("canvas").getContext("2d");
      if (canvas === null || input.parentElement === null)
        throw new Error("Missing control surface");
      const style = getComputedStyle(input);
      const group = getComputedStyle(input.parentElement);
      const rgb = (color: string) => {
        canvas.fillStyle = color;
        return canvas.fillStyle;
      };
      return {
        outline: rgb(style.outlineColor),
        border: rgb(group.borderColor),
        expected: rgb(style.getPropertyValue("--destructive")),
        shadow: group.boxShadow,
      };
    });
    expect(invalid.outline).toBe(invalid.expected);
    expect(invalid.border).toBe(invalid.expected);
    expect(invalid.shadow).toBe("none");
    await invalidSurface.screenshot({
      path: testInfo.outputPath(`timezone-invalid-${colorScheme}.png`),
    });
  });
}

test.describe("coarse-pointer targets", () => {
  test.use({
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
    locale: "de-DE",
  });
  // Task: TASK-0436 AC-03
  test("login actions, header icons and drawer controls have separate 44px targets", async ({
    page,
  }, testInfo) => {
    await page.goto("/login?mock=fresh");
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    const assertTargets = async (controls: Locator) => {
      const boxes = await controls.evaluateAll((elements) =>
        elements
          .filter((element) => element.getClientRects().length > 0)
          .map((element) => {
            const box = element.getBoundingClientRect();
            return {
              name: element.textContent ?? element.getAttribute("aria-label"),
              x: box.x,
              y: box.y,
              width: box.width,
              height: box.height,
            };
          }),
      );
      expect(boxes.length).toBeGreaterThan(0);
      for (const box of boxes) {
        expect(box.width, JSON.stringify(box)).toBeGreaterThanOrEqual(44);
        expect(box.height, JSON.stringify(box)).toBeGreaterThanOrEqual(44);
      }
      for (const [index, a] of boxes.entries())
        for (const b of boxes.slice(index + 1)) {
          expect(
            a.x < b.x + b.width &&
              a.x + a.width > b.x &&
              a.y < b.y + b.height &&
              a.y + a.height > b.y,
            "targets must not overlap",
          ).toBe(false);
        }
    };
    await assertTargets(page.getByRole("button"));
    await page.screenshot({ path: testInfo.outputPath("touch-login-390.png") });
    await expectNoAxeViolations(page);
    await page.goto("/account/preferences?mock=servers");
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    await assertTargets(page.locator("header").getByRole("button"));
    await page.locator("header").screenshot({ path: testInfo.outputPath("touch-header-390.png") });
    const trigger = page.getByRole("button", { name: "Navigation öffnen" });
    await trigger.tap();
    const drawer = page.getByRole("dialog", { name: "Navigation", exact: true });
    await expect(drawer).toBeVisible();
    // While the drawer slides in, its boxes are rounded to just below 44.
    await drawer.evaluate((element) =>
      Promise.all(element.getAnimations({ subtree: true }).map((animation) => animation.finished)),
    );
    await assertTargets(drawer.getByRole("button", { name: "Navigation schließen" }));
    await expectNoAxeViolationsWithOpenMenu(page);
    await page.keyboard.press("Escape");
    await expect(trigger).toBeFocused();
    await page.setViewportSize({ width: 320, height: 640 });
    await expectNoHorizontalScroll(page);
  });
});

for (const colorScheme of ["light", "dark"] as const) {
  test(`density and visual evidence (${colorScheme})`, async ({ page }, testInfo) => {
    await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
    for (const viewport of [
      { width: 1440, height: 900 },
      { width: 1280, height: 800 },
      { width: 390, height: 844 },
    ]) {
      await page.setViewportSize(viewport);
      for (const [name, url] of [
        ["login", "/login?mock=fresh"],
        ["captcha-failed", "/login?mock=captcha-limited"],
        ["preferences", "/account/preferences?mock=servers"],
      ] as const) {
        await page.goto(url);
        await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
        if (name === "captcha-failed")
          await expect(page.locator("[data-captcha-state=failed]")).toBeVisible();
        await page.evaluate(() => document.fonts.ready);
        console.log(
          "density",
          colorScheme,
          name,
          viewport.width,
          await page.evaluate(() => ({
            scrollHeight: document.documentElement.scrollHeight,
            innerHeight,
            ratio: document.documentElement.scrollHeight / innerHeight,
          })),
        );
        await page.screenshot({
          path: testInfo.outputPath(`${name}-${colorScheme}-${viewport.width}.png`),
          fullPage: true,
        });
      }
    }
  });
}

for (const colorScheme of ["light", "dark"] as const) {
  // Task: TASK-0436 AC-02
  test(`disabled action surfaces stay neutral on hover and retain aria-disabled focus (${colorScheme})`, async ({
    page,
  }, testInfo) => {
    await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
    await page.goto("/login?mock=fresh");
    await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
    const fixtures = (
      ["default", "destructive", "outline", "secondary", "ghost", "link"] as const
    ).flatMap((variant) =>
      (variant === "default" || variant === "destructive"
        ? ["native", "aria", "busy", "busy-aria"]
        : ["native", "aria"]
      ).map((state) => ({ variant, state, className: buttonVariants({ variant, size: "wrap" }) })),
    );
    // Native controls with the shared variant output and the built stylesheet:
    // unavailable states, sending states, and non-filled aria-disabled hovers.
    await page.locator("main").evaluate((main, fixtures) => {
      const region = document.createElement("section");
      region.setAttribute("aria-label", "Unavailable actions");
      region.className = "grid grid-cols-2 gap-3";
      for (const fixture of fixtures) {
        const button = document.createElement("button");
        button.type = "button";
        button.textContent = `${fixture.variant} ${fixture.state}`;
        button.className = fixture.className;
        button.dataset.variant = fixture.variant;
        if (fixture.state.includes("aria")) button.setAttribute("aria-disabled", "true");
        else button.disabled = true;
        if (fixture.state.startsWith("busy")) button.setAttribute("aria-busy", "true");
        region.append(button);
      }
      main.append(region);
    }, fixtures);
    const region = page.getByRole("region", { name: "Unavailable actions" });
    for (const button of await region.getByRole("button").all()) {
      await page.mouse.move(0, 0);
      const appearance = (element: Element) => {
        const style = getComputedStyle(element);
        return [style.backgroundColor, style.borderColor, style.color, style.textDecorationLine];
      };
      const beforeHover = await button.evaluate(appearance);
      await button.hover();
      const variant = await button.getAttribute("data-variant");
      const busy = (await button.getAttribute("aria-busy")) === "true";
      const filled = variant === "default" || variant === "destructive";
      const colors = await button.evaluate(
        (element, { busy, variant }) => {
          const style = getComputedStyle(element);
          const probe = document.createElement("canvas").getContext("2d");
          if (probe === null) throw new Error("2D canvas unavailable");
          const rgb = (color: string) => {
            probe.fillStyle = color;
            return probe.fillStyle;
          };
          return {
            background: rgb(style.backgroundColor),
            expectedBackground: rgb(
              style.getPropertyValue(
                busy ? (variant === "destructive" ? "--secondary" : "--cta") : "--muted",
              ),
            ),
            text: rgb(style.color),
            expectedText: rgb(
              style.getPropertyValue(
                busy
                  ? variant === "destructive"
                    ? "--destructive"
                    : "--cta-foreground"
                  : "--muted-foreground",
              ),
            ),
            border: rgb(style.borderColor),
            transparent: rgb("transparent"),
            opacity: style.opacity,
            shadow: style.boxShadow,
            cursor: style.cursor,
          };
        },
        { busy, variant },
      );
      if (filled) {
        expect(colors.background).toBe(colors.expectedBackground);
        expect(colors.text).toBe(colors.expectedText);
        expect(colors.opacity).toBe("1");
        if (busy) expect(colors.cursor).toBe("progress");
        else {
          expect(colors.shadow).toBe("none");
          expect(colors.border).toBe(colors.transparent);
        }
      } else {
        expect(colors.opacity).toBe("0.55");
        expect(await button.evaluate(appearance)).toEqual(beforeHover);
      }
      if (await button.getAttribute("aria-disabled")) {
        await button.focus();
        await expect(button).toBeFocused();
      }
    }
    await region.screenshot({ path: testInfo.outputPath(`disabled-${colorScheme}.png`) });
  });
}

for (const colorScheme of ["light", "dark"] as const) {
  // Task: TASK-0436 AC-05
  test(`maintenance uses the shared warning callout (${colorScheme})`, async ({
    page,
  }, testInfo) => {
    await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
    await page.goto("/servers?mock=maintenance");
    const notice = page.locator("[data-notice=maintenance]");
    await expect(notice).toBeVisible();
    await expect(notice).toHaveAttribute("data-slot", "callout");
    await expect(notice.locator("..")).toHaveAttribute("aria-live", "polite");
    const colors = await notice.evaluate((element) => {
      const style = getComputedStyle(element);
      const canvas = document.createElement("canvas").getContext("2d");
      if (canvas === null) throw new Error("2D canvas unavailable");
      const rgb = (color: string) => {
        canvas.fillStyle = color;
        return canvas.fillStyle;
      };
      const icon = element.querySelector("svg");
      if (icon === null) throw new Error("Missing warning icon");
      return {
        bg: rgb(style.backgroundColor),
        expected: rgb(style.getPropertyValue("--warning-soft")),
        icon: rgb(getComputedStyle(icon).color),
        expectedIcon: rgb(style.getPropertyValue("--warning-foreground")),
      };
    });
    expect(colors.bg).toBe(colors.expected);
    expect(colors.icon).toBe(colors.expectedIcon);
    await expectNoAxeViolations(page);
    await page.screenshot({ path: testInfo.outputPath(`maintenance-${colorScheme}.png`) });
    const retry = notice.getByRole("button", { name: "Try again now" });
    await retry.focus();
    await expect(retry).toBeFocused();
  });
}
