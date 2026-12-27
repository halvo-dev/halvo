// MOCK BUILDS ONLY. TASK-0599: the TASK-0508 account preferences and the own
// console font as the panel answers them (TASK-0546). Registered before the
// account handlers of auth-account.ts, which store every preference they get:
// these add the panel's defaults to the answer, check the new values and serve
// the font. The font and the names (TASK-0639) live in this module only and are
// gone after a reload.
import { getResponse, HttpHandler, type HttpResponse, type WebSocketHandler } from "msw";
import { CONSOLE_FONT_MAX_BYTES, consoleFontProblem } from "@/features/account/console-font";
import type { Account } from "@/lib/api";
import { json, onDelete, onGet, onPatch, onPut, problem } from "@/mocks/http";

/** An sfnt header with its table directory entry; anything shorter is no font. */
const SHORTEST_FONT = 28;

/** The panel's rule for a name: no control or direction character, no line separator. */
const REFUSED_IN_NAME = /[\p{Cc}\p{Bidi_Control}\p{Zl}\p{Zp}]/u;

function refused(pointer: string) {
  return problem("validation_failed", { errors: [{ pointer, code: "validation_failed" }] });
}

export function createAccountPreferenceHandlers(
  signedIn: () => boolean,
  all: () => readonly (HttpHandler | WebSocketHandler)[],
): HttpHandler[] {
  let font: ArrayBuffer | undefined;
  let useFont = false;
  let names = { first_name: "Alex", last_name: "" };

  /** The answer of the handlers after these. */
  async function answer(request: Request): Promise<HttpResponse<never>> {
    const rest = all().filter(
      (handler): handler is HttpHandler => handler instanceof HttpHandler && !own.includes(handler),
    );
    const response = (await getResponse(rest, request)) ?? problem("not_found");
    // msw types the answer of a handler list without its body; it is the later handler's own.
    return response as HttpResponse<never>;
  }

  async function complete(response: HttpResponse<never>) {
    if (!response.ok) return response;
    const account = (await response.json()) as Account;
    return json<Account>({
      ...names,
      is_managed_externally: false,
      ...account,
      preferences: {
        content_width: "default",
        dashboard_layout: "table",
        redirect_to_admin: false,
        servers_per_page: 25,
        ...account.preferences,
        has_custom_console_font: font !== undefined,
        use_custom_console_font: useFont,
      },
    });
  }

  const own: HttpHandler[] = [
    onGet("/api/client/account", async ({ request }) => complete(await answer(request))),
    onPatch("/api/client/account", async ({ request }) => {
      const {
        preferences,
        first_name = names.first_name,
        last_name = names.last_name,
      } = await request.clone().json();
      if (REFUSED_IN_NAME.test(first_name)) return refused("/first_name");
      if (REFUSED_IN_NAME.test(last_name)) return refused("/last_name");
      const perPage = preferences?.servers_per_page;
      if (perPage !== undefined && (!Number.isInteger(perPage) || perPage < 1 || perPage > 100)) {
        return refused("/preferences/servers_per_page");
      }
      if (preferences?.use_custom_console_font === true && font === undefined) {
        return refused("/preferences/use_custom_console_font");
      }
      const response = await answer(request);
      if (response.ok) {
        useFont = preferences?.use_custom_console_font ?? useFont;
        names = { first_name, last_name };
      }
      return complete(response);
    }),
    onGet("/api/client/account/console-font", () => {
      if (!signedIn()) return problem("unauthorized");
      if (font === undefined) return problem("not_found");
      return new Response(font, { headers: { "Content-Type": "font/ttf" } });
    }),
    onPut("/api/client/account/console-font", async ({ request }) => {
      if (!signedIn()) return problem("unauthorized");
      const file = await request.blob();
      if (
        file.size < SHORTEST_FONT ||
        file.size > CONSOLE_FONT_MAX_BYTES ||
        (await consoleFontProblem(file)) !== undefined
      ) {
        return refused("");
      }
      font = await file.arrayBuffer();
      return new Response(null, { status: 204 });
    }),
    onDelete("/api/client/account/console-font", () => {
      if (!signedIn()) return problem("unauthorized");
      font = undefined;
      useFont = false;
      return new Response(null, { status: 204 });
    }),
  ];
  return own;
}
