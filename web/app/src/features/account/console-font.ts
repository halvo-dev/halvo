// TASK-0599 (F2-UI-04): the account's own console font. The panel checks every
// file from its bytes and stores it for this account only; the app never
// renders a picked file itself (it only reads the first four bytes to refuse a
// wrong file before the upload).
import { api, unwrap } from "@/lib/api";

/** The contract's `maxLength` of the upload (1 MiB). */
export const CONSOLE_FONT_MAX_BYTES = 1024 * 1024;

/** For the file dialog only; the bytes decide. */
export const CONSOLE_FONT_ACCEPT = ".ttf,.woff2,font/ttf,font/woff2";

/** The first four bytes of the files the panel reads: TrueType (two spellings) and WOFF2. */
const SIGNATURES: readonly string[] = ["\u0000\u0001\u0000\u0000", "true", "wOF2"];

/**
 * A check before the upload. The type comes from the first bytes: browsers
 * report no reliable media type for fonts, and a renamed file keeps its bytes.
 */
export async function consoleFontProblem(file: Blob): Promise<"type" | "size" | undefined> {
  if (file.size > CONSOLE_FONT_MAX_BYTES) return "size";
  const head = new Uint8Array(await file.slice(0, 4).arrayBuffer());
  return SIGNATURES.includes(String.fromCharCode(...head)) ? undefined : "type";
}

export async function uploadConsoleFont(file: Blob): Promise<void> {
  await unwrap(
    api.PUT("/api/client/account/console-font", {
      // The contract body is the raw file; the typed placeholder is replaced by it.
      body: "",
      bodySerializer: () => file,
      headers: { "Content-Type": "application/octet-stream" },
    }),
  );
}

export async function removeConsoleFont(): Promise<void> {
  await unwrap(api.DELETE("/api/client/account/console-font"));
}
