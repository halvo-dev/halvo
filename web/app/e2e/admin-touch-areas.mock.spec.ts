// The name of a row is its link. On touch it needs 44 px without lying on the
// line below or on another control, whether the name has one line or three.
import { expect, test } from "@playwright/test";

const LISTS = [
  "/admin/mounts?mock=transfers",
  "/admin/roles?mock=servers",
  "/admin/transfers?mock=transfers",
  "/admin/users?mock=servers",
  "/admin/webhooks?mock=servers",
  "/admin/identity-providers?mock=servers",
];
const LONG =
  "Donaudampfschifffahrts-Netzwerk der Survival-Weltenbummler und ihrer Gäste in Mitteleuropa";

for (const width of [320, 390]) {
  test.describe(`row links on touch at ${width} px`, () => {
    test.use({ viewport: { width, height: 844 }, hasTouch: true, isMobile: true });

    for (const path of LISTS) {
      test(path, async ({ page }) => {
        await page.goto(path);
        const links = page
          .getByRole("main")
          .locator('a[class*="hyphens-manual"][class*="font-semibold"]');
        await expect(links.first()).toBeVisible();
        for (const name of ["Hub", LONG]) {
          const problems = await links.evaluateAll((all, text) => {
            const found: string[] = [];
            for (const link of all as HTMLElement[]) {
              link.textContent = text;
              link.scrollIntoView({ block: "center" });
              const box = link.getBoundingClientRect();
              const middle = box.y + box.height / 2;
              const area = Number.parseFloat(getComputedStyle(link, "::after").height);
              const height = Math.max(Number.isNaN(area) ? 0 : area, box.height);
              if (height < 44) found.push(`${text}: ${height} px high`);
              // The text itself stays clear of every other text of its row.
              const row = link.closest("li, tr") ?? document.body;
              const lines = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
              const range = document.createRange();
              while (lines.nextNode()) {
                const node = lines.currentNode;
                if (link.contains(node) || (node.textContent ?? "").trim() === "") continue;
                if (node.parentElement?.checkVisibility() !== true) continue;
                range.selectNodeContents(node);
                for (const other of range.getClientRects()) {
                  if (other.width <= 1 || other.height <= 1) continue;
                  const over =
                    Math.min(other.bottom, box.bottom) - Math.max(other.top, box.top) > 2 &&
                    Math.min(other.right, box.right) - Math.max(other.left, box.left) > 1;
                  if (over) found.push(`${text}: lies on "${node.textContent}"`);
                }
              }
              // The touch area reaches 21 px to both sides and takes no other control's place.
              for (const y of [middle - 21, middle + 21]) {
                const hit = document.elementFromPoint(box.x + box.width / 2, y);
                if (hit !== link && hit?.closest("a, button, input") === null)
                  found.push(`${text}: no touch at ${Math.round(y - middle)} px`);
              }
              for (const control of row.querySelectorAll("a, button, input")) {
                if (control === link || !control.checkVisibility()) continue;
                const { x, y, width: w, height: h } = control.getBoundingClientRect();
                const hit = document.elementFromPoint(x + w / 2, y + h / 2);
                if (hit === link) found.push(`${text}: covers ${control.textContent}`);
              }
            }
            return found;
          }, name);
          expect(problems).toEqual([]);
        }
      });
    }
  });
}
