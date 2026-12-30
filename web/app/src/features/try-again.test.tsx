// TASK-0760 AC-01: "Try again" on real pages, by keyboard: the message stays
// and keeps the focus while the next try runs and when it fails, and after a
// success the focus is on what replaced it. One page per shape of the message
// (a page, a panel, a field, a sheet, a dialog, loads outside the query
// client). The rules themselves are in components/retry-button.test.tsx.
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { HttpResponse } from "msw";
import { describe, expect, it, vi } from "vitest";
import { SudoProvider, useSudo } from "@/features/auth/sudo";
import { daemonProblem, onDaemonGet } from "@/mocks/daemon-http";
import {
  makeAdminServer,
  makeAdminServerListItem,
  makeEggRecord,
  makeFilesToken,
  makeNode,
} from "@/mocks/fixtures";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { makeAnonymousSetupState } from "@/mocks/update-fixtures";
import { renderApp, signIn } from "@/test/app";
import { makeAuthState, makeMfaStatus, serveAuthState } from "@/test/auth";
import { serveEggs } from "@/test/eggs";
import { FILES_URL, SERVER_ID, serveFiles } from "@/test/files";
import { server as network } from "@/test/msw";
import { renderWithProviders } from "@/test/render";

// jsdom has no layout for CodeMirror; the page is the same with the text field
// (as in files/editor-page.test.tsx).
vi.mock("@/features/files/code-editor", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/features/files/code-editor")>()),
  supportsShadowEditor: () => false,
}));

type User = ReturnType<typeof renderApp>["user"];

/** The read of a page: its first try fails at once, a later one waits for `answer`. */
function gate() {
  const waiting: ((fine: boolean) => void)[] = [];
  let tries = 0;
  return {
    tries: () => tries,
    read: async (
      ok: () => Response,
      failure: () => Response = () => problem("internal"),
    ): Promise<never> => {
      tries += 1;
      const fine = tries > 1 && (await new Promise<boolean>((resolve) => waiting.push(resolve)));
      // Each caller's handler types its own answer; the gate only picks one.
      return (fine ? ok() : failure()) as never;
    },
    answer: (fine: boolean) => waiting.shift()?.(fine),
  };
}

type Gate = ReturnType<typeof gate>;

const NODES = () => json({ data: [makeNode()], next_cursor: null });

function Sudo() {
  const sudo = useSudo();
  return (
    <button type="button" onClick={() => void sudo.ensure()}>
      Open
    </button>
  );
}

/** The step around a group of choices: content without a heading of its own. */
const region = (group: HTMLElement) => group.parentElement as HTMLElement;

interface Case {
  /** Serves the page, renders it and returns its user. */
  open: (read: Gate["read"]) => User | Promise<User>;
  /** Where the focus is after the success. */
  lands: () => HTMLElement;
}

const CASES: Record<string, Case> = {
  "a page: the nodes": {
    open: (read) => {
      signIn();
      network.use(
        onGet("/api/application/nodes", () => read(NODES)),
        onGet("/api/application/activity", () => json({ data: [], next_cursor: null })),
      );
      return renderApp("/admin/nodes").user;
    },
    lands: () => screen.getByRole("heading", { name: "node-1" }),
  },
  "a page before the sign-in: the setup": {
    open: (read) => {
      network.use(onGet("/api/setup/state", () => read(() => json(makeAnonymousSetupState()))));
      return renderApp("/setup").user;
    },
    lands: () => screen.getByRole("heading", { name: "Enter the setup code" }),
  },
  "a sign-in step": {
    open: (read) => {
      network.use(
        onGet("/api/client/auth/state", () =>
          read(() =>
            json(
              makeAuthState({
                state: "mfa_pending",
                factors: ["totp"],
                pending_expires_at: "2026-11-25T10:10:00Z",
              }),
            ),
          ),
        ),
      );
      return renderApp("/login/mfa").user;
    },
    lands: () => region(screen.getByRole("group", { name: "How do you want to confirm?" })),
  },
  "a field: the node of a new server": {
    open: (read) => {
      signIn();
      serveEggs([makeEggRecord()]);
      network.use(
        onGet("/api/application/nodes", () => read(NODES)),
        onGet("/api/application/servers", () => json({ data: [], next_cursor: null })),
      );
      return renderApp("/admin/servers/new").user;
    },
    lands: () => screen.getByLabelText("Node"),
  },
  "a sheet: edit a server": {
    open: async (read) => {
      signIn();
      serveEggs([makeEggRecord()]);
      network.use(
        onGet("/api/application/nodes", NODES),
        onGet("/api/application/servers", () =>
          json({ data: [makeAdminServerListItem()], next_cursor: null }),
        ),
        onGet("/api/application/servers/{server_id}", () => read(() => json(makeAdminServer()))),
      );
      const { user } = renderApp("/admin/servers");
      await user.click(await screen.findByRole("button", { name: /^Actions for / }));
      await user.click(await screen.findByRole("menuitem", { name: "Edit" }));
      return user;
    },
    lands: () => screen.getByRole("heading", { name: "Edit Lobby" }),
  },
  "a dialog: confirm it is you": {
    open: async (read) => {
      serveAuthState(makeAuthState());
      network.use(
        onGet("/api/client/account/mfa", () => read(() => json(makeMfaStatus()))),
        onGet("/api/client/account/identities", () => json({ data: [] })),
      );
      renderWithProviders(
        <SudoProvider>
          <Sudo />
        </SudoProvider>,
      );
      const user = userEvent.setup();
      await user.click(screen.getByRole("button", { name: "Open" }));
      return user;
    },
    lands: () => region(screen.getByRole("group", { name: "Confirm with" })),
  },
  "a field without the shared message: the target of a transfer": {
    open: async (read) => {
      signIn();
      network.use(
        onGet("/api/application/servers/{server_id}", () => json(makeAdminServer())),
        onGet("/api/application/servers/{server_id}/transfer", () => problem("not_found")),
        clientServerFor(makeAdminServer()),
        onGet("/api/application/eggs", () => json({ data: [], next_cursor: null })),
        onGet("/api/application/eggs/{egg_id}", () => problem("not_found")),
        onGet("/api/application/nodes", () => read(NODES)),
      );
      const { user } = renderApp(`/servers/${SERVER_ID}/settings`);
      await user.click(await screen.findByRole("button", { name: "Move to another node" }));
      return user;
    },
    lands: () => screen.getByRole("combobox", { name: "Target node" }),
  },
  "the files: the token of the page": {
    open: (read) => {
      signIn();
      serveFiles();
      network.use(
        onPost("/api/client/servers/{server_id}/files-token", async ({ request }) => {
          const { access } = await request.json();
          if (access === "write") return problem("forbidden");
          return read(() =>
            json(makeFilesToken({ expires_at: new Date(Date.now() + 600_000).toISOString() })),
          );
        }),
      );
      return renderApp(FILES_URL).user;
    },
    lands: () => screen.getByRole("heading", { name: "Files" }),
  },
  "the editor: the file": {
    open: (read) => {
      signIn();
      serveFiles();
      network.use(
        onDaemonGet("/api/servers/{server_id}/fs/content", () =>
          read(
            () =>
              new HttpResponse("motd=Hello", {
                headers: { "Content-Type": "application/octet-stream", ETag: '"v1"' },
              }),
            () => daemonProblem("internal"),
          ),
        ),
      );
      return renderApp(`${FILES_URL}/edit?path=server.properties`).user;
    },
    lands: () => screen.getByLabelText("Content of server.properties"),
  },
};

describe("Try again keeps the focus on the page", () => {
  // Task: TASK-0760 AC-01
  it.each(Object.entries(CASES))("%s", async (_name, { open, lands }) => {
    const { read, tries, answer } = gate();
    const user = await open(read);
    const button = await screen.findByRole("button", { name: "Try again" });
    button.focus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(tries()).toBe(2));
    expect(button).toHaveTextContent("Trying again…");
    expect(button).toHaveAttribute("aria-disabled", "true");
    await user.keyboard("{Enter}");
    expect(button).toHaveFocus();

    answer(false);
    await waitFor(() => expect(button).toHaveTextContent("Try again"));
    expect(button).toHaveFocus();
    expect(tries()).toBe(2);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(tries()).toBe(3));

    answer(true);
    await waitFor(() => expect(button).not.toBeInTheDocument());
    await waitFor(() => expect(lands()).toHaveFocus());
  });
});
