// TASK-0262: renders the raster favicons from public/favicon.svg, so the SVG
// stays the one source. Uses the Chromium of the Playwright dev dependency
// (no production dependency). Run after changing the logo:
//
//   node scripts/brand-icons.mjs
//
// Writes public/favicon.ico (32 px, a PNG inside an ICO container) and
// public/apple-touch-icon.png (180 px, the fox on the night ground, since iOS
// fills transparency with black and adds its own corner mask).
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "@playwright/test";

const publicDir = join(import.meta.dirname, "..", "public");
const svg = readFileSync(join(publicDir, "favicon.svg"), "utf8");

/** Renders the SVG into a square PNG; `ground` paints behind it, `inset` pads it. */
async function render(page, size, { scheme, ground, inset }) {
  await page.emulateMedia({ colorScheme: scheme });
  await page.setViewportSize({ width: size, height: size });
  const pad = Math.round(size * inset);
  await page.setContent(
    `<!doctype html><html><body style="margin:0;background:${ground}">` +
      `<div style="box-sizing:border-box;width:${size}px;height:${size}px;padding:${pad}px;display:grid">` +
      `${svg.replace("<svg ", '<svg width="100%" height="100%" ')}</div></body></html>`,
  );
  return page.screenshot({ type: "png", omitBackground: ground === "transparent" });
}

/** An ICO file holding one PNG image (supported by every current browser). */
function ico(png, size) {
  const header = Buffer.alloc(6 + 16);
  header.writeUInt16LE(0, 0); // reserved
  header.writeUInt16LE(1, 2); // type: icon
  header.writeUInt16LE(1, 4); // one image
  header.writeUInt8(size, 6); // width
  header.writeUInt8(size, 7); // height
  header.writeUInt8(0, 8); // no palette
  header.writeUInt8(0, 9); // reserved
  header.writeUInt16LE(1, 10); // colour planes
  header.writeUInt16LE(32, 12); // bits per pixel
  header.writeUInt32LE(png.length, 14); // image size
  header.writeUInt32LE(header.length, 18); // image offset
  return Buffer.concat([header, png]);
}

const browser = await chromium.launch();
try {
  const page = await browser.newPage({ deviceScaleFactor: 1 });
  // The tab icon: the light-scheme colours on a transparent ground.
  const favicon = await render(page, 32, { scheme: "light", ground: "transparent", inset: 0.03 });
  writeFileSync(join(publicDir, "favicon.ico"), ico(favicon, 32));
  // The home-screen icon: the dark-scheme fox on the night ground (--background).
  const touch = await render(page, 180, { scheme: "dark", ground: "#0a0f13", inset: 0.16 });
  writeFileSync(join(publicDir, "apple-touch-icon.png"), touch);
} finally {
  await browser.close();
}
