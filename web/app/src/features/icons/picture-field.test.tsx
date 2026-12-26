import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { PICTURES_AT_ONCE } from "@/features/icons/egg-picture";
import type { Server } from "@/lib/api";
import {
  makeEggRecord,
  makeEggSummary,
  makePaperDefinition,
  makeServer,
  makeUser,
} from "@/mocks/fixtures";
import { json, onDelete, onGet, onPost, problem } from "@/mocks/http";
import { renderApp, signIn } from "@/test/app";
import { server as network } from "@/test/msw";

const SERVER_ID = "srv_01jd0000000000000000000001";
const PAGE = `/servers/${SERVER_ID}/settings`;
const AT = "2026-12-26T10:00:00Z";
const INFO = {
  content_type: "image/png",
  width: 512,
  height: 512,
  size_bytes: 4096,
  updated_at: AT,
} as const;

function serve(initial: Partial<Server>) {
  const state = { server: makeServer(initial) };
  network.use(onGet("/api/client/servers/{server_id}", () => json(state.server)));
  return state;
}

// Task: TASK-0571
describe("the picture on a server's settings page", () => {
  it("has the panel fetch an https address and shows the stored copy", async () => {
    signIn();
    const state = serve({});
    const asked: string[] = [];
    network.use(
      onPost("/api/client/servers/{server_id}/icon/fetch", async ({ request }) => {
        asked.push((await request.json()).url);
        state.server = { ...state.server, icon_updated_at: AT, effective_icon_updated_at: AT };
        return json(INFO);
      }),
    );
    const { user } = renderApp(PAGE);
    const section = await screen.findByRole("region", { name: "Picture" });
    expect(section.querySelector('[data-picture="none"]')).not.toBeNull();
    const address = within(section).getByRole("textbox", { name: "Picture from an address" });

    await user.type(address, "http://example.com/a.png");
    await user.click(within(section).getByRole("button", { name: "Fetch the picture" }));
    expect(within(section).getByRole("alert")).toHaveTextContent("starts with https://");
    expect(asked).toEqual([]);

    await user.clear(address);
    await user.type(address, "https://example.com/a.png");
    await user.click(within(section).getByRole("button", { name: "Fetch the picture" }));
    expect(await within(section).findByText("The picture was saved.")).toBeInTheDocument();
    expect(asked).toEqual(["https://example.com/a.png"]);
    await waitFor(() =>
      expect(section.querySelector('[data-picture="own"] img')).toHaveAttribute(
        "src",
        `/api/client/servers/${SERVER_ID}/icon?v=${encodeURIComponent(AT)}`,
      ),
    );
  });

  it("removes only an own picture, after a question", async () => {
    signIn();
    const state = serve({ icon_updated_at: AT, effective_icon_updated_at: AT });
    network.use(
      onDelete("/api/client/servers/{server_id}/icon", () => {
        state.server = { ...state.server, icon_updated_at: null };
        return new Response(null, { status: 204 });
      }),
    );
    const { user } = renderApp(PAGE);
    const section = await screen.findByRole("region", { name: "Picture" });
    await user.click(within(section).getByRole("button", { name: "Remove the picture" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Remove the picture?" });
    await user.click(within(dialog).getByRole("button", { name: "Remove the picture" }));
    expect(await within(section).findByText("The picture was removed.")).toBeInTheDocument();
    // The egg's picture stays and cannot be removed here.
    expect(section.querySelector('[data-picture="inherited"]')).not.toBeNull();
    expect(within(section).queryByRole("button", { name: "Remove the picture" })).toBeNull();
    await waitFor(() =>
      expect(within(section).getByRole("button", { name: "Upload a picture" })).toHaveFocus(),
    );
  });

  it("shows the panel's reason when a download is refused", async () => {
    signIn();
    serve({});
    network.use(
      onPost("/api/client/servers/{server_id}/icon/fetch", () => problem("icon_fetch_failed")),
    );
    const { user } = renderApp(PAGE);
    const section = await screen.findByRole("region", { name: "Picture" });
    await user.selectOptions(
      within(section).getByRole("combobox", { name: "Picture of a game" }),
      "Valheim",
    );
    await user.click(within(section).getByRole("button", { name: "Use this picture" }));
    expect(await within(section).findByRole("alert")).not.toBeEmptyDOMElement();
  });

  it("needs server.settings.change_icon", async () => {
    signIn(makeUser({ root_admin: false }));
    serve({
      access: "subuser",
      effective_permissions: ["server.details.read", "server.settings.rename"],
    });
    renderApp(PAGE);
    expect(await screen.findByRole("region", { name: "About this server" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Picture" })).toBeNull();
  });
});

describe("the pictures of eggs", () => {
  it("offers the picture of the egg's game on the egg page", async () => {
    signIn();
    const record = makeEggRecord({ definition: { ...makePaperDefinition(), name: "Valheim" } });
    const asked: string[] = [];
    network.use(
      onGet("/api/application/eggs/{egg_id}", () => json(record)),
      onPost("/api/application/eggs/{egg_id}/icon/fetch", async ({ request }) => {
        asked.push((await request.json()).url);
        record.icon_updated_at = AT;
        return json(INFO);
      }),
    );
    const { user } = renderApp(`/admin/eggs/${record.id}`);
    await user.click(await screen.findByRole("button", { name: "Picture" }));
    const sheet = await screen.findByRole("dialog", { name: "Picture of Valheim" });
    expect(within(sheet).getByRole("combobox", { name: "Picture of a game" })).toHaveValue(
      "valheim",
    );
    await user.click(within(sheet).getByRole("button", { name: "Use this picture" }));
    expect(await within(sheet).findByText("The picture of Valheim was saved.")).toBeInTheDocument();
    expect(asked).toHaveLength(1);
    expect(asked[0]).toContain("/892970/");
  });

  it("fetches the pictures of known games from the list, at most ten at once", async () => {
    signIn();
    const eggs = Array.from({ length: PICTURES_AT_ONCE + 1 }, (_, index) =>
      makeEggSummary({
        id: `egg_01jd00000000000000000001${String(index).padStart(2, "0")}`,
        name: `Valheim ${index}`,
        tags: [],
      }),
    );
    eggs.push(makeEggSummary({ id: "egg_01jd0000000000000000000200", name: "Node.js", tags: [] }));
    let calls = 0;
    network.use(
      onGet("/api/application/eggs", () => json({ data: eggs, next_cursor: null })),
      onPost("/api/application/eggs/{egg_id}/icon/fetch", ({ params }) => {
        calls += 1;
        if (calls === 2) return problem("icon_fetch_failed");
        const egg = eggs.find((candidate) => candidate.id === params.egg_id);
        if (egg !== undefined) egg.icon_updated_at = AT;
        return json(INFO);
      }),
    );
    const { user } = renderApp("/admin/eggs");
    expect(await screen.findByText("There are game pictures for 11 eggs")).toBeInTheDocument();
    // Nothing is downloaded without the click.
    expect(calls).toBe(0);
    await user.click(screen.getByRole("button", { name: "Use the pictures" }));
    expect(
      await screen.findByText(
        "9 pictures were saved. Not downloaded: Valheim 1. The rest can follow in ten minutes.",
      ),
    ).toBeInTheDocument();
    expect(calls).toBe(PICTURES_AT_ONCE);
    expect(await screen.findByText("There are game pictures for 2 eggs")).toBeInTheDocument();
    expect(document.querySelectorAll('[data-slot="egg-picture"]')).toHaveLength(9);
    // The rest is still on offer, so the button keeps the focus.
    expect(screen.getByRole("button", { name: "Use the pictures" })).toHaveFocus();
  });

  it("moves the focus to the result when the offer is gone", async () => {
    signIn();
    const egg = makeEggSummary({ name: "Valheim", tags: [] });
    network.use(
      onGet("/api/application/eggs", () => json({ data: [egg], next_cursor: null })),
      onPost("/api/application/eggs/{egg_id}/icon/fetch", () => {
        egg.icon_updated_at = AT;
        return json(INFO);
      }),
    );
    const { user } = renderApp("/admin/eggs");
    await user.click(await screen.findByRole("button", { name: "Use the pictures" }));
    const result = await screen.findByText("1 picture was saved.");
    await waitFor(() => expect(result).toHaveFocus());
    expect(screen.queryByRole("button", { name: "Use the pictures" })).toBeNull();
  });
});
