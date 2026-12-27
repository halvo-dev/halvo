// TASK-0599 (F2-UI-03, F2-UI-04, F2-API-05): the preferences of TASK-0508 on
// `/account/preferences`, the own console font, and the names of the profile.
// Every test here proves Task: TASK-0599 AC-01; the tests of the names prove
// Task: TASK-0639 AC-03.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { accountQueryKey } from "@/features/account/account-queries";
import { consoleFontQueryKey } from "@/features/account/applied-preferences";
import {
  CONSOLE_FONT_MAX_BYTES,
  consoleFontProblem,
  uploadConsoleFont,
} from "@/features/account/console-font";
import type { Account, Schemas } from "@/lib/api";
import { makeAccount, makeSession, makeUser } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPatch, onPut, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

type AccountUpdate = Schemas["AccountUpdate"];
type Preferences = Account["preferences"];

const TTF = [0, 1, 0, 0, 0, 9];
const TAKEN_OVER =
  "Another system has taken over this account. Changes you had not saved were discarded.";

afterEach(() => {
  window.localStorage.clear();
  vi.restoreAllMocks();
});

/** The account as the panel returns it since TASK-0546, without a chosen button style. */
function currentAccount(
  preferences: Partial<Preferences> = {},
  overrides: Partial<Account> = {},
): Account {
  const base = makeAccount(overrides);
  return {
    ...base,
    preferences: {
      ...base.preferences,
      content_width: "default",
      dashboard_layout: "table",
      redirect_to_admin: false,
      servers_per_page: 25,
      has_custom_console_font: false,
      use_custom_console_font: false,
      ...preferences,
    },
  };
}

/** Serves `account`, stores every PATCH and the font calls. */
function serve(account: Account, refuse?: (body: AccountUpdate) => Response | undefined) {
  const bodies: AccountUpdate[] = [];
  const fontCalls: string[] = [];
  let stored = account;
  const setFont = (uploaded: boolean) => {
    stored = {
      ...stored,
      preferences: {
        ...stored.preferences,
        has_custom_console_font: uploaded,
        use_custom_console_font: uploaded && stored.preferences.use_custom_console_font === true,
      },
    };
  };
  server.use(
    onGet("/api/client/account", () => json(stored)),
    onPatch("/api/client/account", async ({ request }) => {
      const body = await request.json();
      bodies.push(body);
      const refusal = refuse?.(body);
      if (refusal !== undefined) return refusal;
      stored = { ...stored, preferences: { ...stored.preferences, ...body.preferences } };
      return json(stored);
    }),
    onPut("/api/client/account/console-font", ({ request }) => {
      fontCalls.push(`PUT ${request.headers.get("Content-Type")}`);
      setFont(true);
      return new Response(null, { status: 204 });
    }),
    onDelete("/api/client/account/console-font", () => {
      fontCalls.push("DELETE");
      setFont(false);
      return new Response(null, { status: 204 });
    }),
  );
  /** What another tab saved. */
  const change = (preferences: Partial<Preferences>) => {
    stored = { ...stored, preferences: { ...stored.preferences, ...preferences } };
  };
  return { bodies, fontCalls, change, stored: () => stored };
}

function open(locale?: "de") {
  signIn();
  return renderApp("/account/preferences", locale === undefined ? {} : { locale });
}

/** A promise that the test settles itself. */
function deferred() {
  let resolve = () => {};
  const promise = new Promise<void>((done) => {
    resolve = done;
  });
  return { promise, resolve: () => resolve() };
}

const region = (name: string) => screen.findByRole("region", { name });

async function save(user: ReturnType<typeof renderApp>["user"]) {
  const bar = screen.getByRole("region", { name: "Unsaved changes" });
  await user.click(within(bar).getByRole("button", { name: "Save" }));
}

function pickFont(bytes: readonly number[] | Uint8Array<ArrayBuffer>, name = "mono.ttf") {
  const input = document.querySelector<HTMLInputElement>("[data-console-font] input[type=file]");
  if (input === null) throw new Error("no file input");
  // `fireEvent`: the `accept` list only guides the file dialog, so the check must hold alone.
  fireEvent.change(input, { target: { files: [new File([new Uint8Array(bytes)], name)] } });
}

describe("each preference saves and says what it does", () => {
  it("saves the navigation with both bars and says where the pages go", async () => {
    const { bodies } = serve(currentAccount());
    const { user } = open();
    const group = await within(await region("Display")).findByRole("radiogroup", {
      name: "Navigation",
    });
    expect(group).toHaveAccessibleDescription(
      "Where the main navigation sits on wide screens. “Top bar and sidebar” keeps the everyday pages at the top and the admin pages at the side.",
    );
    await user.click(within(group).getByRole("radio", { name: "Top bar and sidebar" }));
    await save(user);
    expect(await screen.findByText("Your preferences were saved.")).toBeInTheDocument();
    expect(bodies).toEqual([{ preferences: { navigation: "mixed" } }]);
  });

  it("saves the content width and says what it changes", async () => {
    const { bodies } = serve(currentAccount());
    const { user } = open();
    const select = await within(await region("Display")).findByLabelText("Content width");
    expect(select).toHaveDisplayValue("Default");
    expect(select).toHaveAccessibleDescription(
      "How much of a wide screen the pages fill. The wider choices differ from the default only on very large screens.",
    );
    await user.selectOptions(select, "Full window width");
    await save(user);
    expect(await screen.findByText("Your preferences were saved.")).toBeInTheDocument();
    expect(bodies).toEqual([{ preferences: { content_width: "full" } }]);
  });

  it("saves the button style; without a choice the panel's own design is shown", async () => {
    const { bodies } = serve(currentAccount());
    const { user } = open();
    const select = await within(await region("Display")).findByLabelText("Button style");
    expect(select).toHaveDisplayValue("As designed for each page");
    expect(select).toHaveAccessibleDescription(
      /^Whether buttons with an icon also show their label\..*Dangerous actions, dialogs and touch screens always show it\.$/,
    );
    await user.selectOptions(select, "Icon only");
    await save(user);
    await screen.findByText("Your preferences were saved.");
    expect(bodies).toEqual([{ preferences: { button_style: "icon_button" } }]);
    // The contract cannot go back to "never chosen", so it is not offered any more.
    expect(
      within(select).queryByRole("option", { name: "As designed for each page" }),
    ).not.toBeInTheDocument();
  });

  it("saves the layout and the page size of the server list, which the list uses already", async () => {
    const { bodies } = serve(currentAccount());
    const { user } = open();
    const section = await region("Server list");
    const layout = await within(section).findByRole("radiogroup", { name: "Layout" });
    expect(layout).toHaveAccessibleDescription(/Shows your servers as rows or as cards\./);
    expect(layout).not.toHaveAccessibleDescription(/Not used yet/);
    await user.click(within(layout).getByRole("radio", { name: "Cards" }));
    const serverCount = within(section).getByLabelText("Servers per page");
    expect(serverCount).toHaveValue("25");
    expect(serverCount).toHaveAccessibleDescription(
      "How many servers the list loads at once, from 1 to 100.",
    );
    await user.clear(serverCount);
    await user.type(serverCount, "50");
    await save(user);
    // These work now: no word about a later version.
    expect(await screen.findByText("Your preferences were saved.")).toBeInTheDocument();
    expect(bodies).toEqual([{ preferences: { dashboard_layout: "grid", servers_per_page: 50 } }]);
  });

  it("refuses a page size out of range before sending and keeps what was typed", async () => {
    const { bodies } = serve(currentAccount());
    const { user } = open();
    const serverCount = await within(await region("Server list")).findByLabelText(
      "Servers per page",
    );
    await user.clear(serverCount);
    await user.type(serverCount, "101");
    await save(user);
    expect(serverCount).toHaveFocus();
    expect(serverCount).toHaveValue("101");
    expect(serverCount).toHaveAccessibleDescription(
      expect.stringContaining("Enter a whole number of servers from 1 to 100."),
    );
    expect(bodies).toEqual([]);
  });

  it("saves the start in the admin area for an admin", async () => {
    const { bodies } = serve(currentAccount());
    const { user } = open();
    const toggle = await within(await region("Server list")).findByRole("switch", {
      name: "Start in the admin area",
    });
    expect(toggle).toHaveAccessibleDescription(
      "After you sign in, the panel opens the admin area instead of your servers. A link you came from still opens its page.",
    );
    await user.click(toggle);
    await save(user);
    await screen.findByText("Your preferences were saved.");
    expect(bodies).toEqual([{ preferences: { redirect_to_admin: true } }]);
  });

  it("puts a refused value on its field", async () => {
    serve(currentAccount(), () =>
      problem("validation_failed", {
        errors: [{ pointer: "/preferences/content_width", code: "validation_failed" }],
      }),
    );
    const { user } = open();
    const select = await within(await region("Display")).findByLabelText("Content width");
    await user.selectOptions(select, "Wide");
    await save(user);
    await waitFor(() => expect(select).toHaveFocus());
    expect(select).toHaveDisplayValue("Wide");
    expect(select).toHaveAccessibleDescription(
      expect.stringContaining("Choose one of the listed options."),
    );
  });
});

describe("what is offered", () => {
  /** A signed-in user without admin rights. */
  function asUser(account: Account) {
    const user = makeUser({ root_admin: false });
    signIn();
    const calls = serve({ ...account, root_admin: false });
    server.use(
      onGet("/api/client/auth/session", () => json(makeSession(user))),
      onGet("/api/client/account/admin-grants", () =>
        json({ root: false, grants: [], auth_version: 1 }),
      ),
    );
    return { calls, ...renderApp("/account/preferences") };
  }

  it("does not offer the admin start without admin rights", async () => {
    asUser(currentAccount());
    const section = await region("Server list");
    expect(within(section).getByText("How your servers are listed.")).toBeInTheDocument();
    expect(within(section).queryByRole("switch")).not.toBeInTheDocument();
  });

  it("lets a former admin turn the admin start off", async () => {
    const { calls, user } = asUser(currentAccount({ redirect_to_admin: true }));
    const toggle = await within(await region("Server list")).findByRole("switch", {
      name: "Start in the admin area",
    });
    expect(toggle).toBeChecked();
    expect(toggle).toHaveAccessibleDescription(/your account has no admin rights any more/);
    await user.click(toggle);
    await save(user);
    await waitFor(() =>
      expect(calls.bodies).toEqual([{ preferences: { redirect_to_admin: false } }]),
    );
    // The switch stays until the page is left, so the focus has a place after the save.
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument(),
    );
    await waitFor(() => expect(toggle).toHaveFocus());
    expect(toggle).not.toBeChecked();
  });

  it("offers nothing that the panel does not return", async () => {
    serve(makeAccount());
    open();
    const display = await region("Display");
    expect(await within(display).findAllByRole("radio")).toHaveLength(2);
    expect(within(display).queryByLabelText("Content width")).not.toBeInTheDocument();
    expect(within(display).queryByLabelText("Button style")).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Server list" })).not.toBeInTheDocument();
    expect(screen.queryByText("Your own font")).not.toBeInTheDocument();
    expect(screen.queryByText(/Not used yet/)).not.toBeInTheDocument();
  });

  // Task: TASK-0600 AC-01
  it("says that both bars are one bar without admin pages", async () => {
    asUser(currentAccount());
    const group = await within(await region("Display")).findByRole("radiogroup", {
      name: "Navigation",
    });
    expect(group).toHaveAccessibleDescription(/shows you only the bar, because your account has/);
  });

  // Task: TASK-0590 AC-02
  it("marks nothing as not used yet: every preference is applied", async () => {
    serve(currentAccount({ has_custom_console_font: true }));
    open();
    const console = await region("Server console");
    expect(
      await within(console).findByRole("switch", { name: "Use your own font" }),
    ).toHaveAccessibleDescription(/^The console shows your uploaded font\./);
    expect(screen.queryByText(/not used yet/i)).not.toBeInTheDocument();
  });
});

describe("own console font", () => {
  it("names the limits before the upload, uploads the raw file and then offers its use", async () => {
    const { bodies, fontCalls } = serve(currentAccount());
    const { user } = open();
    const section = await region("Server console");
    const upload = await within(section).findByRole("button", { name: "Upload a font" });
    expect(upload).toHaveAccessibleDescription(
      /^A TTF or WOFF2 file of at most 1 MiB\..*Only you see it\.$/,
    );
    expect(within(section).getByText("No font is uploaded.")).toBeInTheDocument();
    expect(within(section).queryByRole("switch")).not.toBeInTheDocument();

    // An unsaved change of another field survives the upload.
    const size = within(section).getByLabelText("Font size in pixels");
    await user.clear(size);
    await user.type(size, "16");

    pickFont(TTF);
    expect(await within(section).findByText("Your font was uploaded.")).toHaveAttribute(
      "role",
      "status",
    );
    expect(fontCalls).toEqual(["PUT application/octet-stream"]);
    expect(size).toHaveValue("16");
    // The app never turns the picked file into a font face or an address.
    expect(document.documentElement.outerHTML).not.toMatch(/blob:|data:font/);

    const use = within(section).getByRole("switch", { name: "Use your own font" });
    expect(use).not.toBeChecked();
    await user.click(use);
    await save(user);
    await screen.findByText("Your preferences were saved.");
    expect(bodies).toEqual([
      { preferences: { console_font_size: 16, use_custom_console_font: true } },
    ]);
  });

  it.each([
    [
      "a file over 1 MiB",
      () => new Uint8Array(CONSOLE_FONT_MAX_BYTES + 1),
      "The file is larger than 1 MiB. Choose a smaller font file.",
    ],
    [
      "an SVG named .ttf",
      () => new TextEncoder().encode("<svg/>"),
      "This file is not a TTF or WOFF2 font. Choose another file.",
    ],
    [
      "an empty file",
      () => new Uint8Array(0),
      "This file is not a TTF or WOFF2 font. Choose another file.",
    ],
  ])("refuses %s without a request", async (_name, bytes, message) => {
    const { fontCalls } = serve(currentAccount());
    open();
    const section = await region("Server console");
    const upload = await within(section).findByRole("button", { name: "Upload a font" });
    pickFont(bytes());
    expect(await within(section).findByRole("alert")).toHaveTextContent(message);
    expect(upload).toHaveAccessibleDescription(expect.stringContaining(message));
    expect(fontCalls).toEqual([]);
  });

  it.each([
    [
      () => problem("validation_failed", { errors: [{ pointer: "", code: "validation_failed" }] }),
      "The panel could not read this file as a font, so nothing was saved. Choose another TTF or WOFF2 file.",
    ],
    [() => problem("not_implemented"), "This is not available on this panel yet."],
    [
      () => problem("rate_limited", { retryAfterSeconds: 60 }),
      "Too many requests. Try again in 60 seconds.",
    ],
    [
      () => Response.error(),
      "The font could not be uploaded. Check your connection and try again.",
    ],
  ])("says in words why the panel did not take the file (%#)", async (answer, message) => {
    serve(currentAccount());
    server.use(onPut("/api/client/account/console-font", answer));
    open();
    const section = await region("Server console");
    await within(section).findByRole("button", { name: "Upload a font" });
    pickFont(TTF);
    expect(await within(section).findByRole("alert")).toHaveTextContent(message);
    expect(within(section).getByText("No font is uploaded.")).toBeInTheDocument();
    expect(within(section).getByRole("button", { name: "Upload a font" })).toHaveAttribute(
      "aria-busy",
      "false",
    );
  });

  it("keeps the uploaded font when an older read of the account answers late", async () => {
    const { stored } = serve(currentAccount());
    const { queryClient } = open();
    const section = await region("Server console");
    await within(section).findByRole("button", { name: "Upload a font" });
    // Another tab saved something: a read starts before the upload and ends after it.
    const late = deferred();
    const reading = deferred();
    let answeredLate = false;
    server.use(
      onGet("/api/client/account", async () => {
        if (answeredLate) return json(stored());
        answeredLate = true;
        reading.resolve();
        await late.promise;
        return json(currentAccount());
      }),
    );
    const read = queryClient.invalidateQueries({ queryKey: accountQueryKey, exact: true });
    await reading.promise;
    pickFont(TTF);
    await within(section).findByText("Your font was uploaded.");
    late.resolve();
    await read;
    // The cache, not only the page: the page follows it one render later.
    const cached = queryClient.getQueryData<Account>(accountQueryKey);
    expect(cached?.preferences.has_custom_console_font).toBe(true);
    expect(within(section).getByText("A font is uploaded.")).toBeInTheDocument();
  });

  it("removes the font after a confirmation, turns its use off and keeps the focus", async () => {
    const { bodies, fontCalls } = serve(
      currentAccount({ has_custom_console_font: true, use_custom_console_font: true }),
    );
    const { user } = open();
    const section = await region("Server console");
    expect(await within(section).findByRole("switch")).toBeChecked();
    await user.click(within(section).getByRole("button", { name: "Remove the font" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Remove your font?" });
    await user.click(within(dialog).getByRole("button", { name: "Remove the font" }));
    expect(await within(section).findByText("Your font was removed.")).toBeInTheDocument();
    expect(fontCalls).toEqual(["DELETE"]);
    expect(within(section).queryByRole("switch")).not.toBeInTheDocument();
    // The panel turned the use off itself: nothing is left to save.
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
    expect(bodies).toEqual([]);
    await waitFor(() =>
      expect(within(section).getByRole("button", { name: "Upload a font" })).toHaveFocus(),
    );
  });

  // Task: TASK-0590 AC-02
  it("tells the other tabs that the file changed and forgets its own copy", async () => {
    serve(currentAccount({ has_custom_console_font: true, use_custom_console_font: true }));
    const { queryClient } = open();
    const section = await region("Server console");
    await within(section).findByRole("button", { name: "Replace the font" });
    queryClient.setQueryData(consoleFontQueryKey, new ArrayBuffer(4));
    const otherTab = new BroadcastChannel("halvo.account");
    const heard: unknown[] = [];
    otherTab.onmessage = (event) => heard.push(event.data);
    try {
      pickFont(TTF);
      await within(section).findByText("Your font was replaced.");
      await waitFor(() => expect(heard).toHaveLength(1));
      expect(heard[0]).toMatchObject({ type: "account-changed", font: true });
      expect(queryClient.getQueryData(consoleFontQueryKey)).toBeUndefined();
    } finally {
      otherTab.close();
    }
  });

  it("keeps the font and the dialog when the removal fails", async () => {
    serve(currentAccount({ has_custom_console_font: true }));
    server.use(onDelete("/api/client/account/console-font", () => Response.error()));
    const { user } = open();
    const section = await region("Server console");
    await user.click(await within(section).findByRole("button", { name: "Remove the font" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Remove the font" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "The font could not be removed. Check your connection and try again.",
    );
    expect(section.querySelector("[data-console-font=uploaded]")).not.toBeNull();
  });

  it("reads another tab's change again when the upload cancelled that read", async () => {
    const { change, stored } = serve(currentAccount());
    const { queryClient } = open();
    const section = await region("Server console");
    await within(section).findByRole("button", { name: "Upload a font" });
    const late = deferred();
    const reading = deferred();
    let answeredLate = false;
    server.use(
      onGet("/api/client/account", async () => {
        if (answeredLate) return json(stored());
        answeredLate = true;
        reading.resolve();
        await late.promise;
        return json(currentAccount());
      }),
    );
    change({ console_font_size: 20 });
    const read = queryClient.invalidateQueries({ queryKey: accountQueryKey, exact: true });
    await reading.promise;
    pickFont(TTF);
    await within(section).findByText("Your font was uploaded.");
    late.resolve();
    await read;
    await waitFor(() =>
      expect(
        queryClient.getQueryData<Account>(accountQueryKey)?.preferences.console_font_size,
      ).toBe(20),
    );
  });

  it("keeps a font uploaded while a save runs whose answer is older", async () => {
    serve(currentAccount());
    const { user, queryClient } = open();
    const section = await region("Server console");
    const size = await within(section).findByLabelText("Font size in pixels");
    await user.clear(size);
    await user.type(size, "16");
    const late = deferred();
    server.use(
      onPatch("/api/client/account", async () => {
        await late.promise;
        return json(currentAccount({ console_font_size: 16 }));
      }),
    );
    await save(user);
    pickFont(TTF);
    await within(section).findByText("Your font was uploaded.");
    late.resolve();
    await screen.findByText("Your preferences were saved.");
    await waitFor(() =>
      expect(
        queryClient.getQueryData<Account>(accountQueryKey)?.preferences.has_custom_console_font,
      ).toBe(true),
    );
    expect(await within(section).findByText("A font is uploaded.")).toBeInTheDocument();
  });

  it("starts with the use off when a font follows a removed one", async () => {
    const { bodies } = serve(
      currentAccount({ has_custom_console_font: true, use_custom_console_font: true }),
    );
    const { user } = open();
    const section = await region("Server console");
    await user.click(await within(section).findByRole("button", { name: "Remove the font" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Remove your font?" });
    await user.click(within(dialog).getByRole("button", { name: "Remove the font" }));
    await within(section).findByText("Your font was removed.");
    pickFont(TTF);
    await within(section).findByText("Your font was uploaded.");
    const use = await within(section).findByRole("switch");
    expect(use).not.toBeChecked();
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
    // Turning it on is a change that is saved.
    await user.click(use);
    await save(user);
    await waitFor(() =>
      expect(bodies).toEqual([{ preferences: { use_custom_console_font: true } }]),
    );
  });

  it("starts with the use off when another tab removed the font before", async () => {
    const { change } = serve(
      currentAccount({ has_custom_console_font: true, use_custom_console_font: true }),
    );
    const { queryClient } = open();
    const section = await region("Server console");
    expect(await within(section).findByRole("switch")).toBeChecked();
    change({ has_custom_console_font: false, use_custom_console_font: false });
    await queryClient.invalidateQueries({ queryKey: accountQueryKey, exact: true });
    await within(section).findByText("No font is uploaded.");
    pickFont(TTF);
    await within(section).findByText("Your font was uploaded.");
    expect(await within(section).findByRole("switch")).not.toBeChecked();
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
  });

  it("says that the font is gone when the panel refuses its use, until a new upload", async () => {
    const { change } = serve(currentAccount({ has_custom_console_font: true }), () =>
      problem("validation_failed", {
        errors: [{ pointer: "/preferences/use_custom_console_font", code: "validation_failed" }],
      }),
    );
    const { user } = open();
    const section = await region("Server console");
    await user.click(await within(section).findByRole("switch"));
    // Another tab removed it.
    change({ has_custom_console_font: false });
    await save(user);
    expect(await within(section).findByText("No font is uploaded.")).toBeInTheDocument();
    expect(within(section).queryByRole("switch")).not.toBeInTheDocument();
    const upload = within(section).getByRole("button", { name: "Upload a font" });
    await waitFor(() => expect(upload).toHaveFocus());
    expect(upload).toHaveAccessibleDescription(
      expect.stringContaining("Your uploaded font is no longer there."),
    );
    expect(screen.getByText("The panel did not accept the marked fields.")).toBeInTheDocument();
    pickFont(TTF);
    expect(await within(section).findByText("Your font was uploaded.")).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByText(/no longer there/)).not.toBeInTheDocument());
    expect(
      screen.queryByText("The panel did not accept the marked fields."),
    ).not.toBeInTheDocument();
  });

  it("knows the first bytes of TTF and WOFF2 and sends the bytes unchanged", async () => {
    expect(await consoleFontProblem(new Blob([new Uint8Array(TTF)]))).toBeUndefined();
    expect(await consoleFontProblem(new Blob(["wOF2…"]))).toBeUndefined();
    expect(await consoleFontProblem(new Blob(["true…"]))).toBeUndefined();
    expect(await consoleFontProblem(new Blob(["OTTO…"]))).toBe("type");
    expect(await consoleFontProblem(new Blob(["wOFF…"]))).toBe("type");
    let sent: number[] = [];
    server.use(
      onPut("/api/client/account/console-font", async ({ request }) => {
        sent = [...new Uint8Array(await request.arrayBuffer())];
        return new Response(null, { status: 204 });
      }),
    );
    await uploadConsoleFont(new Blob([new Uint8Array(TTF)]));
    expect(sent).toEqual(TTF);
  });
});

describe("first and last name", () => {
  async function profile(account: Partial<Account>) {
    signIn();
    server.use(onGet("/api/client/account", () => json(makeAccount(account))));
    renderApp("/account");
    const card = await screen.findByRole("region", { name: "Profile" });
    await within(card).findByText("Username", { exact: false, selector: "label, dt" });
    return card;
  }

  /**
   * A profile whose PATCH stores the names and the username, or answers
   * `refuse`. `hold` delays an answer; it stays as it was when the panel stored.
   */
  async function names(
    stored: { first_name: string; last_name: string },
    refuse?: () => Response | undefined,
    locale?: "de",
    hold?: (body: AccountUpdate) => Promise<void> | undefined,
  ) {
    const bodies: AccountUpdate[] = [];
    let current = makeAccount({ ...stored, language: locale ?? "en" });
    signIn();
    server.use(
      onGet("/api/client/account", () => json(current)),
      onPatch("/api/client/account", async ({ request }) => {
        const body = await request.json();
        bodies.push(body);
        const refusal = refuse?.();
        if (refusal !== undefined) return refusal;
        if (body.first_name !== undefined) current = { ...current, first_name: body.first_name };
        if (body.last_name !== undefined) current = { ...current, last_name: body.last_name };
        if (body.username !== undefined) current = { ...current, username: body.username };
        const answer = current;
        await hold?.(body);
        return json(answer);
      }),
    );
    const { user, queryClient } = renderApp("/account", locale === undefined ? {} : { locale });
    const card = await screen.findByRole("region", {
      name: locale === "de" ? "Profil" : "Profile",
    });
    const first = await within(card).findByLabelText(locale === "de" ? "Vorname" : "First name");
    const last = within(card).getByLabelText(locale === "de" ? "Nachname" : "Last name");
    const saveNames = () =>
      user.click(
        within(card).getByRole("button", {
          name: locale === "de" ? "Namen speichern" : "Save name",
        }),
      );
    const rename = async (username: string) => {
      const input = within(card).getByLabelText("Username");
      await user.clear(input);
      await user.type(input, username);
      await user.click(within(card).getByRole("button", { name: "Change username" }));
    };
    return {
      user,
      card,
      first,
      last,
      saveNames,
      rename,
      bodies,
      cached: () => queryClient.getQueryData<Account>(accountQueryKey),
      /** What a later read of the account brings. */
      refresh: () => queryClient.invalidateQueries({ queryKey: accountQueryKey, exact: true }),
      change: (next: Partial<Account>) => {
        current = { ...current, ...next };
      },
    };
  }

  it("saves only the changed name and shows what the panel stored", async () => {
    const { user, card, first, last, saveNames, bodies } = await names({
      first_name: "Ayşe",
      last_name: "",
    });
    expect(first).toHaveValue("Ayşe");
    expect(first).toHaveAttribute("autocomplete", "given-name");
    expect(last).toHaveValue("");
    expect(last).toHaveAttribute("autocomplete", "family-name");
    expect(last).toHaveAccessibleDescription(
      "Both names are optional. Administrators of this panel can see them.",
    );
    await user.type(last, "  Dvořák ");
    await saveNames();
    expect(await within(card).findByText("Your name was saved.")).toBeInTheDocument();
    expect(bodies).toEqual([{ last_name: "Dvořák" }]);
    expect(last).toHaveValue("Dvořák");
    expect(first).toHaveValue("Ayşe");
  });

  it("clears both names with empty fields", async () => {
    const { user, card, first, last, saveNames, bodies } = await names({
      first_name: "Ayşe",
      last_name: "Dvořák",
    });
    await user.clear(first);
    await user.clear(last);
    await saveNames();
    expect(await within(card).findByText("Your name was saved.")).toBeInTheDocument();
    expect(bodies).toEqual([{ first_name: "", last_name: "" }]);
  });

  it("checks the length in characters and whether anything changed before sending", async () => {
    const { user, card, first, last, saveNames, bodies } = await names({
      first_name: "Ayşe",
      last_name: "",
    });
    await saveNames();
    expect(first).toHaveFocus();
    expect(first).toHaveAccessibleDescription(/This is already your name\.$/);
    await user.click(last);
    await user.paste("𠮷".repeat(65));
    await saveNames();
    expect(last).toHaveFocus();
    expect(last).toHaveAttribute("aria-invalid", "true");
    expect(last).toHaveAccessibleDescription(/The name may have at most 64 characters\.$/);
    expect(first).toHaveAttribute("aria-invalid", "false");
    expect(bodies).toEqual([]);
    // 64 characters outside the basic plane are 128 UTF-16 units and still fit.
    await user.clear(last);
    await user.paste("𠮷".repeat(64));
    await saveNames();
    expect(await within(card).findByText("Your name was saved.")).toBeInTheDocument();
    expect(bodies).toEqual([{ last_name: "𠮷".repeat(64) }]);
  });

  it("puts the refusal of the panel on each refused field and keeps what was typed", async () => {
    const { user, card, first, last, saveNames } = await names(
      { first_name: "", last_name: "" },
      () =>
        problem("validation_failed", {
          errors: [{ pointer: "/last_name", code: "validation_failed" }],
        }),
    );
    await user.type(first, "Ayşe");
    await user.type(last, "Dvo\u202eřák");
    await saveNames();
    await waitFor(() => expect(last).toHaveFocus());
    expect(last).toHaveAttribute("aria-invalid", "true");
    expect(last).toHaveAccessibleDescription(
      /The panel does not accept this name\. It may contain an invisible character/,
    );
    expect(last).toHaveValue("Dvo\u202eřák");
    expect(first).toHaveAttribute("aria-invalid", "false");
    expect(within(card).queryByText("Your name was saved.")).not.toBeInTheDocument();
  });

  it("says so when the save fails for another reason", async () => {
    const { user, card, first, saveNames } = await names({ first_name: "", last_name: "" }, () =>
      problem("rate_limited", { retryAfterSeconds: 3_600 }),
    );
    await user.type(first, "Ayşe");
    await saveNames();
    expect(await within(card).findByRole("alert")).toHaveTextContent(
      "Too many requests. Try again in 60 minutes.",
    );
    expect(first).toHaveValue("Ayşe");
  });

  it("never sends a name that changed elsewhere and shows the newer one", async () => {
    const { user, card, first, last, saveNames, bodies, change, refresh } = await names({
      first_name: "Ada",
      last_name: "Old",
    });
    await user.type(first, " Maria");
    // Typed and taken back: not a change of the user either.
    await user.type(last, "er{Backspace}{Backspace}");
    change({ last_name: "Elsewhere", first_name: "Someone" });
    await refresh();
    await waitFor(() => expect(last).toHaveValue("Elsewhere"));
    expect(first).toHaveValue("Ada Maria");
    await saveNames();
    expect(await within(card).findByText("Your name was saved.")).toBeInTheDocument();
    expect(bodies).toEqual([{ first_name: "Ada Maria" }]);
    expect(last).toHaveValue("Elsewhere");
  });

  it("does not overwrite a newer name that the page has not read yet", async () => {
    const { user, card, first, last, saveNames, rename, bodies, change } = await names({
      first_name: "Ada",
      last_name: "Old",
    });
    change({ last_name: "Elsewhere" });
    await rename("server-admin");
    await within(card).findByText(/Your username is now server-admin/);
    await user.type(first, " Maria");
    await saveNames();
    await within(card).findByText("Your name was saved.");
    expect(bodies).toEqual([{ username: "server-admin" }, { first_name: "Ada Maria" }]);
    expect(last).toHaveValue("Elsewhere");
  });

  it("does not count outer spaces of a stored name as a change", async () => {
    const { user, card, first, last, saveNames, bodies } = await names({
      first_name: " Ayşe ",
      last_name: "",
    });
    await saveNames();
    expect(first).toHaveAccessibleDescription(/This is already your name\.$/);
    expect(bodies).toEqual([]);
    await user.type(last, "Dvořák");
    await saveNames();
    await within(card).findByText("Your name was saved.");
    expect(bodies).toEqual([{ last_name: "Dvořák" }]);
    expect(first).toHaveValue(" Ayşe ");
  });

  it("keeps what is typed while a save runs and saves it with the next one", async () => {
    const answer = deferred();
    const { user, card, first, last, saveNames, bodies } = await names(
      { first_name: "Ada", last_name: "Old" },
      undefined,
      undefined,
      () => answer.promise,
    );
    await user.type(first, " Maria");
    await user.type(last, "er");
    await saveNames();
    await waitFor(() => expect(bodies).toHaveLength(1));
    await user.type(first, " Luise");
    // Back to the name from before the save: a change again.
    await user.type(last, "{Backspace}{Backspace}");
    answer.resolve();
    await within(card).findByText("Your name was saved.");
    expect(first).toHaveValue("Ada Maria Luise");
    expect(last).toHaveValue("Old");
    await saveNames();
    await waitFor(() =>
      expect(bodies).toEqual([
        { first_name: "Ada Maria", last_name: "Older" },
        { first_name: "Ada Maria Luise", last_name: "Old" },
      ]),
    );
  });

  it.each(["username", "names"] as const)(
    "takes over only the own fields from a late answer (%s)",
    async (late) => {
      const answer = deferred();
      const { user, card, first, saveNames, rename, cached } = await names(
        { first_name: "Ada", last_name: "Old" },
        undefined,
        undefined,
        (body) =>
          (late === "username") === (body.username !== undefined) ? answer.promise : undefined,
      );
      const steps = {
        username: () => rename("server-admin"),
        names: async () => {
          await user.type(first, " Maria");
          await saveNames();
        },
      };
      const done = {
        username: /Your username is now server-admin/,
        names: "Your name was saved.",
      };
      const other = late === "username" ? "names" : "username";
      await steps[late]();
      await steps[other]();
      await within(card).findByText(done[other]);
      answer.resolve();
      await within(card).findByText(done[late]);
      expect(cached()).toMatchObject({ username: "server-admin", first_name: "Ada Maria" });
      expect(first).toHaveValue("Ada Maria");
    },
  );

  it("does not let an older read of the account undo a save", async () => {
    const { user, card, first, last, saveNames, cached, refresh } = await names({
      first_name: "Ada",
      last_name: "",
    });
    const late = deferred();
    const reading = deferred();
    let reads = 0;
    server.use(
      onGet("/api/client/account", async () => {
        reads += 1;
        if (reads > 1) {
          return json(makeAccount({ first_name: "Ada Maria", last_name: "Elsewhere" }));
        }
        reading.resolve();
        await late.promise;
        return json(makeAccount({ first_name: "Ada", last_name: "" }));
      }),
    );
    const read = refresh();
    await reading.promise;
    await user.type(first, " Maria");
    await saveNames();
    await within(card).findByText("Your name was saved.");
    late.resolve();
    await read;
    expect(cached()?.first_name).toBe("Ada Maria");
    // The read that was given up is repeated, so its other news still arrives.
    await waitFor(() => expect(last).toHaveValue("Elsewhere"));
    expect(first).toHaveValue("Ada Maria");
  });

  it("says why a save failed when the account is still the user's own", async () => {
    const { user, card, first, saveNames } = await names({ first_name: "", last_name: "" }, () =>
      problem("conflict"),
    );
    await user.type(first, "Ayşe");
    await saveNames();
    expect(await within(card).findByRole("alert")).toBeInTheDocument();
    expect(first).toHaveValue("Ayşe");
    expect(within(card).queryByText(TAKEN_OVER)).not.toBeInTheDocument();
  });

  it("turns read-only when another system took the account over meanwhile", async () => {
    const { user, card, first, saveNames, change } = await names(
      { first_name: "Ayşe", last_name: "" },
      () => problem("conflict"),
    );
    change({ is_managed_externally: true });
    await user.type(first, "gül");
    await saveNames();
    expect(await within(card).findByText(/Another system manages this account/)).toBeVisible();
    expect(within(card).queryByRole("textbox")).not.toBeInTheDocument();
    expect(within(card).getByText("Ayşe")).toBeInTheDocument();
    // The form is gone with its button: a live region says so, the heading has the focus.
    expect(within(card).getByText(TAKEN_OVER)).toHaveAttribute("role", "status");
    expect(within(card).queryByRole("alert")).not.toBeInTheDocument();
    await waitFor(() =>
      expect(within(card).getByRole("heading", { name: "Profile" })).toHaveFocus(),
    );
  });

  it("announces a takeover without taking the focus from another section", async () => {
    const { card, change, refresh } = await names({ first_name: "Ayşe", last_name: "" });
    const status = within(card).getAllByRole("status")[0];
    expect(status).toBeEmptyDOMElement();
    const link = screen.getByRole("link", { name: "Preferences" });
    act(() => link.focus());
    change({ is_managed_externally: true });
    await refresh();
    expect(await within(card).findByText(TAKEN_OVER)).toBe(status);
    expect(link).toHaveFocus();
    // Handed back, the forms return and the message goes.
    change({ is_managed_externally: false });
    await refresh();
    expect(await within(card).findByLabelText("First name")).toHaveValue("Ayşe");
    expect(status).toBeEmptyDOMElement();
  });

  it("has German copy in the formal address", async () => {
    const { card, first, saveNames } = await names(
      { first_name: "Ayşe", last_name: "" },
      undefined,
      "de",
    );
    await saveNames();
    expect(first).toHaveAccessibleDescription(
      "Beide Namen sind optional. Administratoren dieses Panels können sie sehen. Das ist bereits Ihr Name.",
    );
    expect(card.textContent ?? "").not.toMatch(/\b(du|dich|dir|dein|deine)\b/i);
  });

  it("shows no names when the panel returns none", async () => {
    const card = await profile({});
    expect(within(card).queryByLabelText("First name")).not.toBeInTheDocument();
    expect(within(card).queryByRole("button", { name: "Save name" })).not.toBeInTheDocument();
  });

  it("offers no form for an externally managed account", async () => {
    const card = await profile({
      is_managed_externally: true,
      first_name: "Ayşe",
      last_name: "Dvořák",
    });
    expect(within(card).getByText(/Another system manages this account/)).toBeInTheDocument();
    expect(within(card).queryByText(TAKEN_OVER)).not.toBeInTheDocument();
    expect(within(card).getByText("Dvořák")).toBeInTheDocument();
    expect(within(card).queryByRole("textbox")).not.toBeInTheDocument();
    expect(within(card).queryByRole("button")).not.toBeInTheDocument();
  });
});

describe("German copy", () => {
  it("addresses the user formally", async () => {
    serve(
      currentAccount({ has_custom_console_font: true }, { language: "de", first_name: "Alex" }),
    );
    open("de");
    const section = await region("Serverliste");
    expect(within(section).getByRole("switch", { name: "Im Admin-Bereich starten" })).toBeVisible();
    expect(
      within(await region("Serverkonsole")).getByRole("button", { name: "Schriftart ersetzen" }),
    ).toHaveAccessibleDescription(/höchstens 1 MiB.*Nur Sie sehen sie\.$/);
    const text = document.body.textContent ?? "";
    expect(text).not.toMatch(/\b(du|dich|dir|dein|deine)\b/i);
  });
});
