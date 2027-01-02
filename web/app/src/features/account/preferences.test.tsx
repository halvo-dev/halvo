// TASK-0177 (SPEC-0009 D25, D77; P-AUTH-09): language and time zone, the
// display preferences and the security notice toggle on `/account/preferences`.
// They are `account_settings` (contracts/access.yaml): no sudo.
import { act, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { matchesZone, zoneList, zoneSearchText } from "@/features/account/timezone-combobox";
import type { Schemas } from "@/lib/api";
import { activateLocale, i18n } from "@/lib/i18n";
import { makeAccount } from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { withoutTranslation } from "@/test/languages";
import { server } from "@/test/msw";

type AccountUpdate = Schemas["AccountUpdate"];

afterEach(() => {
  window.localStorage.clear();
  vi.restoreAllMocks();
});

/** Serves the account and records every PATCH body; the answer merges the change. */
function serveAccount(
  overrides: Parameters<typeof makeAccount>[0] = {},
  answer?: (body: AccountUpdate) => Response | undefined,
) {
  let account = makeAccount(overrides);
  const bodies: AccountUpdate[] = [];
  let sudoAsked = 0;
  server.use(
    onGet("/api/client/account", () => json(account)),
    onPatch("/api/client/account", async ({ request }) => {
      const body = await request.json();
      bodies.push(body);
      const custom = answer?.(body);
      if (custom !== undefined) return custom;
      account = {
        ...account,
        ...(body.timezone !== undefined ? { timezone: body.timezone } : {}),
        ...(body.language !== undefined ? { language: body.language } : {}),
        ...(body.security_notices !== undefined ? { security_notices: body.security_notices } : {}),
        preferences: { ...account.preferences, ...body.preferences },
      };
      return json(account);
    }),
    onPost("/api/client/auth/sudo", () => {
      sudoAsked += 1;
      return problem("internal");
    }),
  );
  return { bodies, sudoAsked: () => sudoAsked };
}

/** The page's one save bar (TASK-0288), in English or German. */
function saveBar(): HTMLElement {
  return screen.getByRole("region", { name: /^(Unsaved changes|Ungespeicherte Änderungen)$/ });
}

function saveButton(): HTMLElement {
  return within(saveBar()).getByRole("button", { name: /^(Save|Speichern)$/ });
}

function region(name: string) {
  return screen.findByRole("region", { name });
}

const languageField = (section: HTMLElement, name = "Language") =>
  within(section).findByRole("combobox", { name });

describe("loading and errors", () => {
  it("shows a loading status while the account loads", async () => {
    signIn();
    server.use(onGet("/api/client/account", () => new Promise<never>(() => {})));
    renderApp("/account/preferences");
    // One status for the page, not one per card (F3).
    expect(await screen.findByText("Loading your preferences…")).toHaveAttribute("role", "status");
    expect(screen.getAllByText("Loading your preferences…")).toHaveLength(1);
    expect(screen.queryByRole("region", { name: "Display" })).not.toBeInTheDocument();
  });

  it("shows the failure with a retry", async () => {
    signIn();
    // The account fails until the user retries (the `_app` route already read it
    // once for the navigation layout, TASK-0180, so the call count is no anchor).
    let failing = true;
    server.use(
      onGet("/api/client/account", () => (failing ? problem("internal") : json(makeAccount()))),
    );
    const { user } = renderApp("/account/preferences");
    expect(await screen.findByText("Your preferences could not be loaded")).toBeInTheDocument();
    // One alert and one retry for the page (F3).
    expect(screen.getAllByText("Your preferences could not be loaded")).toHaveLength(1);
    const retry = screen.getAllByRole("button", { name: "Try again" });
    expect(retry).toHaveLength(1);
    failing = false;
    await user.click(retry[0] as HTMLElement);
    expect(
      await within(await region("Server console")).findByLabelText("Font size in pixels"),
    ).toHaveValue("14");
  });

  it("sends an expired session to the sign-in page", async () => {
    signIn();
    serveAccount({}, () => {
      // The session ended meanwhile: every call answers 401 now.
      server.use(onGet("/api/client/auth/session", () => problem("unauthorized")));
      return problem("unauthorized");
    });
    // The unsaved toggle asks before leaving (useUnsavedChangesGuard); the user agrees.
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(true);
    const { user, router } = renderApp("/account/preferences");
    const section = await region("Security notices");
    await user.click(await within(section).findByLabelText("Email me when my sign-in changes"));
    await user.click(saveButton());
    await waitFor(() => expect(router.state.location.pathname).toBe("/login"));
    expect(confirm).toHaveBeenCalledWith("Discard your unsaved changes?");
  });
});

describe("language and time zone (D25)", () => {
  it("shows the saved values and the tab in the account navigation", async () => {
    signIn();
    serveAccount({ timezone: "America/New_York" });
    renderApp("/account/preferences");
    const section = await region("Language and time zone");
    expect(await languageField(section)).toHaveDisplayValue("English");
    expect(within(section).getByRole("combobox", { name: "Time zone" })).toHaveValue(
      "America/New_York",
    );
    expect(
      within(screen.getByRole("navigation", { name: "Account sections" })).getByRole("link", {
        name: "Preferences",
      }),
    ).toHaveAttribute("aria-current", "page");
  });

  // Task: TASK-0672 AC-01
  it("shows a stored language without translations by its name", async () => {
    withoutTranslation("fr");
    signIn();
    const { bodies } = serveAccount({ language: "fr" });
    const { user } = renderApp("/account/preferences");
    const section = await region("Language and time zone");
    const language = await languageField(section);
    expect(language).toHaveDisplayValue("Français (machine-translated)");
    await user.selectOptions(language, "Deutsch");
    await user.selectOptions(language, "fr");
    expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();
    expect(bodies).toEqual([]);
  });

  it("switches the UI to German at once and saves only the language, without sudo", async () => {
    signIn();
    const { bodies, sudoAsked } = serveAccount();
    const { user } = renderApp("/account/preferences");
    const section = await region("Language and time zone");
    await user.selectOptions(await languageField(section), "Deutsch");
    const save = saveButton();
    await user.click(save);
    expect(
      await screen.findByRole("heading", { level: 1, name: "Kontoeinstellungen" }),
    ).toBeInTheDocument();
    expect(bodies).toEqual([{ language: "de" }]);
    expect(sudoAsked()).toBe(0);
    expect(i18n.locale).toBe("de");
    expect(document.documentElement.lang).toBe("de");
    expect(window.localStorage.getItem("halvo.locale")).toBe("de");
    const german = await region("Sprache und Zeitzone");
    expect(await screen.findByText("Ihre Einstellungen wurden gespeichert.")).toBeInTheDocument();
    // The save bar is gone; focus goes back to the changed field, now labelled in German.
    const language = await languageField(german, "Sprache");
    expect(language).toHaveDisplayValue("Deutsch");
    await waitFor(() => expect(language).toHaveFocus());
  });

  it("finds a zone by typing part of its name and saves it", async () => {
    signIn();
    const { bodies } = serveAccount();
    const { user } = renderApp("/account/preferences");
    const section = await region("Language and time zone");
    const input = await within(section).findByRole("combobox", { name: "Time zone" });
    await user.clear(input);
    await user.type(input, "new york");
    await user.click(await screen.findByRole("option", { name: /America\/New_York/ }));
    expect(input).toHaveValue("America/New_York");
    await user.click(saveButton());
    expect(await screen.findByText("Your preferences were saved.")).toBeInTheDocument();
    expect(bodies).toEqual([{ timezone: "America/New_York" }]);
  });

  it("says when no zone matches", async () => {
    signIn();
    serveAccount();
    const { user } = renderApp("/account/preferences");
    const input = await within(await region("Language and time zone")).findByRole("combobox", {
      name: "Time zone",
    });
    await user.clear(input);
    await user.type(input, "atlantis");
    expect(
      await screen.findByText(
        "No time zone matches. Try another city, a region or an offset such as GMT+1.",
      ),
    ).toBeInTheDocument();
    expect(screen.queryAllByRole("option")).toEqual([]);
  });

  it("matches zone names without the slashes and underscores", () => {
    const newYork = zoneSearchText("America/New_York", "en");
    expect(matchesZone(newYork, "new york")).toBe(true);
    expect(matchesZone(newYork, "America/New")).toBe(true);
    expect(matchesZone(zoneSearchText("Europe/Berlin", "en"), "  ")).toBe(true);
    expect(matchesZone(zoneSearchText("Europe/Berlin", "en"), "paris")).toBe(false);
  });

  it("matches accents both ways, German names, offsets and generic names (F2)", () => {
    const de = (zone: string) => zoneSearchText(zone, "de");
    expect(matchesZone(de("Europe/Zurich"), "zürich")).toBe(true);
    expect(matchesZone(de("America/Sao_Paulo"), "são paulo")).toBe(true);
    expect(matchesZone(de("America/Sao_Paulo"), "sao paulo")).toBe(true);
    expect(matchesZone(de("Europe/Vienna"), "Wien")).toBe(true);
    expect(matchesZone(de("Asia/Tokyo"), "tokio")).toBe(true);
    expect(matchesZone(de("Europe/Copenhagen"), "kopenhagen")).toBe(true);
    expect(matchesZone(de("Europe/Moscow"), "moskau")).toBe(true);
    expect(matchesZone(de("Asia/Tokyo"), "GMT+9")).toBe(true);
    expect(matchesZone(de("Europe/Berlin"), "mitteleuropäische")).toBe(true);
    expect(matchesZone(de("Europe/Vienna"), "Europa")).toBe(true);
    expect(matchesZone(de("Europe/Vienna"), "Austria")).toBe(true);
    expect(matchesZone(de("Asia/Tokyo"), "wien")).toBe(false);
  });

  it("finds Vienna by its German name in the list", async () => {
    signIn();
    serveAccount();
    const { user } = renderApp("/account/preferences");
    const input = await within(await region("Language and time zone")).findByRole("combobox", {
      name: "Time zone",
    });
    await user.clear(input);
    await user.type(input, "Wien");
    expect(await screen.findByRole("option", { name: /Europe\/Vienna/ })).toBeInTheDocument();
    expect(screen.getAllByRole("option")).toHaveLength(1);
  });

  it("always lists the account's and the device's own zone (F5)", () => {
    const zones = zoneList("Etc/Account_Only", "Etc/Device_Alias");
    expect(zones).toContain("Etc/Account_Only");
    expect(zones).toContain("Etc/Device_Alias");
    expect(zones).toContain("UTC");
    expect(zones).toEqual([...zones].sort((a, b) => a.localeCompare(b, "en")));
  });

  it("puts a refused zone on the field and focuses it", async () => {
    signIn();
    serveAccount({ timezone: "UTC" }, (body) =>
      body.timezone !== undefined
        ? problem("validation_failed", {
            errors: [{ pointer: "/timezone", code: "validation_failed" }],
          })
        : undefined,
    );
    const { user } = renderApp("/account/preferences");
    const section = await region("Language and time zone");
    const input = await within(section).findByRole("combobox", { name: "Time zone" });
    await user.clear(input);
    await user.type(input, "Europe/Berlin");
    await user.click(await screen.findByRole("option", { name: /Europe\/Berlin/ }));
    await user.click(saveButton());
    await waitFor(() => expect(input).toHaveFocus());
    expect(input).toHaveAttribute("aria-invalid", "true");
    expect(input).toHaveAccessibleDescription(
      expect.stringContaining(
        "The panel does not know this time zone. Choose another one from the list.",
      ),
    );
  });

  it("offers saving only while something changed, and discards (P-11)", async () => {
    signIn();
    const { bodies } = serveAccount();
    const { user } = renderApp("/account/preferences");
    const section = await region("Language and time zone");
    const language = await languageField(section);
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
    await user.selectOptions(language, "Deutsch");
    expect(within(saveBar()).getByText("1 unsaved change")).toBeVisible();
    await user.click(within(saveBar()).getByRole("button", { name: "Discard" }));
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
    expect(language).toHaveDisplayValue("English");
    expect(await screen.findByText("Changes discarded.")).toBeInTheDocument();
    expect(bodies).toEqual([]);
  });

  it("applies the account's language over the stored choice; a time-zone-only save keeps it (SPEC-0013 D16)", async () => {
    signIn();
    // This browser chose German earlier; the account says English, which wins signed in.
    window.localStorage.setItem("halvo.locale", "de");
    const { bodies } = serveAccount({ language: "en", timezone: "UTC" });
    const { user } = renderApp("/account/preferences", { locale: "de" });
    const section = await region("Language and time zone");
    expect(i18n.locale).toBe("en");
    expect(window.localStorage.getItem("halvo.locale")).toBe("en");
    const input = await within(section).findByRole("combobox", { name: "Time zone" });
    await user.clear(input);
    await user.type(input, "Tokyo");
    await user.click(await screen.findByRole("option", { name: /Asia\/Tokyo/ }));
    await user.click(saveButton());
    expect(await screen.findByText("Your preferences were saved.")).toBeInTheDocument();
    expect(bodies).toEqual([{ timezone: "Asia/Tokyo" }]);
    expect(i18n.locale).toBe("en");
    expect(window.localStorage.getItem("halvo.locale")).toBe("en");
  });

  it("switches from the account's German to English and stores it (SPEC-0013 D16)", async () => {
    signIn();
    const { bodies } = serveAccount({ language: "de" });
    const { user } = renderApp("/account/preferences");
    // Signed in, the account's German applies although the test rendered in English.
    const section = await region("Sprache und Zeitzone");
    await user.selectOptions(await languageField(section, "Sprache"), "English");
    await user.click(saveButton());
    await screen.findByText("Your preferences were saved.");
    expect(bodies).toEqual([{ language: "en" }]);
    expect(window.localStorage.getItem("halvo.locale")).toBe("en");
    expect(i18n.locale).toBe("en");
  });

  it("shows the wait of a rate limit and keeps the choice", async () => {
    signIn();
    serveAccount({}, () => problem("rate_limited", { retryAfterSeconds: 60 }));
    const { user } = renderApp("/account/preferences");
    const section = await region("Language and time zone");
    await user.selectOptions(await languageField(section), "Deutsch");
    await user.click(saveButton());
    expect(await within(saveBar()).findByRole("alert")).toHaveTextContent(
      "Too many requests. Try again in 60 seconds.",
    );
    expect(await languageField(section)).toHaveDisplayValue("Deutsch");
    expect(i18n.locale).toBe("en");
  });

  it("explains a suspended account", async () => {
    signIn();
    serveAccount({}, () => problem("account_suspended"));
    const { user } = renderApp("/account/preferences");
    const section = await region("Language and time zone");
    await user.selectOptions(await languageField(section), "Deutsch");
    await user.click(saveButton());
    expect(await within(saveBar()).findByRole("alert")).toHaveTextContent(
      "This account cannot be used right now. Please contact an admin.",
    );
  });

  it("shows a network failure", async () => {
    signIn();
    serveAccount({}, () => Response.error());
    const { user } = renderApp("/account/preferences");
    const section = await region("Language and time zone");
    await user.selectOptions(await languageField(section), "Deutsch");
    await user.click(saveButton());
    expect(await within(saveBar()).findByRole("alert")).toHaveTextContent(
      "The preferences could not be saved. Check your connection and try again.",
    );
  });
});

describe("display preferences (D25)", () => {
  it("checks the ranges before sending and focuses the first wrong field", async () => {
    signIn();
    const { bodies } = serveAccount();
    const { user } = renderApp("/account/preferences");
    const section = await region("Server console");
    const size = await within(section).findByLabelText("Font size in pixels");
    const scrollback = within(section).getByLabelText("Lines kept for scrolling back");
    await user.clear(size);
    await user.type(size, "9");
    await user.clear(scrollback);
    await user.type(scrollback, "lots");
    await user.click(saveButton());
    expect(size).toHaveFocus();
    expect(size).toHaveAttribute("aria-invalid", "true");
    expect(size).toHaveAccessibleDescription(
      expect.stringContaining("Enter a whole number of pixels from 10 to 24."),
    );
    expect(scrollback).toHaveAccessibleDescription(
      expect.stringContaining("Enter a whole number of lines from 500 to 100,000."),
    );
    expect(bodies).toEqual([]);
  });

  it("sends only the changed preferences", async () => {
    signIn();
    const { bodies } = serveAccount();
    const { user } = renderApp("/account/preferences");
    const section = await region("Display");
    const console_ = await region("Server console");
    await user.click(await within(section).findByRole("radio", { name: "Bar at the top" }));
    expect(within(saveBar()).getByText("1 unsaved change")).toBeVisible();
    await user.selectOptions(within(console_).getByLabelText("Font"), "JetBrains Mono");
    const size = within(console_).getByLabelText("Font size in pixels");
    await user.clear(size);
    await user.type(size, "16");
    await user.selectOptions(
      within(section).getByLabelText("Units for memory and disk sizes"),
      "Binary (KiB, MiB, GiB)",
    );
    await user.click(saveButton());
    expect(await screen.findByText("Your preferences were saved.")).toBeInTheDocument();
    expect(bodies).toEqual([
      {
        preferences: {
          navigation: "top",
          console_font_family: "jetbrains_mono",
          console_font_size: 16,
          units: "binary",
        },
      },
    ]);
  });

  it("sends null to follow the panel's units again", async () => {
    signIn();
    const { bodies } = serveAccount({
      preferences: { ...makeAccount().preferences, units: "decimal" },
    });
    const { user } = renderApp("/account/preferences");
    const section = await region("Display");
    await user.selectOptions(
      await within(section).findByLabelText("Units for memory and disk sizes"),
      "As set for this panel",
    );
    await user.click(saveButton());
    await screen.findByText("Your preferences were saved.");
    expect(bodies).toEqual([{ preferences: { units: null } }]);
  });

  it("puts a refused value on its field", async () => {
    signIn();
    serveAccount({}, () =>
      problem("validation_failed", {
        errors: [{ pointer: "/preferences/graph_period_minutes", code: "validation_failed" }],
      }),
    );
    const { user } = renderApp("/account/preferences");
    const section = await region("Display");
    const period = await within(section).findByLabelText(
      "Period of the resource graphs in minutes",
    );
    await user.clear(period);
    await user.type(period, "30");
    await user.click(saveButton());
    await waitFor(() => expect(period).toHaveFocus());
    expect(period).toHaveAccessibleDescription(
      expect.stringContaining("Enter a whole number of minutes from 1 to 60."),
    );
  });
});

describe("display preferences in German (F4, F6)", () => {
  it("formats the limits for the locale and accepts its group separator", async () => {
    signIn();
    const { bodies } = serveAccount({ language: "de" });
    const { user } = renderApp("/account/preferences", { locale: "de" });
    const section = await region("Serverkonsole");
    const scrollback = await within(section).findByLabelText("Zeilen zum Zurückscrollen");
    expect(scrollback).toHaveAccessibleDescription(expect.stringContaining("Von 500 bis 100.000."));
    await user.clear(scrollback);
    await user.type(scrollback, "10.000");
    await user.click(saveButton());
    await screen.findByText("Ihre Einstellungen wurden gespeichert.");
    expect(bodies).toEqual([{ preferences: { console_scrollback: 10_000 } }]);
  });

  it("shows a visible field error in the new language after a language switch", async () => {
    signIn();
    serveAccount();
    const { user } = renderApp("/account/preferences");
    const console_ = await region("Server console");
    const size = await within(console_).findByLabelText("Font size in pixels");
    await user.clear(size);
    await user.type(size, "99");
    await user.click(saveButton());
    expect(size).toHaveAccessibleDescription(
      expect.stringContaining("Enter a whole number of pixels from 10 to 24."),
    );
    // The UI language changes meanwhile (the user menu, another tab): the
    // texts are made at render time, so the error follows.
    await act(() => activateLocale("de"));
    expect(
      within(await region("Serverkonsole")).getByLabelText("Schriftgröße in Pixeln"),
    ).toHaveAccessibleDescription(
      expect.stringContaining("Geben Sie eine ganze Zahl an Pixeln von 10 bis 24 ein."),
    );
  });
});

describe("security notices (D77)", () => {
  it("turns the notices off and says that critical ones still arrive", async () => {
    signIn();
    const { bodies } = serveAccount();
    const { user } = renderApp("/account/preferences");
    const section = await region("Security notices");
    const toggle = await within(section).findByRole("switch", {
      name: "Email me when my sign-in changes",
    });
    expect(toggle).toBeChecked();
    expect(toggle).toHaveAccessibleDescription(
      expect.stringContaining("Notices about a suspicious passkey or a used recovery code"),
    );
    await user.click(toggle);
    await user.click(saveButton());
    expect(
      await screen.findByText(
        "Your preferences were saved. Security notices are off; critical notices are still sent.",
      ),
    ).toBeInTheDocument();
    expect(bodies).toEqual([{ security_notices: false }]);
  });
});

describe("German copy (D81)", () => {
  it("addresses the user formally", async () => {
    signIn();
    serveAccount({ language: "de" });
    renderApp("/account/preferences", { locale: "de" });
    const section = await region("Sicherheitshinweise");
    expect(
      await within(section).findByLabelText(
        "Mich per E-Mail benachrichtigen, wenn sich meine Anmeldung ändert",
      ),
    ).toBeChecked();
    // The tab names the page like its heading, not like the admin "Einstellungen" (F8).
    expect(
      within(screen.getByRole("navigation", { name: "Kontobereiche" })).getByRole("link", {
        name: "Kontoeinstellungen",
      }),
    ).toHaveAttribute("aria-current", "page");
    const text = document.body.textContent ?? "";
    expect(text).not.toMatch(/\b(du|dich|dir|dein|deine)\b/i);
    expect(text).toMatch(/\bSie\b|\bIhre?\b/);
  });
});
