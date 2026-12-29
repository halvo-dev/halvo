// Unit tests of the SPA locators in ui.ts (node --test, headless Chromium
// against static markup, no stack; TASK-0038).

import assert from "node:assert/strict";
import { after, before, describe, it } from "node:test";
import { type Browser, chromium, type Page } from "@playwright/test";
import { expect } from "@playwright/test";
import { choose, coreUi, expectNoAccessText, sftpLabels, sftpPanel } from "./ui.ts";

// The markup of Settings > "About this server" > "SFTP" (TASK-0439,
// web/app/src/features/settings/settings-page.tsx `AboutSftp` with the
// `CopyRow`s of features/console/server-overview-connect.tsx): every value
// sits in a dd next to its copy button and status line; the host key
// fingerprint is a dt/dd pair of its own list. A "Host" term must not match
// "Host key fingerprint".
const detail = (term: string, value: string, copy: boolean, status = "") => `
  <div>
    <dt>${term}</dt>
    <dd>
      <code>${value}</code>
      ${
        copy
          ? `<span><button aria-label="Copy ${term.toLowerCase()}"><svg aria-hidden="true"></svg>Copy</button>
             <span role="status">${status}</span></span>`
          : ""
      }
    </dd>
  </div>`;

const FP = `SHA256:${"e".repeat(43)}`;
const USER = `e2e-admin.srv_${"a".repeat(26)}`;
const PANEL = `
  <div role="region" aria-labelledby="about"><h2 id="about">About this server</h2>
    <section aria-labelledby="sftp"><h3 id="sftp">SFTP</h3>
      <dl>
        ${detail("SFTP address", "127.0.0.1:2022", true)}
        ${detail("Host", "127.0.0.1", true)}
        ${detail("Port", "2022", true)}
        ${detail("Username", USER, true, "Copied")}
      </dl>
      <dl>${detail("Host key fingerprint", FP, true)}</dl>
      <p>Compare the host key fingerprint when your SFTP client connects for the first time.</p>
    </section>
  </div>`;

let browser: Browser;
let page: Page;
before(async () => {
  browser = await chromium.launch();
  page = await browser.newPage();
  await page.setContent(PANEL);
});
after(async () => {
  await browser?.close();
});

describe("sftpPanel().detail", () => {
  it("reads only the value, not the copy button or its status line", async () => {
    const panel = sftpPanel(page);
    assert.equal(await panel.detail(sftpLabels.host), "127.0.0.1");
    assert.equal(await panel.detail(sftpLabels.port), "2022");
    assert.equal(await panel.detail(sftpLabels.username), USER);
    assert.equal(await panel.detail(sftpLabels.fingerprint), FP);
  });
});

// The server list rows (server-list.tsx): the meta line is "egg · node" plus,
// when the list mixes access kinds, the access in its own `data-row-access`
// element (TASK-0432, TASK-0484). A node or egg named like an access word
// must not count as the access.
const row = (id: string, meta: string) =>
  `<div data-server-row="${id}"><a href="#">${id}</a><span data-row-meta>${meta}</span></div>`;

describe("server list access text", () => {
  it("an owner-only row shows no access, by hook or by text", async () => {
    await page.setContent(row("srv_a", "Egg · Node"));
    await expectNoAccessText(page, "srv_a");
    for (const meta of [
      "Egg · Node · Owner",
      "Egg · Node · Subuser",
      'Egg · Node · <span data-row-access="owner">Owner</span>',
    ]) {
      await page.setContent(row("srv_a", meta));
      await assert.rejects(expectNoAccessText(page, "srv_a"), undefined, meta);
    }
  });

  it("the subuser access is the row's own hook, not a node named Subuser", async () => {
    const access = coreUi(page).rowAccess("srv_b", "subuser");
    await page.setContent(row("srv_b", "Egg · Subuser"));
    await expect(access).toHaveCount(0);
    // Another row's access does not count for this one.
    await page.setContent(
      row("srv_b", "Egg · Node") +
        row("srv_c", 'Egg · Node · <span data-row-access="subuser">Subuser</span>'),
    );
    await expect(access).toHaveCount(0);
    await page.setContent(row("srv_b", 'Egg · Node · <span data-row-access="subuser">Subuser</span>'));
    await expect(access).toHaveText("Subuser");
  });
});

// A select whose options come from the API is on the page, disabled and with
// its placeholder only, before the list has arrived (the node of a new server).
describe("choose() in a native select", () => {
  const select = (attributes: string, options: string) =>
    `<label>Node <select ${attributes}><option value="">Choose a node</option>${options}</select></label>`;

  it("waits for an option that arrives after the select", async () => {
    await page.setContent(select("disabled", ""));
    const field = page.getByLabel("Node");
    const chosen = choose(field, /e2e-node/);
    // The list arrives two frames later.
    await field.evaluate(
      (el) =>
        new Promise<void>((resolve) => {
          requestAnimationFrame(() =>
            requestAnimationFrame(() => {
              const node = el as HTMLSelectElement;
              node.add(new Option("e2e-node (online)", "nod_1"));
              node.disabled = false;
              resolve();
            }),
          );
        }),
    );
    await chosen;
    await expect(field).toHaveValue("nod_1");
  });

  it("names the option that never arrives", async () => {
    await page.setContent(select("", '<option value="nod_2">other</option>'));
    await assert.rejects(
      choose(page.getByLabel("Node"), /e2e-node/),
      /no option matching \/e2e-node\/ in the select/,
    );
  });
});
