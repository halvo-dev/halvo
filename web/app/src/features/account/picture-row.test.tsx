// The own profile picture on `/account` (SPEC-0009 AC-34, D102, D104): upload,
// replace and remove, what each switch of the panel leaves, and every refusal.
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ICON_MAX_BYTES } from "@/features/icons/icon-api";
import type { Account } from "@/lib/api";
import { makeAccount } from "@/mocks/fixtures";
import { json, onDelete, onGet, onPut, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server } from "@/test/msw";

const UPLOADED = "/api/client/avatars/avt_01jd0000000000000000000001?v=0a1b2c3d";
const SERVICE = "/api/client/avatars/avt_01jd0000000000000000000001?v=99999999";

/** The panel's account; `calls` are the requests that change the picture. */
function serve(start: Partial<Account>, service: string | null = null) {
  let account = makeAccount(start);
  const calls: string[] = [];
  signIn();
  server.use(
    onGet("/api/client/account", () => json(account)),
    onPut("/api/client/account/avatar", async ({ request }) => {
      const type = request.headers.get("Content-Type");
      calls.push(`PUT ${type} ${(await request.arrayBuffer()).byteLength}`);
      account = { ...account, avatar_url: UPLOADED, has_uploaded_avatar: true };
      return json({ avatar_url: UPLOADED });
    }),
    onDelete("/api/client/account/avatar", () => {
      calls.push("DELETE");
      account = { ...account, avatar_url: service, has_uploaded_avatar: false };
      return new Response(null, { status: 204 });
    }),
  );
  return { calls, change: (next: Partial<Account>) => (account = { ...account, ...next }) };
}

const ON = { avatar_url: null, avatar_upload_enabled: true, has_uploaded_avatar: false } as const;
const profile = (name = "Profile") => screen.findByRole("region", { name });
const shown = () => document.querySelector("[data-own-picture] img")?.getAttribute("src");

/** The file as the browser hands it over; the picker itself is the browser's. */
function pick(type = "image/png", size = 12) {
  const input = document.querySelector<HTMLInputElement>("[data-own-picture] input[type=file]");
  if (input === null) throw new Error("no file input");
  const file = new File([new Uint8Array(size)], "me.png", { type });
  fireEvent.change(input, { target: { files: [file] } });
}

// Task: TASK-0601 AC-01
describe("own profile picture", () => {
  it("uploads the raw file and shows the panel's copy at every place at once", async () => {
    const { calls } = serve(ON);
    renderApp("/account");
    const region = await profile();
    const upload = await within(region).findByRole("button", { name: "Upload a picture" });
    expect(upload).toHaveAccessibleDescription(
      /^PNG, JPEG, WebP or GIF, at most 1 MiB and 4 megapixels\./,
    );
    expect(within(region).queryByRole("button", { name: "Remove the picture" })).toBeNull();
    pick();
    expect(await within(region).findByText("Your picture was uploaded.")).toHaveAttribute(
      "role",
      "status",
    );
    expect(calls).toEqual(["PUT application/octet-stream 12"]);
    expect(shown()).toBe(UPLOADED);
    for (const place of ["[data-account-identity]", "[data-account-block]"]) {
      expect(document.querySelector(`${place} [data-slot=avatar] img`)).toHaveAttribute(
        "src",
        UPLOADED,
      );
    }
    // The app never turns the picked file into an address of its own.
    expect(document.documentElement.outerHTML).not.toMatch(/blob:|data:image/);
    pick();
    expect(await within(region).findByText("Your picture was replaced.")).toBeVisible();
  });

  it.each([
    ["image/svg+xml", 12, "Choose a PNG, JPEG, WebP or GIF file."],
    ["image/png", ICON_MAX_BYTES + 1, "The file is larger than 1 MiB."],
  ])("refuses %s with %d bytes without a request", async (type, size, message) => {
    const { calls } = serve(ON);
    renderApp("/account");
    const region = await profile();
    const upload = await within(region).findByRole("button", { name: "Upload a picture" });
    pick(type, size);
    expect(await within(region).findByRole("alert")).toHaveTextContent(message);
    expect(upload).toHaveAccessibleDescription(expect.stringContaining(message));
    expect(calls).toEqual([]);
  });

  it.each([
    [() => problem("avatar_invalid"), /^The panel did not accept this picture\. Each side/],
    [
      () => problem("rate_limited", { retryAfterSeconds: 60 }),
      /^Too many requests\. Try again in 60 seconds\.$/,
    ],
    [() => Response.error(), /^The picture could not be uploaded\. Check your connection/],
  ])(
    "says why the panel did not take the file and takes the next one (%#)",
    async (answer, text) => {
      serve(ON);
      let refuse = true;
      const later = json({ avatar_url: UPLOADED });
      server.use(
        onPut("/api/client/account/avatar", () => {
          const first = refuse;
          refuse = false;
          return first ? answer() : later;
        }),
      );
      renderApp("/account");
      const region = await profile();
      const upload = await within(region).findByRole("button", { name: "Upload a picture" });
      pick();
      expect(await within(region).findByRole("alert")).toHaveTextContent(text);
      expect(upload).toHaveAttribute("aria-busy", "false");
      pick();
      expect(await within(region).findByText("Your picture was uploaded.")).toBeVisible();
      expect(within(region).queryByRole("alert")).toBeNull();
    },
  );

  it("says that uploads were turned off meanwhile and stops offering them", async () => {
    const { change } = serve(ON);
    server.use(onPut("/api/client/account/avatar", () => problem("integration_disabled")));
    renderApp("/account");
    const region = await profile();
    await within(region).findByRole("button", { name: "Upload a picture" });
    change({ avatar_upload_enabled: false });
    pick();
    expect(await within(region).findByRole("alert")).toHaveTextContent(
      "An admin has turned off uploads of pictures, so nothing was saved.",
    );
    await waitFor(() =>
      expect(within(region).queryByRole("button", { name: "Upload a picture" })).toBeNull(),
    );
    expect(within(region).getByRole("alert")).toBeVisible();
  });

  it.each([
    ["the initials", null, undefined],
    ["the picture of a service", SERVICE, SERVICE],
  ])("removes it after a question and then shows %s", async (_name, service, expected) => {
    const { calls } = serve({ ...ON, avatar_url: UPLOADED, has_uploaded_avatar: true }, service);
    const { user } = renderApp("/account");
    const region = await profile();
    await user.click(await within(region).findByRole("button", { name: "Remove the picture" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Remove your picture?" });
    expect(calls).toEqual([]);
    await user.click(within(dialog).getByRole("button", { name: "Remove the picture" }));
    expect(await within(region).findByText("Your picture was removed.")).toBeVisible();
    expect(calls).toEqual(["DELETE"]);
    await waitFor(() => expect(shown()).toBe(expected));
    // The button that had the focus is gone.
    await waitFor(() =>
      expect(within(region).getByRole("button", { name: "Upload a picture" })).toHaveFocus(),
    );
  });

  it("keeps the question open with the reason when the removal fails", async () => {
    serve({ ...ON, avatar_url: UPLOADED, has_uploaded_avatar: true });
    server.use(onDelete("/api/client/account/avatar", () => Response.error()));
    const { user } = renderApp("/account");
    await user.click(await screen.findByRole("button", { name: "Remove the picture" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Remove the picture" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent(
      "The picture could not be removed. Try again.",
    );
    expect(shown()).toBe(UPLOADED);
  });

  it("with uploads off only a stored picture can be removed", async () => {
    const { calls } = serve({
      avatar_url: SERVICE,
      avatar_upload_enabled: false,
      has_uploaded_avatar: true,
    });
    const { user } = renderApp("/account");
    const region = await profile();
    const remove = await within(region).findByRole("button", { name: "Remove the picture" });
    expect(remove).toHaveAccessibleDescription(/^Uploads of pictures are turned off/);
    expect(within(region).queryByRole("button", { name: /Upload|Replace/ })).toBeNull();
    // The picture shown elsewhere is not the one this removes.
    expect(shown()).toBeUndefined();
    await user.click(remove);
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Remove the picture" }));
    expect(await within(region).findByText("Your picture was removed.")).toBeVisible();
    expect(calls).toEqual(["DELETE"]);
    await waitFor(() => expect(screen.getByRole("heading", { name: "Profile" })).toHaveFocus());
  });

  it.each([
    ["a panel without pictures", {}],
    ["uploads off", { avatar_url: SERVICE, avatar_upload_enabled: false }],
  ])("offers nothing with %s", async (_name, fields) => {
    serve(fields);
    renderApp("/account");
    const region = await profile();
    await within(region).findByLabelText("Username");
    expect(document.querySelector("[data-own-picture]")).toBeNull();
  });

  it("offers it to an account another system manages", async () => {
    serve({ ...ON, is_managed_externally: true });
    renderApp("/account");
    expect(await screen.findByRole("button", { name: "Upload a picture" })).toBeVisible();
    expect(screen.queryByLabelText("Username")).toBeNull();
  });

  it("speaks formal German", async () => {
    serve({ ...ON, language: "de" });
    renderApp("/account");
    const upload = await screen.findByRole("button", { name: "Bild hochladen" });
    expect(upload.closest("[data-own-picture]")?.textContent).not.toMatch(
      /\b(du|dein|deine|dich|dir)\b/i,
    );
  });
});
