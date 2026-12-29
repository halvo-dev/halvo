// TASK-0758 AC-01: every button that used to be natively disabled while it
// waited is pressed with the keyboard, waits, fails and is pressed again. A
// browser takes the focus away from a disabled button and jsdom does not, so
// "not disabled" stands for "keeps the focus" here; the browser test is in
// e2e/setup-wizard.mock.spec.ts. The source check for new buttons is
// components/ui/pending-buttons.test.ts.
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it } from "vitest";
import { NodeTrustHint } from "@/components/node-trust-hint";
import type { SetupStep } from "@/lib/api";
import {
  makeAdminServer,
  makeEggRecord,
  makeEggSummary,
  makeImportPreview,
  makeNode,
  makeResourceNode,
  makeResourceServer,
} from "@/mocks/fixtures";
import { json, onGet, onPatch, onPost, onPut, problem } from "@/mocks/http";
import { clientServerFor } from "@/mocks/merged-server-page";
import { createMockPanel } from "@/mocks/panel";
import { makeOrphan } from "@/mocks/schedule-db-fixtures";
import {
  makeAnonymousSetupState,
  makeEggIndexSource,
  makeIndexEgg,
  makeSetupState,
} from "@/mocks/update-fixtures";
import { renderApp, signIn } from "@/test/app";
import { makeAuthState, serveAuthState } from "@/test/auth";
import { serveEggs } from "@/test/eggs";
import { server as network } from "@/test/msw";
import { renderWithProviders } from "@/test/render";

type User = ReturnType<typeof renderApp>["user"];

const SERVER = "srv_01jd0000000000000000000001";

/** Counts the requests of the button; each waits for `answer()` and is then refused. */
function refusing() {
  const waiting: (() => void)[] = [];
  let sent = 0;
  return {
    resolver: async () => {
      sent += 1;
      await new Promise<void>((resolve) => waiting.push(resolve));
      return problem("internal");
    },
    sent: () => sent,
    answer: () => waiting.shift()?.(),
  };
}

type Requests = ReturnType<typeof refusing>;

function setup(step: SetupStep) {
  return (requests: Requests) => {
    serveAuthState(makeAuthState());
    signIn();
    network.use(
      onGet("/api/setup/state", () => json(makeSetupState(step))),
      onPut("/api/setup/steps/{step}", requests.resolver),
    );
    return renderApp("/setup").user;
  };
}

interface Case {
  /** Serves the page, renders it and returns its user. */
  open: (requests: Requests) => User;
  /** What the form needs before the button sends anything. */
  fill?: (user: User) => Promise<void>;
  button: string | RegExp;
}

const CASES: Record<string, Case> = {
  "setup: the code": {
    open: (requests) => {
      network.use(
        onGet("/api/setup/state", () => json(makeAnonymousSetupState())),
        onPost("/api/setup/session", requests.resolver),
      );
      return renderApp("/setup").user;
    },
    fill: async (user) => user.type(await screen.findByLabelText("Setup code"), "ABCD-EFGH-2345"),
    button: "Start the setup",
  },
  "setup: the language": { open: setup("language"), button: "Continue" },
  "setup: the instance": { open: setup("instance"), button: "Continue" },
  "setup: the admin account": {
    open: setup("admin"),
    fill: async (user) => {
      await user.type(await screen.findByLabelText("Username"), "admin");
      await user.type(screen.getByLabelText("Email address"), "admin@example.com");
      await user.type(screen.getByLabelText("New password"), "correct horse battery staple");
      await user.type(
        screen.getByLabelText("Repeat the new password"),
        "correct horse battery staple",
      );
    },
    button: "Create the admin account",
  },
  "setup: a step done in the admin area": {
    open: setup("mail"),
    button: "The mail server is set up",
  },
  "setup: skip a step": { open: setup("mail"), button: "Skip for now" },
  "setup: confirm a command": {
    open: setup("recovery"),
    fill: async (user) =>
      user.click(await screen.findByLabelText(/I have written down the recovery words/)),
    button: "Confirm and continue",
  },
  "setup: the connected node": {
    open: (requests) => {
      network.use(
        onGet("/api/application/nodes", () => json({ data: [makeNode()], next_cursor: null })),
        onGet("/api/application/settings", () => json({ data: [] })),
      );
      return setup("node")(requests);
    },
    // Until then the step cannot be completed, and the button is off.
    fill: async () => {
      await screen.findByText(/A node is connected/);
    },
    button: "Continue",
  },
  "setup: a new command for the node": {
    open: (requests) => {
      const node = makeNode({ name: "main", status: "pending_enrollment", enrolled_at: null });
      network.use(
        onGet("/api/application/nodes", () => json({ data: [node], next_cursor: null })),
        onGet("/api/application/settings", () => json({ data: [] })),
        onPost("/api/application/nodes/{node_id}/enrollment-token", requests.resolver),
      );
      return setup("node")(refusing());
    },
    button: "Show the command for main",
  },
  "sign in": {
    open: (requests) => {
      serveAuthState({ state: "none" });
      network.use(
        onGet("/api/client/auth/session", () => problem("unauthorized")),
        onPost("/api/client/auth/login", requests.resolver),
      );
      return renderApp("/login").user;
    },
    fill: async (user) => {
      await user.type(await screen.findByLabelText("Username or email address"), "admin");
      await user.type(screen.getByLabelText("Password"), "correct horse battery staple");
    },
    button: "Sign in",
  },
  "cancel the second step": {
    open: (requests) => {
      serveAuthState(
        makeAuthState({
          state: "mfa_pending",
          factors: ["totp"],
          pending_expires_at: "2026-11-25T10:10:00Z",
        }),
      );
      network.use(onPost("/api/client/auth/logout", requests.resolver));
      return renderApp("/login/mfa").user;
    },
    button: "Cancel and sign in with another account",
  },
  "clean up an orphaned database": {
    open: (requests) => {
      signIn();
      network.use(
        onGet("/api/application/databases/orphaned", () =>
          json({ data: [makeOrphan()], next_cursor: null }),
        ),
        onPost("/api/application/databases/orphaned/{database_id}/cleanup", requests.resolver),
      );
      return renderApp("/admin/database-hosts/orphaned").user;
    },
    button: /^Retry cleanup: /,
  },
  "import a suggested egg": {
    open: (requests) => {
      signIn();
      network.use(
        onGet("/api/application/eggs", () => json({ data: [makeEggSummary()], next_cursor: null })),
        onGet("/api/application/egg-index/sources", () => json({ data: [makeEggIndexSource()] })),
        onGet("/api/application/egg-index/eggs", () =>
          json({ data: [makeIndexEgg({ name: "Forge" })], next_cursor: null }),
        ),
        onPost("/api/application/egg-index/eggs/{index_egg_id}/import", requests.resolver),
      );
      return renderApp("/admin/eggs").user;
    },
    button: "Import Forge",
  },
  "import an egg of the index": {
    open: (requests) => {
      signIn();
      network.use(
        onGet("/api/application/egg-index/sources", () => json({ data: [makeEggIndexSource()] })),
        onGet("/api/application/egg-index/eggs", () =>
          json({ data: [makeIndexEgg({ name: "Forge" })], next_cursor: null }),
        ),
        onPost("/api/application/egg-index/eggs/{index_egg_id}/import", requests.resolver),
      );
      return renderApp("/admin/egg-index").user;
    },
    button: "Import Forge",
  },
  "save an imported egg": {
    open: (requests) => {
      const preview = makeImportPreview();
      signIn();
      serveEggs([]);
      network.use(
        onGet("/api/application/egg-imports/{import_id}", () => json(preview)),
        onPost("/api/application/egg-imports/{import_id}/confirm", requests.resolver),
      );
      return renderApp(`/admin/eggs/import?preview=${preview.id}`).user;
    },
    button: "Save egg",
  },
  "apply new resources": {
    open: (requests) => {
      const admin = makeAdminServer({ server: makeResourceServer() });
      signIn();
      network.use(
        onGet("/api/application/servers/{server_id}", () => json(admin)),
        clientServerFor(() => admin),
        onGet("/api/application/nodes/{node_id}", () => json(makeResourceNode())),
        onPatch("/api/application/servers/{server_id}/resources", requests.resolver),
      );
      return renderApp(`/servers/${SERVER}/startup`).user;
    },
    fill: async (user) => {
      await user.click(await screen.findByRole("button", { name: "Edit resources" }));
      const ram = await screen.findByLabelText("RAM (container, MiB)");
      await user.clear(ram);
      await user.type(ram, "12288");
    },
    button: "Apply",
  },
  "download the install log": {
    open: (requests) => {
      window.history.replaceState(null, "", "/?mock=parity");
      network.use(...createMockPanel().handlers);
      network.use(onPost("/api/client/servers/{server_id}/install-log-token", requests.resolver));
      return renderApp(`/admin/servers/${SERVER}`).user;
    },
    button: "Download the full log",
  },
  "refresh the ports of a node": {
    open: (requests) => {
      signIn();
      serveEggs([makeEggRecord()]);
      let first = true;
      network.use(
        onGet("/api/application/nodes/{node_id}", () => json(makeNode())),
        onGet("/api/application/nodes", () => json({ data: [makeNode()], next_cursor: null })),
        onGet("/api/application/servers", () => json({ data: [], next_cursor: null })),
        onGet("/api/application/nodes/{node_id}/allocations", async () => {
          if (!first) return requests.resolver();
          first = false;
          return problem("internal");
        }),
      );
      return renderApp("/admin/servers/new").user;
    },
    fill: async (user) => {
      await screen.findByRole("option", { name: /^node-1/ });
      await user.selectOptions(screen.getByLabelText("Node"), "node-1");
      await screen.findByText("Host ports could not be loaded. Try refreshing the ports.");
    },
    button: "Refresh ports",
  },
  "try an untrusted node again": {
    open: (requests) => {
      renderWithProviders(<RetriedHint requests={requests} />);
      return userEvent.setup();
    },
    button: "Try again",
  },
};

/** The hint of a file or console view whose retry is one of the test's requests. */
function RetriedHint({ requests }: { requests: Requests }) {
  const [retrying, setRetrying] = useState(false);
  return (
    <NodeTrustHint
      origin="https://node-1.example.com:8443"
      retrying={retrying}
      onRetry={() => {
        setRetrying(true);
        void requests.resolver().then(() => setRetrying(false));
      }}
    />
  );
}

afterEach(() => window.history.replaceState(null, "", "/"));

/** Busy for a screen reader, off for the next press, and still a stop of the keyboard. */
function expectWaiting(button: HTMLElement) {
  expect(button).toHaveAttribute("aria-busy", "true");
  expect(button).toHaveAttribute("aria-disabled", "true");
  expect(button).toBeEnabled();
  expect(button).toHaveFocus();
}

describe("a button that waits for its answer keeps the focus", () => {
  // Task: TASK-0758 AC-01
  it.each(Object.entries(CASES))("%s", async (_, { open, fill, button: name }) => {
    const requests = refusing();
    const user = open(requests);
    await fill?.(user);
    const button = await screen.findByRole("button", { name });
    button.focus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(requests.sent()).toBe(1));
    expectWaiting(button);
    await user.keyboard("{Enter}");

    requests.answer();
    await waitFor(() => expect(button).toHaveAttribute("aria-disabled", "false"));
    expect(button).toHaveAttribute("aria-busy", "false");
    expect(button).toHaveFocus();
    expect(requests.sent()).toBe(1);

    await user.keyboard("{Enter}");
    await waitFor(() => expect(requests.sent()).toBe(2));
    expectWaiting(button);
    requests.answer();
    await waitFor(() => expect(button).toHaveAttribute("aria-disabled", "false"));
  });

  // Task: TASK-0758 AC-01
  it("signing out again: the message stays with its button and is new after each failure", async () => {
    const requests = refusing();
    signIn();
    network.use(
      onGet("/api/client/servers", () => json({ data: [], next_cursor: null })),
      onPost("/api/client/auth/logout", requests.resolver),
    );
    const { user } = renderApp("/servers");
    await user.click(await screen.findByRole("button", { name: /^User menu/ }));
    await user.click(await screen.findByRole("menuitem", { name: "Sign out" }));
    await waitFor(() => expect(requests.sent()).toBe(1));
    requests.answer();
    const alert = await screen.findByRole("alert");
    const first = within(alert).getByText(/You are still signed in/);
    const button = within(alert).getByRole("button", { name: "Try signing out again" });

    button.focus();
    await user.keyboard("{Enter}{Enter}");
    await waitFor(() => expect(requests.sent()).toBe(2));
    expect(button).toBeInTheDocument();
    expectWaiting(button);
    requests.answer();
    await waitFor(() => expect(button).toHaveAttribute("aria-disabled", "false"));
    expect(button).toHaveFocus();
    // A screen reader says a text again only when it was added again.
    expect(first).not.toBeInTheDocument();
    expect(within(alert).getByText(/You are still signed in/)).toBeVisible();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(requests.sent()).toBe(3));
    requests.answer();
    await waitFor(() => expect(button).toHaveAttribute("aria-disabled", "false"));
  });

  // Task: TASK-0758 AC-01
  it("importing the eggs of the setup: the button stays until the results take the focus", async () => {
    const requests = refusing();
    serveAuthState(makeAuthState());
    signIn();
    let previews = 0;
    let listed = () => {};
    const list = new Promise<void>((resolve) => {
      listed = resolve;
    });
    network.use(
      onGet("/api/setup/state", () => json(makeSetupState("eggs"))),
      onGet("/api/application/egg-index/sources", () => json({ data: [] })),
      onGet("/api/application/egg-index/eggs", () => json({ data: [], next_cursor: null })),
      onGet("/api/application/eggs", async () => {
        await list;
        return json({ data: [], next_cursor: null });
      }),
      onPost("/api/application/egg-imports", () => {
        previews += 1;
        const id = `eim_01jd000000000000000000000${previews}`;
        return json(makeImportPreview({ id, error_count: previews === 1 ? 0 : 1 }), 201);
      }),
      onPost("/api/application/egg-imports/{import_id}/confirm", requests.resolver),
    );
    const { user } = renderApp("/setup");
    // The list of the eggs is still on its way: the preview needs it.
    const preview = await screen.findByRole("button", { name: "Preview the selected eggs" });
    preview.focus();
    expectWaiting(preview);
    await user.keyboard("{Enter}");
    listed();
    await waitFor(() => expect(preview).toHaveAttribute("aria-disabled", "false"));
    expect(previews).toBe(0);
    await user.keyboard("{Enter}");

    const button = await screen.findByRole("button", { name: "Import 1 egg" });
    button.focus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(requests.sent()).toBe(1));
    expect(button).toHaveAccessibleName("Importing…");
    expectWaiting(button);
    await user.keyboard("{Enter}");
    requests.answer();
    await waitFor(() =>
      expect(screen.getByRole("heading", { name: "Eggs included with Halvo" })).toHaveFocus(),
    );
    expect(requests.sent()).toBe(1);
  });
});
