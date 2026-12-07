// TASK-0177 F7: the mock PATCH /api/client/account applies an update whole or
// not at all, like the panel: a valid username next to an invalid setting
// changes nothing.
import { afterEach, describe, expect, it } from "vitest";
import { ApiError, api, unwrap } from "@/lib/api";
import { createMockPanel, MOCK_PASSWORD } from "@/mocks/panel";
import { server } from "@/test/msw";

afterEach(() => {
  window.sessionStorage.clear();
  window.history.replaceState(null, "", "/");
});

describe("mock PATCH /api/client/account", () => {
  it("changes neither the username nor the settings when one field is refused", async () => {
    window.history.replaceState(null, "", "/account/preferences?mock=empty");
    server.use(...createMockPanel().handlers);
    await unwrap(
      api.POST("/api/client/auth/sudo", { body: { method: "password", password: MOCK_PASSWORD } }),
    );

    const refused = await unwrap(
      api.PATCH("/api/client/account", {
        body: {
          username: "renamed-admin",
          timezone: "Asia/Tokyo",
          preferences: { console_font_size: 99 },
        },
      }),
    ).catch((error: unknown) => error);
    expect(refused).toBeInstanceOf(ApiError);
    expect((refused as ApiError).code).toBe("validation_failed");
    expect((refused as ApiError).fieldErrors.map((field) => field.pointer)).toEqual([
      "/preferences/console_font_size",
    ]);

    const account = await unwrap(api.GET("/api/client/account"));
    expect(account.username).toBe("admin");
    expect(account.timezone).toBe("Europe/Berlin");
    expect(account.preferences.console_font_size).toBe(14);

    const applied = await unwrap(
      api.PATCH("/api/client/account", {
        body: { username: "renamed-admin", timezone: "Asia/Tokyo" },
      }),
    );
    expect(applied.username).toBe("renamed-admin");
    expect(applied.timezone).toBe("Asia/Tokyo");
  });
});
