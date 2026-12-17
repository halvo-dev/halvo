// TASK-0586 (AC-01): "Download" saves the console output as a log file. The
// name says which server and when: `<server>-console-<YYYY-MM-DD>-<HHMMSS>.log`
// in the browser's local time, so files of several downloads sort by time.

function pad(value: number): string {
  return String(value).padStart(2, "0");
}

/** The server name as a file name part: ASCII letters and digits, "-" between words. */
function fileSlug(name: string): string {
  return name
    .normalize("NFKD")
    .replace(/[̀-ͯ]/g, "")
    .replace(/ß/g, "ss")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 48)
    .replace(/-+$/g, "");
}

/** The download's file name; `fallback` (the server ID) when the name has no usable characters. */
export function consoleLogFileName(name: string | undefined, fallback: string, at: Date): string {
  const slug = fileSlug(name ?? "") || fileSlug(fallback) || "server";
  const date = `${at.getFullYear()}-${pad(at.getMonth() + 1)}-${pad(at.getDate())}`;
  const time = `${pad(at.getHours())}${pad(at.getMinutes())}${pad(at.getSeconds())}`;
  return `${slug}-console-${date}-${time}.log`;
}
