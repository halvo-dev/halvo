// MOCK BUILDS ONLY: imported from main.tsx behind `import.meta.env.MODE === "mock"`.
import { setupWorker } from "msw/browser";
import { trustedScriptURL } from "@/lib/trusted-types";
import { createMockPanel } from "@/mocks/panel";

/**
 * The preview enforces Trusted Types like the panel (vite.config.ts
 * PREVIEW_CSP), where `navigator.serviceWorker.register` is a script URL sink.
 * MSW turns its `serviceWorker.url` option into a string, so the URL goes
 * through the app's "halvo" policy here instead (same origin only).
 */
function registerThroughPolicy(): void {
  const container = navigator.serviceWorker as ServiceWorkerContainer | undefined;
  if (container === undefined) return;
  const register = container.register.bind(container);
  container.register = (url, options) => register(trustedScriptURL(url), options);
}

export async function startMockPanel(): Promise<void> {
  registerThroughPolicy();
  const worker = setupWorker(...createMockPanel().handlers);
  await worker.start({ onUnhandledFrame: "bypass", quiet: true });
}
