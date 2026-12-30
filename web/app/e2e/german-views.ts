// TASK-0608 AC-03: the views with the longest German texts and the labels that
// "Berechtigungen" and other full words made longer, each with a text that has
// to be there. density.mock.spec.ts measures their layout.
import type { Locator, Page } from "@playwright/test";
import { clickMenuItem, MOCK_PASSWORD } from "./helpers";

const LOBBY = "/servers/srv_01jd0000000000000000000001";
const SURVIVAL = "/servers/srv_01jd0000000000000000000002";
const NODE = "/admin/nodes/node_01jd0000000000000000000001";
const ROLE = "/admin/roles/rol_01jd0000000000000000000001";
const SETTINGS = "/admin/settings?mock=servers&integrations=on";

export interface GermanView {
  name: string;
  /** Part of the text that this view is here for. */
  text: string;
  open: (page: Page) => Promise<void>;
}

function button(scope: Page | Locator, name: string | RegExp): Locator {
  return scope.getByRole("button", { name, exact: true }).first();
}

/** Opens every closed disclosure in it, also the ones inside another one. */
async function openAll(scope: Locator): Promise<void> {
  const closed = scope.locator("details:not([open]) > summary");
  await scope.locator("details").first().waitFor();
  for (let left = await closed.count(); left > 0; left -= 1) await closed.first().click();
}

function at(path: string) {
  return async (page: Page) => {
    await page.goto(path);
  };
}

/** Answers this request of the page itself: `undefined` leaves it without an answer. */
async function answer(page: Page, method: string, path: string, code?: string): Promise<void> {
  await page.evaluate(
    ({ method, path, code }) => {
      const real = window.fetch;
      window.fetch = async (input, init) => {
        const request = input instanceof Request ? input : new Request(input, init);
        if (request.method !== method || !new URL(request.url).pathname.endsWith(path)) {
          return real(input, init);
        }
        if (code === undefined) return new Promise<Response>(() => {});
        return new Response(
          JSON.stringify({ type: `urn:halvo:problem:${code}`, title: code, status: 422, code }),
          { status: 422, headers: { "content-type": "application/problem+json" } },
        );
      };
    },
    { method, path, code },
  );
}

export const longestTexts: GermanView[] = [
  {
    name: "reCAPTCHA in the sign-in settings",
    text: "lädt ein Skript von Google, und Google erhält",
    open: async (page) => {
      await page.goto(`${SETTINGS}#sign-in`);
      await page.getByLabel("Captcha", { exact: true }).selectOption("recaptcha");
    },
  },
  {
    name: "an address that downloads must not use",
    text: "Diese Adresse ist nicht erlaubt.",
    open: async (page) => {
      await page.goto(`${NODE}?tab=settings&mock=servers`);
      await button(page.locator("[data-node-pulls]"), "Adresse hinzufügen").click();
      await page.keyboard.insertText("8.8.8.8");
      await page.keyboard.press("Tab");
      await page.keyboard.insertText("443");
      await page.keyboard.press("Enter");
    },
  },
  {
    name: "the hint of the addresses for downloads",
    text: "Adressen, Bereiche oder DNS-Namen, jeweils mit ihren Ports",
    open: at(`${NODE}?tab=settings&mock=servers`),
  },
  {
    name: "a mount that the panel refuses",
    text: "Die Mount-Pfade sind ungültig",
    open: async (page) => {
      await page.goto("/admin/mounts/mnt_01jd0000000000000000000001?mock=transfers");
      const save = button(page, "Mount speichern");
      await save.waitFor();
      await answer(page, "PATCH", "/mounts/mnt_01jd0000000000000000000001", "mount_invalid");
      await page.getByRole("checkbox", { name: "node-1" }).check();
      await save.click();
    },
  },
  {
    name: "setup without a domain",
    text: "Ohne Domain startet Halvo",
    open: async (page) => {
      await page.goto("/setup?mock=setup");
      await openAll(page.locator("[data-warning=self-signed]"));
    },
  },
  {
    name: "the update of several eggs",
    text: "Halvo ruft die Quelle jedes Eggs ab",
    open: async (page) => {
      await page.goto("/admin/eggs?mock=eggs-many&mock-eggs=updates");
      await button(page, "Alle mit Update auswählen").click();
      await button(page, "5 Eggs aktualisieren").click();
    },
  },
  {
    name: "Google's check that did not load",
    text: "Die Sicherheitsprüfung von Google konnte nicht",
    open: at("/login?mock=captcha-recaptcha"),
  },
  {
    name: "Cloudflare's check that did not load",
    text: "Die Sicherheitsprüfung von Cloudflare konnte nicht",
    open: at("/login?mock=captcha-turnstile"),
  },
  {
    name: "what the paste service gets",
    text: "Der Text, den ein Admin hochlädt",
    open: at(`${SETTINGS}#integrations`),
  },
  {
    name: "what telemetry sends",
    text: "Versionen, Anzahlen und Funktionen dieser Instanz",
    open: at(`${SETTINGS}#integrations`),
  },
  {
    name: "the help of the charts",
    text: "Die Balken zeigen die Messwerte dieser Seite",
    open: async (page) => {
      await page.goto(`${LOBBY}?mock=servers`);
      await page.locator("summary", { hasText: "Verlauf" }).first().click();
    },
  },
  {
    name: "unused Docker images",
    text: "Alle anderen Images, zum Beispiel",
    open: async (page) => {
      await page.goto(`${NODE}?mock=servers`);
      await button(page, "Ungenutzte Images entfernen").click();
    },
  },
  {
    name: "node diagnostics",
    text: "Das Panel sendet das Paket nicht von sich aus",
    open: at(`${NODE}?mock=servers`),
  },
  {
    name: "the profile picture",
    text: "Angezeigt wird ein Kreis aus der Mitte",
    open: at("/account?mock=avatars"),
  },
  {
    name: "decommissioning a node",
    text: "Backups auf einem Backup-Gateway gehen nicht verloren",
    open: async (page) => {
      await page.goto(`${NODE}?tab=settings&mock=node-outage`);
      await button(page, "Knoten stilllegen …").click();
      await page.locator("[role=dialog] input[type=password]").fill(MOCK_PASSWORD);
      await page.keyboard.press("Enter");
    },
  },
  {
    name: "an egg with a parent",
    text: "Dieses Egg übernimmt seine Konfiguration",
    open: async (page) => {
      await page.goto("/admin/eggs/import?mock=servers");
      await page.locator("input[type=file]").setInputFiles({
        name: "egg-child.json",
        mimeType: "application/json",
        buffer: Buffer.from('{"name":"child"}'),
      });
      await button(page, "Vorschau anzeigen").click();
    },
  },
  {
    name: "what a sign-in provider gets",
    text: "Nichts, bis ein Benutzer auf die Schaltfläche klickt",
    open: at("/admin/identity-providers/new?mock=servers&integrations=on"),
  },
  {
    name: "an egg in shell mode",
    text: "Normalerweise startet Halvo das Programm selbst",
    open: async (page) => {
      await page.goto("/admin/eggs/import?mock=servers");
      await page.getByLabel("Inhalt einfügen").check();
      await page.getByLabel("Egg-Inhalt").fill('{"startup":"shell"}');
      await button(page, "Vorschau anzeigen").click();
      await openAll(page.locator("[data-shell-mode=preview]"));
    },
  },
];

export const longerLabels: GermanView[] = [
  {
    name: "subusers",
    text: "Dateien (nur lesen)",
    open: at(`${LOBBY}/subusers?mock=servers`),
  },
  {
    name: "inviting a subuser",
    text: "Berechtigungen im Einzelnen",
    open: async (page) => {
      await page.goto(`${LOBBY}/subusers?mock=servers`);
      await button(page, "Unterbenutzer einladen").click();
      await button(page.getByRole("dialog"), "Moderation").click();
    },
  },
  {
    name: "the permissions of a subuser",
    text: "Berechtigungen speichern",
    open: async (page) => {
      await page.goto(`${LOBBY}/subusers?mock=servers`);
      await page.locator("tbody button[aria-haspopup=menu]").first().click();
      await clickMenuItem(page, "Berechtigungen bearbeiten");
      await openAll(page.getByRole("dialog"));
    },
  },
  {
    name: "removing a subuser",
    text: "Die Person verliert sofort den Zugriff",
    open: async (page) => {
      await page.goto(`${LOBBY}/subusers?mock=servers`);
      await page.locator("tbody button[aria-haspopup=menu]").first().click();
      await clickMenuItem(page, "Entfernen");
    },
  },
  {
    name: "the own access of a subuser",
    text: "Alle Ihre Berechtigungen im Einzelnen",
    open: async (page) => {
      await page.goto(`${LOBBY}/subusers?mock=subuser`);
      await page.locator("summary", { hasText: "Alle Ihre Berechtigungen" }).click();
    },
  },
  {
    name: "roles",
    text: "Berechtigungen",
    open: at("/admin/roles?mock=servers"),
  },
  {
    name: "a role",
    text: "Berechtigungen",
    open: async (page) => {
      await page.goto(`${ROLE}?mock=servers`);
      await openAll(page.locator("main"));
    },
  },
  {
    name: "account API keys",
    text: "Alle Serverberechtigungen",
    open: at("/account/api-keys?mock=servers"),
  },
  {
    name: "a new API key",
    text: "Neuer API-Schlüssel",
    open: async (page) => {
      await page.goto("/account/api-keys?mock=servers");
      await button(page, "Neuer API-Schlüssel").click();
      await page.locator("main form").waitFor();
    },
  },
  {
    name: "the keys of a user",
    text: "zuletzt verwendet:",
    open: async (page) => {
      await page.goto("/admin/users/usr_01jd0000000000000000000002?mock=servers");
      await page.getByText("API-Schlüssel anzeigen").click();
      await page.getByText("SSH-Schlüssel anzeigen").click();
    },
  },
  {
    name: "a crash",
    text: "Im Protokoll anzeigen",
    open: async (page) => {
      await page.goto(`${LOBBY}?mock=servers`);
      const command = page.getByRole("textbox", { name: "Konsolenbefehl" });
      await command.fill("crash");
      await command.press("Enter");
    },
  },
  {
    name: "a server that ran out of memory",
    text: "Kein Arbeitsspeicher mehr",
    open: at(`${SURVIVAL}?mock=servers`),
  },
  {
    name: "a restore with its two steps",
    text: "Backup wiederherstellen",
    open: async (page) => {
      await page.goto(`${LOBBY}/backups?mock=servers`);
      await button(page, / wiederherstellen$/).click();
      await button(page.getByRole("dialog"), "Sichern und Dateien zusammenführen").click();
    },
  },
  {
    name: "backup targets",
    text: "Gateway-Datenträger",
    open: at("/admin/backups/targets?mock=servers"),
  },
  {
    name: "the export of an egg",
    text: "Wird heruntergeladen …",
    open: async (page) => {
      await page.goto("/admin/eggs/egg_01jd0000000000000000000002?mock=servers");
      await button(page, /Exportieren/).click();
      const sheet = page.getByRole("dialog");
      const download = button(sheet, "Datei herunterladen");
      await download.waitFor();
      await answer(page, "GET", "/export");
      await download.click();
    },
  },
];
