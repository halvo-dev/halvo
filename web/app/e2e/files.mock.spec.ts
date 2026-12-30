// SPEC-0003 AC-41/AC-43 against the MSW-backed preview: the file manager flow,
// the download form, operations incl. `cleaning`, SFTP details and the account page.
import { expect, type Page, test } from "@playwright/test";
import { followLink, pressButton, recordCspViolations, unexpectedCspViolations } from "./helpers";

const SERVER = "/servers/srv_01jd0000000000000000000001";
const FILES = `${SERVER}/files`;

async function openFiles(page: Page, path = ".") {
  await page.goto(`${FILES}?path=${encodeURIComponent(path)}&mock=servers`);
  await expect(page.getByRole("table")).toBeVisible();
}

function row(page: Page, name: string) {
  return page.getByRole("row").filter({ has: page.getByText(name, { exact: true }) });
}

async function action(page: Page, entry: string, item: string) {
  await page.getByRole("button", { name: `Actions for ${entry}` }).click();
  await page.getByRole("menuitem", { name: item }).click({ scroll: "none" });
}

// AC: SPEC-0003 AC-41
test("browse, create, upload, rename, chmod and delete without CSP violations", async ({
  page,
}) => {
  const violations = await recordCspViolations(page);
  await page.goto(`${SERVER}?mock=servers`);
  await followLink(page, "Files");
  // TASK-0298 (P-02): the files tab uses the server header (the name as h1).
  await expect(page.getByRole("heading", { level: 1, name: "Lobby" })).toBeFocused();
  await expect(page.getByRole("link", { name: "plugins" })).toBeVisible();

  // Into a folder and back through the breadcrumbs.
  await followLink(page, "plugins");
  await expect(page.getByRole("link", { name: "config.yml" })).toBeVisible();
  await page
    .getByRole("navigation", { name: "Folder path" })
    .getByRole("link", { name: "Server files" })
    .click();

  // New folder.
  // TASK-0438: "New" is a menu (Folder / File).
  await pressButton(page, "New");
  await page.getByRole("menuitem", { name: "Folder" }).focus();
  await page.keyboard.press("Enter");
  await page.getByLabel("Folder name").fill("maps");
  await page.keyboard.press("Enter");
  await expect(page.getByText("Created the folder maps.")).toBeVisible();
  await expect(page.getByRole("link", { name: "maps" })).toBeVisible();

  // Upload two files; one exists already and is replaced.
  await page.locator("input[type=file]:not([webkitdirectory])").setInputFiles([
    { name: "notes.txt", mimeType: "text/plain", buffer: Buffer.from("hello") },
    { name: "eula.txt", mimeType: "text/plain", buffer: Buffer.from("eula=true\n") },
  ]);
  const conflict = page.getByRole("alertdialog");
  await expect(conflict).toContainText("eula.txt already exists");
  await conflict.getByRole("button", { name: "Replace" }).click();
  const uploads = page.getByRole("region", { name: "Uploads" });
  await expect(uploads.getByText("Uploaded")).toHaveCount(2);
  await expect(page.getByRole("link", { name: "notes.txt" })).toBeVisible();

  // Rename and change permissions.
  await action(page, "notes.txt", "Rename");
  await page.getByLabel("New name").fill("readme.txt");
  await page.getByRole("button", { name: "Rename" }).click();
  await expect(page.getByRole("link", { name: "readme.txt" })).toBeVisible();
  await action(page, "start.sh", "Change permissions");
  await page.getByLabel("Permissions (octal)").fill("700");
  await page.getByRole("button", { name: "Change permissions" }).click();
  await expect(page.getByText("The permissions of start.sh are now 0700.")).toBeVisible();

  // Delete: the first attempt on a huge folder ends partially (N1).
  await action(page, "huge-world", "Delete");
  await page.getByRole("alertdialog").getByRole("button", { name: "Delete" }).click();
  await expect(page.getByRole("alert")).toContainText("could not be removed completely in time");
  await action(page, "huge-world", "Delete");
  await page.getByRole("alertdialog").getByRole("button", { name: "Delete" }).click();
  await expect(page.getByText("Deleted 1 entry.")).toBeVisible();
  await expect(row(page, "huge-world")).toHaveCount(0);

  // Only the server page's xterm <style> elements (allowed, see helpers.ts); none from files.
  expect(unexpectedCspViolations(await violations())).toEqual([]);
});

// AC: SPEC-0003 AC-41
test("downloads by a form POST with the token only in the body, never in the URL (D8)", async ({
  page,
}) => {
  const posted: { url: string; body: string }[] = [];
  page.on("request", (request) => {
    if (request.url().endsWith("/fs/download")) {
      posted.push({ url: request.url(), body: request.postData() ?? "" });
    }
  });
  await openFiles(page);
  const download = page.waitForEvent("download");
  await action(page, "server.properties", "Download");
  expect((await download).suggestedFilename()).toBe("server.properties");
  expect(posted).toHaveLength(1);
  const form = new URLSearchParams(posted[0]?.body);
  expect([...form.keys()]).toEqual(["token", "path"]);
  expect(form.get("token")).toMatch(/^EXAMPLE\.mock-files-read\./);
  expect(form.get("path")).toBe("server.properties");
  expect(posted[0]?.url).not.toContain("EXAMPLE");
  expect(page.url()).not.toContain("EXAMPLE");
  // The form and its token are gone right after the submit.
  await expect(page.locator("form[action$='/download']")).toHaveCount(0);
  expect(await page.content()).not.toContain("EXAMPLE.mock-files");
});

// AC: SPEC-0003 AC-41
test("extract and compress show progress, cleaning and the result (§ 7.7)", async ({ page }) => {
  await openFiles(page);
  const operations = page.getByRole("region", { name: "File operations" });

  await action(page, "broken.zip", "Extract");
  await page.getByRole("button", { name: "Extract" }).click();
  await expect(operations.getByText("Extract: Cleaning up")).toBeVisible({ timeout: 10_000 });
  await expect(operations.getByText("Extract: Failed")).toBeVisible({ timeout: 10_000 });
  await expect(
    operations.getByText(
      "The archive is damaged, protected with a password, or of a type that this node does not support.",
    ),
  ).toBeVisible();
  await operations.getByRole("button", { name: "Dismiss" }).click();

  await action(page, "backup.zip", "Extract");
  await page.getByRole("button", { name: "Extract" }).click();
  await expect(operations.getByText("Extract: Done")).toBeVisible({ timeout: 10_000 });
  await expect(page.getByRole("link", { name: "backup", exact: true })).toBeVisible();

  await page.getByRole("checkbox", { name: "Select plugins" }).check();
  await page.getByRole("checkbox", { name: "Select ops.json" }).check();
  await page.getByRole("button", { name: "Compress" }).click();
  await page.getByLabel("Archive name").fill("configs");
  await page.getByLabel("Format").selectOption("zip");
  await page.getByRole("button", { name: "Compress" }).click();
  await expect(operations.getByText("Compress: Done")).toBeVisible({ timeout: 10_000 });
  await expect(page.getByRole("row").filter({ hasText: "configs.zip" })).toHaveCount(1);
});

// AC: SPEC-0003 AC-41
test("a file that cannot be edited offers a download instead", async ({ page }) => {
  await page.goto(`${FILES}/edit?path=huge.log&mock=servers`);
  await expect(page.getByText("This file cannot be edited in the browser")).toBeVisible();
  await expect(page.getByText("The file is larger than 4 MiB.")).toBeVisible();
  await page.goto(`${FILES}/edit?path=world/level.dat`);
  await expect(page.getByText("The file contains binary data.")).toBeVisible();
});

// AC: SPEC-0003 AC-41
test("SFTP details with an IPv6 node and copy buttons (§ 7.8, D37)", async ({ page }) => {
  // TASK-0439 (AC-03): the SFTP connection lives in Settings > About this server;
  // the menu of the server header links there.
  await page.goto("/servers/srv_01jd0000000000000000000002?mock=servers");
  await page
    .getByRole("region", { name: "State and controls" })
    .getByRole("button", { name: /^More / })
    .click();
  await page.getByRole("menuitem", { name: "Connection (SFTP)" }).click({ scroll: "none" });
  await expect(page).toHaveURL(/\/servers\/srv_01jd0000000000000000000002\/settings$/);
  const sftp = page
    .getByRole("region", { name: "About this server" })
    .getByRole("region", { name: "SFTP" });
  await expect(sftp.getByText("[2001:db8::10]:2022")).toBeVisible();
  await expect(sftp.getByText("admin.srv_01jd0000000000000000000002")).toBeVisible();
  await expect(sftp.getByRole("button", { name: "Copy the SFTP address" })).toBeVisible();
  await expect(sftp.getByRole("button", { name: "Copy username" })).toBeVisible();
  await expect(sftp.getByText(/^SHA256:/)).toBeVisible();
  await expect(sftp.getByRole("button", { name: "Copy host key fingerprint" })).toBeVisible();
  await page.goto("/servers/srv_01jd0000000000000000000003/settings");
  await expect(
    page
      .getByRole("region", { name: "About this server" })
      .getByRole("region", { name: "SFTP" })
      .getByText("SFTP is disabled on this server's node."),
  ).toBeVisible();
});

// AC: SPEC-0003 AC-41
test("account page: wrong current password, then a successful change (§ 7.9)", async ({ page }) => {
  const violations = await recordCspViolations(page);
  await page.goto("/servers?mock=servers");
  await page.getByRole("button", { name: "User menu" }).click();
  await page.getByRole("menuitem", { name: "Account and password" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Account" })).toBeVisible();
  const current = page.getByLabel("Current password");
  await current.fill("not the password at all");
  await page.getByLabel("New password", { exact: true }).fill("a much longer new passphrase");
  await page.getByLabel("Repeat the new password").fill("a much longer new passphrase");
  await page.getByRole("button", { name: "Change password" }).click();
  await expect(page.getByText("The current password is not correct.")).toBeVisible();
  await expect(current).toHaveAttribute("aria-invalid", "true");

  await current.fill("correct horse battery staple");
  await page.getByRole("button", { name: "Change password" }).click();
  await expect(page.getByText("Your password was changed")).toBeVisible();
  await expect(current).toHaveValue("");
  expect(await violations()).toEqual([]);
});
