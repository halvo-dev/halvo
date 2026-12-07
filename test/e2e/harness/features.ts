// SPEC-0013 egg features and notifications (TASK-0126, AC-07, D12, D13,
// D30(6), D34).
//
// The deterministic flows run on `halvo/test-server:m1`: the test server
// echoes every console line as "echo: <line>", so a typed line that carries a
// fixed pattern of contracts/egg/features.yaml is a pattern line of the
// server's own output (the daemon matches substrings, D10). The features egg
// is derived from the native test-server egg at run time (test/eggs is not
// this task's): it enables `eula` and `java_version` and lists the test image
// under two labels, so the Java-version dialog has an image to switch to.

import { type Page } from "@playwright/test";
import { readEggFixture } from "./eggs.ts";
import { ok } from "./network.ts";

/**
 * One positive line per feature this suite uses: the fixed substrings of
 * contracts/egg/features.yaml (features.test.ts keeps them equal).
 */
export const FEATURE_LINES = {
  eula: "You need to agree to the EULA in order to run the server",
  java_version:
    "Error: LinkageError occurred: java.lang.UnsupportedClassVersionError: " +
    "io/halvo/Main has been compiled by a more recent version of the Java Runtime",
} as const;

/** The image labels of the features egg; both are the local test image. */
export const OLD_JAVA = "Java 17";
export const NEW_JAVA = "Java 21";

/** The native egg with `eula` and `java_version` enabled and two image labels. */
export function featuresTestEgg(name: string): Record<string, unknown> {
  const egg = JSON.parse(readEggFixture("halvo-test-server.egg.json")) as Record<string, unknown>;
  const [image] = egg.images as Array<{ label: string; ref: string }>;
  if (image === undefined) throw new Error("the native egg lists no image");
  return {
    ...egg,
    name,
    description:
      "Egg feature test egg of the SPEC-0013 E2E flows, derived from the native test-server egg.",
    features: ["eula", "java_version"],
    images: [
      { label: OLD_JAVA, ref: image.ref },
      { label: NEW_JAVA, ref: image.ref },
    ],
  };
}

export interface Notification {
  id: string;
  kind: string;
  params: Record<string, string>;
  link: string | null;
  created_at: string;
  read_at: string | null;
}

/** GET /api/client/notifications (first page, newest first). */
export async function listNotifications(
  page: Page,
  panelURL: string,
): Promise<{ data: Notification[]; unread_count: number }> {
  return ok(page, panelURL, "GET", "/api/client/notifications", 200);
}

/** The `.halvoignore` line every backup of the server refuses (SPEC-0006 D22: an invalid glob). */
export const INVALID_IGNORE = "[\n";
