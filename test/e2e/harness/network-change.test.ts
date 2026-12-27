// Unit tests of gotoThroughNetworkChange (node --test, no browser; TASK-0634 AC-01).

import assert from "node:assert/strict";
import { it } from "node:test";
import { gotoThroughNetworkChange } from "./network-change.ts";

/** A page whose navigations fail with `errors`, one after the other, and then work. */
function pageFailing(...errors: string[]) {
  const visited: string[] = [];
  return {
    visited,
    goto: async (url: string) => {
      visited.push(url);
      const message = errors.shift();
      if (message !== undefined) throw new Error(message);
      return null;
    },
  };
}

const changed = "page.goto: net::ERR_NETWORK_CHANGED at http://127.0.0.1:14677/login";

it("opens the page once when nothing fails", async () => {
  const page = pageFailing();
  await gotoThroughNetworkChange(page, "/login");
  assert.deepEqual(page.visited, ["/login"]);
});

it("repeats a navigation that a network change ended", async () => {
  const page = pageFailing(changed);
  await gotoThroughNetworkChange(page, "/login");
  assert.deepEqual(page.visited, ["/login", "/login"]);
});

it("does not repeat it a second time", async () => {
  const page = pageFailing(changed, changed);
  await assert.rejects(gotoThroughNetworkChange(page, "/login"), /ERR_NETWORK_CHANGED/);
  assert.equal(page.visited.length, 2);
});

it("passes every other error on at once", async () => {
  const refused = "page.goto: net::ERR_CONNECTION_REFUSED at http://127.0.0.1:14677/login";
  const page = pageFailing(refused);
  await assert.rejects(gotoThroughNetworkChange(page, "/login"), /ERR_CONNECTION_REFUSED/);
  assert.equal(page.visited.length, 1);
});
