// TASK-0634: Chromium fails a navigation with net::ERR_NETWORK_CHANGED when
// the host's interfaces change while it loads. Docker does that whenever a
// test server gets its veth or network, so it says nothing about the panel.

import type { Page } from "@playwright/test";

const NETWORK_CHANGED = /\bnet::ERR_NETWORK_CHANGED\b/;

/** `page.goto`, repeated once when exactly this error ended it. */
export async function gotoThroughNetworkChange(
  page: Pick<Page, "goto">,
  url: string,
): Promise<void> {
  try {
    await page.goto(url);
  } catch (error) {
    if (!(error instanceof Error) || !NETWORK_CHANGED.test(error.message)) {
      throw error;
    }
    await page.goto(url);
  }
}
