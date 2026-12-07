import { nearestPaletteIndex } from "@/features/console/palette";

const ESC = String.fromCharCode(27);
// An SGR sequence: CSI <parameters> m.
const SGR = new RegExp(`${ESC}\\[([0-9;:]*)m`, "g");

function clampByte(value: string | undefined): number {
  const number = Number(value);
  return Number.isFinite(number) ? Math.min(255, Math.max(0, Math.round(number))) : 0;
}

function downgradeParameters(parameters: string): string {
  const parts = parameters.split(";");
  const out: string[] = [];
  for (let index = 0; index < parts.length; index += 1) {
    const part = parts[index] ?? "";
    // Colon form: 38:2::r:g:b or 38:2:r:g:b (ITU T.416).
    const colon = part.split(":");
    if ((colon[0] === "38" || colon[0] === "48") && colon[1] === "2" && colon.length >= 5) {
      const [r, g, b] = colon.slice(-3);
      out.push(`${colon[0]}:5:${nearestPaletteIndex(clampByte(r), clampByte(g), clampByte(b))}`);
      continue;
    }
    // Semicolon form: 38;2;r;g;b. 38;5;n is already a palette colour; keep it whole.
    if ((part === "38" || part === "48") && parts[index + 1] === "2") {
      const [r, g, b] = parts.slice(index + 2, index + 5);
      out.push(part, "5", String(nearestPaletteIndex(clampByte(r), clampByte(g), clampByte(b))));
      index += 4;
      continue;
    }
    if ((part === "38" || part === "48") && parts[index + 1] === "5") {
      out.push(part, "5", parts[index + 2] ?? "");
      index += 2;
      continue;
    }
    out.push(part);
  }
  return out.join(";");
}

/**
 * Rewrites 24-bit SGR colours (`38;2;r;g;b`, `48;2;…`) to the nearest 256-colour
 * palette index. xterm.js draws true colours with inline `style` attributes,
 * which the CSP blocks; palette colours are classes styled by
 * `terminal-colors.css`. Everything else in the line is passed through unchanged.
 */
export function downgradeTrueColor(line: string): string {
  if (!line.includes(ESC)) return line;
  return line.replace(SGR, (_, parameters: string) => `${ESC}[${downgradeParameters(parameters)}m`);
}
