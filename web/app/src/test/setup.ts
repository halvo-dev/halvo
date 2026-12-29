import "@testing-library/jest-dom/vitest";
import { cleanup, configure } from "@testing-library/react";
import { afterAll, afterEach, beforeAll, beforeEach, vi } from "vitest";
import {
  setAdminForbiddenHandler,
  setMaintenanceHandler,
  setMfaRequiredHandler,
  setServerForbiddenHandler,
  setUnauthorizedHandler,
} from "@/lib/api";
import { activateSignedInTexts, LOCALES, type Locale, loadCatalog } from "@/lib/i18n";
import { clearMaintenance } from "@/lib/maintenance";
import { FakeFitAddon, FakeTerminal } from "@/test/fake-terminal";
import { FakeWebSocket } from "@/test/fake-websocket";
import { server } from "@/test/msw";

vi.mock("@xterm/xterm", () => ({ Terminal: FakeTerminal }));
vi.mock("@xterm/addon-fit", () => ({ FitAddon: FakeFitAddon }));

// The app loads catalogs on demand (TASK-0187); tests load them all up front,
// so activateLocale switches in the same tick as before (no await needed).
await activateSignedInTexts();
await Promise.all(Object.keys(LOCALES).map((locale) => loadCatalog(locale as Locale)));

// Route loads and code-split chunks can take several seconds on a busy machine (for
// example while the Playwright suite builds and runs in parallel). This is only the
// upper bound of a wait; passing waits return as soon as their condition holds.
configure({ asyncUtilTimeout: 10_000 });

// jsdom does not implement scrolling; the router calls it on navigation.
window.scrollTo = () => {};

beforeAll(() => {
  // A request without a handler is a test bug, not a silent pass.
  server.listen({ onUnhandledFrame: "error" });
});

beforeEach(() => {
  FakeTerminal.instances = [];
  FakeWebSocket.instances = [];
  vi.stubGlobal("WebSocket", FakeWebSocket);
});

afterEach(() => {
  cleanup();
  server.resetHandlers();
  setUnauthorizedHandler(undefined);
  setServerForbiddenHandler(undefined);
  setAdminForbiddenHandler(undefined);
  setMfaRequiredHandler(undefined);
  setMaintenanceHandler(undefined);
  clearMaintenance();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  window.sessionStorage.clear();
  window.localStorage.clear();
});

afterAll(() => {
  server.close();
});
