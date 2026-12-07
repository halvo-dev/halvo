// Browser downloads in one place (audit WEB-13): the daemon form POST that
// carries a download token, the validator for its target URL, and saving a
// text the page already holds as a local file.

/**
 * The form action for a daemon download URL from the panel: http(s) only,
 * without credentials, query or fragment, and, when `path` is given, with a
 * matching path. Returns origin and path, or undefined for anything else.
 */
export function daemonFormAction(url: string, path?: RegExp): string | undefined {
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    return undefined;
  }
  if (parsed.protocol !== "https:" && parsed.protocol !== "http:") return undefined;
  if (parsed.username !== "" || parsed.password !== "") return undefined;
  if (parsed.search !== "" || parsed.hash !== "") return undefined;
  if (path !== undefined && !path.test(parsed.pathname)) return undefined;
  return `${parsed.origin}${parsed.pathname}`;
}

/**
 * Submits a top-level form `POST` with `token` and `fields` (never a hidden
 * iframe: a cookie set in a cross-site frame is a blocked third-party cookie,
 * SPEC-0014 D61). The token goes into the form right before submit and is
 * removed right after, even when submitting throws; it never enters a URL or
 * storage (S-13).
 */
export function postTokenForm(
  action: string,
  token: string,
  fields: readonly (readonly [string, string])[] = [],
): void {
  const form = document.createElement("form");
  form.method = "post";
  form.enctype = "application/x-www-form-urlencoded";
  form.action = action;
  form.hidden = true;
  const tokenField = document.createElement("input");
  tokenField.type = "hidden";
  tokenField.name = "token";
  form.append(tokenField);
  for (const [name, value] of fields) {
    const field = document.createElement("input");
    field.type = "hidden";
    field.name = name;
    field.value = value;
    form.append(field);
  }
  document.body.append(form);
  tokenField.value = token;
  try {
    form.submit();
  } finally {
    tokenField.value = "";
    form.remove();
  }
}

/** Saves `text` as a local file named `name`; no server or token involved. */
export function saveTextFile(name: string, text: string, type: string): void {
  const url = URL.createObjectURL(new Blob([text], { type }));
  const link = document.createElement("a");
  link.href = url;
  link.download = name;
  link.hidden = true;
  document.body.append(link);
  link.click();
  link.remove();
  setTimeout(() => URL.revokeObjectURL(url), 0);
}
