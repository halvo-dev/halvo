// TASK-0441 (AC-03): a disabled input, select or textarea looks unavailable in
// both themes, by the unavailable rule of DESIGN.md (Button): a borderless
// `--muted` slab with a `--muted-foreground` value at opacity 1. Before, the
// dark theme's `dark:bg-subtle` won over `disabled:bg-muted`, so a disabled
// control kept the enabled surface and edge. The label stays readable.
// Task: TASK-0441 AC-03
import { expect, type Locator, type Page, test } from "@playwright/test";

const LOBBY = "/servers/srv_01jd0000000000000000000001";

test.use({ trace: "off", video: "off", viewport: { width: 1280, height: 800 } });

interface Look {
  background: string;
  border: string;
  borderWidth: string;
  color: string;
  opacity: string;
}

/** The settled look (the controls transition their surface and edge). */
async function look(control: Locator): Promise<Look> {
  await control.evaluate((element) =>
    Promise.all(element.getAnimations().map((animation) => animation.finished)),
  );
  return control.evaluate((element) => {
    const style = getComputedStyle(element);
    return {
      background: style.backgroundColor,
      border: style.borderTopColor,
      borderWidth: style.borderTopWidth,
      color: style.color,
      opacity: style.opacity,
    };
  });
}

/** A CSS variable of the root, resolved to the same rgb() form as computed colours. */
async function token(page: Page, name: string, property: "color" | "backgroundColor") {
  return page.evaluate(
    ({ name, property }) => {
      const probe = document.createElement("span");
      probe.style[property] = `var(${name})`;
      document.body.append(probe);
      const value = getComputedStyle(probe)[property];
      probe.remove();
      return value;
    },
    { name, property },
  );
}

/** WCAG contrast of the label text against the surface it sits on. */
async function labelContrast(label: Locator): Promise<number> {
  return label.evaluate((element) => {
    const rgb = (value: string) => {
      const canvas = document.createElement("canvas");
      canvas.width = canvas.height = 1;
      const ctx = canvas.getContext("2d");
      if (ctx === null) throw new Error("no canvas");
      ctx.fillStyle = value;
      ctx.fillRect(0, 0, 1, 1);
      return [...ctx.getImageData(0, 0, 1, 1).data.slice(0, 3)];
    };
    const weights = [0.2126, 0.7152, 0.0722];
    const luminance = (channels: number[]) =>
      channels.reduce((sum, channel, index) => {
        const c = channel / 255;
        const linear = c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
        return sum + linear * (weights[index] ?? 0);
      }, 0);
    let surface: Element | null = element;
    let background = "rgba(0, 0, 0, 0)";
    while (surface !== null) {
      background = getComputedStyle(surface).backgroundColor;
      if (background !== "rgba(0, 0, 0, 0)" && background !== "transparent") break;
      surface = surface.parentElement;
    }
    const style = getComputedStyle(element);
    const a = luminance(rgb(style.color));
    const b = luminance(rgb(background));
    return ((Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05)) * Number(style.opacity);
  });
}

async function expectUnavailable(page: Page, control: Locator, label: Locator) {
  const enabled = await look(control);
  await control.evaluate((element) => {
    (element as HTMLInputElement).disabled = true;
  });
  const disabled = await look(control);
  const muted = await token(page, "--muted", "backgroundColor");
  const mutedForeground = await token(page, "--muted-foreground", "color");
  expect(disabled.background).not.toBe(enabled.background);
  expect(disabled.background).toBe(muted);
  expect(disabled.color).toBe(mutedForeground);
  expect(disabled.border).toBe("rgba(0, 0, 0, 0)");
  expect(disabled.opacity).toBe("1");
  // No hover edge on an unavailable control.
  await control.hover({ force: true });
  expect((await look(control)).border).toBe("rgba(0, 0, 0, 0)");
  expect(await labelContrast(label)).toBeGreaterThanOrEqual(4.5);
}

for (const scheme of ["light", "dark"] as const) {
  test.describe(`${scheme}`, () => {
    test.beforeEach(async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme });
    });

    test(`a disabled select looks unavailable (${scheme})`, async ({ page }) => {
      await page.goto(`${LOBBY}/startup?mock=servers`);
      const select = page.locator("select").first();
      await expect(select).toBeEnabled();
      const id = await select.getAttribute("id");
      await expectUnavailable(page, select, page.locator(`label[for="${id}"]`));
    });

    test(`a disabled input and textarea look unavailable (${scheme})`, async ({ page }) => {
      await page.goto(`${LOBBY}/settings?mock=servers`);
      const name = page.getByLabel("Name", { exact: true });
      await expect(name).toBeEditable();
      await expectUnavailable(
        page,
        name,
        page.locator(`label[for="${await name.getAttribute("id")}"]`),
      );
      const description = page.getByLabel("Description", { exact: true });
      await expectUnavailable(
        page,
        description,
        page.locator(`label[for="${await description.getAttribute("id")}"]`),
      );
    });
  });
}
