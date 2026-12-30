// TASK-0314 (density rule 11, docs/design/patterns.md "Guards"): one product,
// one way. These checks read the source and the German catalog and fail when
// a new place builds a pattern by hand that has a shared component, or uses a
// word the glossary replaced. A deviation that is justified goes into the
// allowlist of its rule with the reason, and into patterns.md.
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { activityLabels } from "@halvo/api-client/activity";
import { describe, expect, it } from "vitest";

const SRC = join(import.meta.dirname, "..");

function sourceFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return sourceFiles(path);
    return /\.tsx?$/.test(entry.name) && !/\.test\.tsx?$/.test(entry.name) ? [path] : [];
  });
}

const FILES = sourceFiles(SRC).map((path) => ({
  path: relative(SRC, path),
  text: readFileSync(path, "utf8"),
}));

interface Rule {
  name: string;
  /** What a file must not contain (outside the allowlist). */
  pattern: RegExp;
  /** Only files under these prefixes are checked; default: all of `src`. */
  scope?: string[];
  /** Path → why this file may do it (also listed in patterns.md). */
  allow: Record<string, string>;
  fix: string;
}

const RULES: Rule[] = [
  {
    name: "confirmations use ConfirmDialog or SudoConfirmDialog",
    pattern: /from "@\/components\/ui\/alert-dialog"/,
    allow: {
      "components/confirm-dialog.tsx": "the shared confirmation",
      "features/account/account-ui.tsx": "SudoConfirmDialog: the confirmation with the sudo retry",
      "features/files/file-dialogs.tsx": "upload conflict: a choice between Skip and Replace",
      "features/files/editor-page.tsx": "save conflict: overwrite, reload or download",
      "components/upload-tray/leave-guard.tsx":
        "leaving a server with running uploads: keep uploading, cancel them or stay",
      "features/account/delete-account-section.tsx":
        "account deletion: a form with password or passkey inside the confirmation",
    },
    fix: "Use ConfirmDialog (components/confirm-dialog.tsx) or SudoConfirmDialog (account-ui).",
  },
  {
    name: "dialogs hold short forms only; longer flows are side sheets or pages",
    pattern: /from "@\/components\/ui\/dialog"/,
    scope: ["features/"],
    allow: {
      "features/databases/database-list.tsx": "create a database: up to four fields (rule 7 md)",
      "features/nodes/node-enroll-dialog.tsx": "enrollment command: one command and its expiry",
      "features/nodes/node-identity-dialog.tsx": "a node's name and address: two fields",
      "features/auth/sudo.tsx": "sudo: one password or passkey step",
      "features/activity/activity-event-list.tsx": "one entry's details on phones (inline above)",
      "features/egg-features/feature-dialogs.tsx": "egg feature prompts: one or two fields",
      "features/allocations/ports-table.tsx": "port alias: one field",
      "features/allocations/create-ports-dialog.tsx": "create ports: address and ports",
      "features/files/file-remainder.tsx": "pull from URL: URL and file name",
      "features/files/file-dialogs.tsx": "name prompts and archive format: one field",
      "features/account/passkeys-section.tsx": "add or rename a passkey: one field",
      "features/account/factors-section.tsx": "authenticator setup: code and one field",
      "features/backups/admin-backups-dialogs.tsx": "rename/lock and restore target: short forms",
      "features/backups/move-repository.tsx": "move a repository: one node choice",
      "features/backups/server-backups-page.tsx": "create, edit, restore a backup: short forms",
    },
    fix: "Use a SideSheet for long or multi-step forms (rule 7); a short form may join the allowlist.",
  },
  {
    name: "copy to clipboard uses CopyButton",
    pattern: /navigator\.clipboard|useCopyFeedback\(/,
    allow: {
      "lib/copy.ts": "the copy hook",
      "components/ui/copy-button.tsx": "the shared copy button",
    },
    fix: "Use CopyButton (components/ui/copy-button.tsx).",
  },
  {
    name: "row menus use RowMenu",
    pattern: /<DropdownMenuTrigger\b/,
    scope: ["features/"],
    allow: {
      "features/servers/power-controls.tsx": "the power toolbar's overflow (Kill), not a row",
      "features/files/file-browser.tsx": "toolbar menu buttons (Upload, New), not a row",
      "features/servers/server-tabs.tsx":
        "the server tab row's More menu (navigation), not a row (TASK-0435)",
    },
    fix: "Use RowMenu (components/ui/row-menu.tsx).",
  },
  {
    name: "unsaved changes use useUnsavedChangesGuard",
    pattern: /\buseBlocker\(/,
    allow: {
      "lib/unsaved.ts": "the shared guard",
      "features/files/editor-page.tsx":
        "the code editor keeps dirty in a ref (no render per keystroke); same message",
    },
    fix: "Use useUnsavedChangesGuard (lib/unsaved.ts).",
  },
  {
    name: "pagination uses LoadMoreButton",
    pattern: /onClick=\{\(\) => (?:void )?[\w.]+\.fetchNextPage\(/,
    scope: ["features/"],
    allow: {},
    fix: "Use LoadMoreButton (components/ui/load-more.tsx).",
  },
  {
    name: "sticky save bars use SettingsSaveBar or SaveRow",
    pattern: /scrollPaddingBottom/,
    allow: {
      "components/layout/settings-layout.tsx": "SettingsSaveBar and SaveRow",
      "features/admin-servers/admin-server-sections.tsx": "keeps the room once for all sections",
    },
    fix: "Use SettingsSaveBar or SaveRow (components/layout/settings-layout.tsx).",
  },
  {
    name: "discarding unsaved changes is asked by the shared guards",
    pattern: /window\.confirm\(/,
    allow: {
      "lib/unsaved.ts": "the page guard",
      "components/ui/side-sheet.tsx": "the side-sheet guard (dirty, useSheetDirty)",
      "features/files/editor-page.tsx": "the code editor's own useBlocker (see above)",
    },
    fix: "Use useUnsavedChangesGuard for pages and SideSheet's dirty detection for sheets.",
  },
  {
    name: "text search uses SearchField",
    pattern: /type="search"/,
    allow: {
      "components/ui/search-field.tsx": "the shared text search",
      "features/admin-servers/owner-picker.tsx":
        "a combobox that suggests users, not a list search",
      "features/console/console-panel.tsx":
        "find in the rendered console output, live, Enter steps through matches; not a list search",
      "features/webhooks/event-picker.tsx": "narrows a checklist inside a form, not a list search",
    },
    fix: "Use SearchField (components/ui/search-field.tsx): Enter or Search applies the text.",
  },
  {
    name: "list filters live in the URL, not in component state",
    // A file with a filter toolbar must not keep a filter in useState.
    pattern:
      /^(?=[\s\S]*(?:<search\b|FilterChip))[\s\S]*const \[(?:filter|filters|query|segment|level|tags?|tagFilter|search|text|errorsOnly|chosen)\b, set/,
    scope: ["features/"],
    allow: {},
    fix: "Put the filter into the route's search params (validateSearch, replace: true).",
  },
  {
    // TASK-0320: one tab row style, rendered through PageHeader's `tabs`, so
    // the row stays at one height on every page of the group.
    name: "route tab rows use SectionTabs",
    pattern: /<nav\b[^>]*aria-label=\{t`[^`]* sections`\}/,
    allow: {
      "features/servers/server-tabs.tsx":
        "the server frame's tabs: the frame is the one header of every server tab",
    },
    fix: "Use SectionTabs (components/layout/section-tabs.tsx) as PageHeader's `tabs`.",
  },
  {
    // TASK-0760: it keeps the focus while the next try runs.
    name: "Try again is the shared button",
    pattern: /<Trans>Try again<\/Trans>|t`Try again`/,
    allow: { "components/retry-button.tsx": "the shared button" },
    fix: "Use LoadError, or RetryButton (components/retry-button.tsx) in a message of its own shape.",
  },
  {
    name: "load errors use LoadError",
    pattern: /<RetryButton\b/,
    allow: {
      "components/load-error.tsx": "the shared load error",
      "features/auth/mfa-page.tsx": "the sign-in card's AuthOutcome before the app shell exists",
      "features/transfers/transfer-dialog.tsx": "a field's option source; the failure is its hint",
      "components/node-trust-hint.tsx": "retries a trust check inside a Callout (rule 10)",
      "components/layout/error-page.tsx": "the route error page",
    },
    fix: "Use LoadError (components/load-error.tsx), compact inside rails and fields.",
  },
];

function offenders(rule: Rule): string[] {
  return FILES.filter(
    (file) =>
      (rule.scope === undefined || rule.scope.some((prefix) => file.path.startsWith(prefix))) &&
      rule.allow[file.path] === undefined &&
      rule.pattern.test(file.text),
  ).map((file) => file.path);
}

describe("one way per pattern (TASK-0314)", () => {
  it("finds the files it is meant to find", () => {
    expect(FILES.length).toBeGreaterThan(300);
    for (const rule of RULES) {
      // Every allowlisted file still does it; a stale entry must go.
      for (const path of Object.keys(rule.allow)) {
        const file = FILES.find((candidate) => candidate.path === path);
        expect(file, `${rule.name}: ${path} no longer exists`).toBeDefined();
        expect(rule.pattern.test(file?.text ?? ""), `${rule.name}: ${path} is stale`).toBe(true);
      }
    }
  });

  for (const rule of RULES) {
    it(rule.name, () => {
      expect(offenders(rule), rule.fix).toEqual([]);
    });
  }

  it("destructive buttons open a confirmation", () => {
    // A destructive Button (not an Alert or Callout) only in a file that
    // confirms: it opens ConfirmDialog/SudoConfirmDialog or a dialog state.
    const button = /<Button\b(?:[^>{]|\{(?:[^{}]|\{[^{}]*\})*\})*?variant="destructive"/gs;
    // (A destructive button inside an allowlisted AlertDialog is its confirm button.)
    const confirms =
      /ConfirmDialog|SudoDialog|DeleteDialog|AlertDialogContent|setDialog\(|setRemoving\(|setConfirm/;
    const found = FILES.filter(
      (file) => file.path.startsWith("features/") && button.test(file.text),
    )
      .filter((file) => !confirms.test(file.text))
      .map((file) => file.path);
    expect(found, "Wrap the destructive action in ConfirmDialog.").toEqual([]);
  });
});

/** msgid → msgstr of a PO file (single-line entries; that is how lingui writes them). */
function catalog(locale: string): Map<string, string> {
  const po = readFileSync(join(SRC, "locales", locale, "messages.po"), "utf8");
  const entries = new Map<string, string>();
  for (const match of po.matchAll(/^msgid "((?:[^"\\]|\\.)*)"\nmsgstr "((?:[^"\\]|\\.)*)"$/gm)) {
    entries.set(match[1] ?? "", match[2] ?? "");
  }
  return entries;
}

/** Code that a person copies keeps its straight quotes (as the PO file escapes them). */
const QUOTED_CODE = /\\"userland-proxy\\": false/g;

describe('one glossary (TASK-0314, patterns.md "Words")', () => {
  const de = catalog("de");
  const en = catalog("en");

  it("reads the catalogs", () => {
    expect(de.size).toBeGreaterThan(4000);
    expect(de.get("Delete")).toBe("Löschen");
  });

  it("uses one English label per action", () => {
    const retired: [RegExp, string][] = [
      [/^Clear filters$|^Reset the filters?$/, "Reset filters"],
      [/^Loading more\b/, "Loading… (LoadMoreButton)"],
      [/^Show (more|older) (?!deliveries$)/, "Load more … (Show more only reveals loaded rows)"],
    ];
    const found = [...en.keys()].flatMap((id) =>
      retired.filter(([pattern]) => pattern.test(id)).map(([, use]) => `${id} → ${use}`),
    );
    expect(found).toEqual([]);
  });

  it("quotes with curly quotes in English", () => {
    const found = [...en.keys()].filter((id) => id.replace(QUOTED_CODE, "").includes('\\"'));
    expect(found, "Write “Try again”, not straight quotes.").toEqual([]);
  });

  it("quotes „like this“ in German", () => {
    const found = [...de].flatMap(([id, text]) => {
      const count = (mark: string) => text.split(mark).length - 1;
      const straight = text.replace(QUOTED_CODE, "").includes('\\"');
      return straight || text.includes("”") || count("„") !== count("“") ? [id] : [];
    });
    expect(found).toEqual([]);
  });

  it("has one German word per term (TASK-0608)", () => {
    const retired: [RegExp, string][] = [
      [/\bNutzer/, "Benutzer"],
      [
        /(Administrator|Benutzer|Besitzer|Besucher)in(nen)?\b|\p{L}[*:]in(nen)?\b/u,
        "one form for people",
      ],
      [/\bSicherung(en)?\b/, "Backup"],
      [/\bAllocations?\b/, "Port"],
      [/\bLogs?\b/, "Protokoll"],
      [/[Ff]estplatte/, "Speicher (space, limit) or Datenträger (device)"],
      [/\bMaschinen?\b/, "Rechner"],
      [/[Kk]ennw[oö]rt/, "Passwort"],
      [/[Dd]eaktivier|[Aa]bschalt/, "ausschalten"],
      [/[Ss]elbst signiert/, "selbstsigniert"],
    ];
    const found = [...de].flatMap(([id, text]) => [
      ...retired.filter(([word]) => word.test(text)).map(([, use]) => `${id} → ${use}`),
      // "Recht" is the word for "right".
      ...(/\bpermissions?\b/i.test(id) &&
      !/\brights?\b/i.test(id) &&
      /(\bR|\p{Ll}r)echten?\b/u.test(text) &&
      !/[Bb]erechtigung/.test(text)
        ? [`${id} → Berechtigung`]
        : []),
      // "Speicherlimit" is the disk limit.
      ...(/\bmemory limits?\b/i.test(id) && !/Arbeitsspeicher/.test(text)
        ? [`${id} → Arbeitsspeicherlimit`]
        : []),
    ]);
    expect(found).toEqual([]);
  });

  it("names the events of the activity filters in the same words (TASK-0608)", () => {
    const retired =
      /Sicherung|Mitbenutzer|[Zz]uweisung|\bNodes?\b|Energie|Icon|Secret|rotier|Administrator/;
    const found = Object.values(activityLabels).filter(({ de }) => retired.test(de));
    expect(found, "Correct description_de in contracts/activity.yaml.").toEqual([]);
  });

  it("uses the German words of the glossary", () => {
    const problems: string[] = [];
    for (const [id, text] of de) {
      if (text === "") continue;
      if (/\bNodes?\b|\bNode-/.test(text)) problems.push(`${id}: "Knoten", not "Node"`);
      if (/[\p{L}\p{N})]…/u.test(text) && !/_01jd…/.test(text)) {
        problems.push(`${id}: a space before "…" ("Wird geladen …")`);
      }
      if (/rotat/i.test(id) && /wechsel/i.test(text)) problems.push(`${id}: rotate is "erneuern"`);
      // Labels only ("Create backup", "Create a server from a backup"), not sentences.
      const create = /^Create (?:an? |the )?(?:new )?([a-z]+)(?: (?:from|of) [^.?]+)?$/.exec(id);
      if (create !== null && !/anlegen$|erstellen$/.test(text)) {
        problems.push(`${id}: create is "anlegen" (or "erstellen")`);
      }
      // "erstellen" only for things Halvo produces, not for configured objects.
      if (
        create !== null &&
        /erstellen$/.test(text) &&
        !/^(backup|key|token|passkey|codes)$/.test(create[1] ?? "")
      ) {
        problems.push(`${id}: configured objects are "angelegt"`);
      }
      if (/^Delete\b/.test(id) && !/löschen|Löschen/.test(text)) {
        problems.push(`${id}: delete is "löschen"`);
      }
      if (/^Remove\b/.test(id) && !/entfernen|Entfernen|entziehen/.test(text)) {
        problems.push(`${id}: remove is "entfernen"`);
      }
      if (/^Load more\b/.test(id) && !/^(Weitere .+ laden|Mehr laden)$/.test(text)) {
        problems.push(`${id}: "Weitere … laden"`);
      }
    }
    for (const [id, text] of [
      ["Cancel", "Abbrechen"],
      ["Save", "Speichern"],
      ["Try again", "Erneut versuchen"],
      ["Reset filters", "Filter zurücksetzen"],
      ["Discard", "Verwerfen"],
      ["Copied", "Kopiert"],
    ] as const) {
      if (de.get(id) !== text) problems.push(`${id}: "${text}"`);
    }
    expect(problems).toEqual([]);
  });
});
