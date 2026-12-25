// MOCK ONLY (TASK-0586): console commands that print what the console extras
// handle, for e2e/console-extras.mock.spec.ts: web addresses and hostile
// schemes (links), a carriage-return progress bar, and a password prompt.
import type { ServerMessage } from "@halvo/ws-types";

const ESC = String.fromCharCode(27);

/** The documentation address the link test opens (routed by the spec, never fetched). */
export const DOCS_URL = "https://docs.example.org/console";

const REPLIES: Record<string, readonly string[]> = {
  links: [
    // Coloured, so the address is its own run of cells (the spec clicks it).
    `[12:00:10 INFO]: Guide: ${ESC}[36m${DOCS_URL}${ESC}[0m.`,
    `[12:00:11 INFO]: Map: ${ESC}[35mhttp://map.example:8123/#world${ESC}[0m`,
    `[12:00:12 WARN]: Ignored ${ESC}[31mjavascript:alert(document.domain)${ESC}[0m`,
    `[12:00:12 WARN]: Ignored ${ESC}[31mdata:text/html,hi${ESC}[0m`,
  ],
  progress: [
    "Preparing spawn area: 0%\rPreparing spawn area: 12%\rPreparing spawn area: 57%\rPreparing spawn area: 100%",
    "[12:00:13 INFO]: Done preparing level",
  ],
  // The 16 ANSI colours as text, bold, background, black and white on it, and inverted.
  palette: ["30", "31", "32", "33", "34", "35", "36", "37"].flatMap((normal) => {
    const base = Number(normal);
    return [base, base + 60].map(
      (code) =>
        `${ESC}[${code}m${String(code).padEnd(3)} text${ESC}[0m  ${ESC}[1;${code}mbold${ESC}[0m  ${ESC}[${code + 10}m default ${ESC}[30m black ${ESC}[97m white ${ESC}[0m  ${ESC}[7;${code}m inverse ${ESC}[0m`,
    );
  }),
  login: ["[12:00:14 INFO]: Remote console login", "Enter password for admin:"],
};

// After "login" the next command is the password: answered, never echoed.
let awaitingPassword = false;

/**
 * Answers a console command of the extras; returns false for any other
 * command, which the mock panel then echoes as before.
 */
export function replyWithConsoleExtras(
  line: string,
  send: (message: ServerMessage) => void,
): boolean {
  if (awaitingPassword) {
    awaitingPassword = false;
    send({ type: "output", lines: ["[12:00:15 INFO]: Logged in as admin"] });
    return true;
  }
  const reply = REPLIES[line];
  if (reply === undefined) return false;
  awaitingPassword = line === "login";
  send({ type: "output", lines: [...reply] });
  return true;
}
