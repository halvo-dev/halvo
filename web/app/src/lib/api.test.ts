import { describe, expect, it, vi } from "vitest";
import {
  ApiError,
  api,
  problemCodeFromType,
  setServerForbiddenHandler,
  setUnauthorizedHandler,
  unwrap,
} from "@/lib/api";
import { shouldRetry } from "@/lib/query-client";
import { json, onGet, onPost, problem } from "@/mocks/http";
import { server } from "@/test/msw";

describe("api wrapper (AC-45)", () => {
  // AC: SPEC-0001 AC-45
  it("turns a problem response into an ApiError with code, field errors and Retry-After", async () => {
    server.use(
      onPost("/api/application/nodes", () =>
        problem("validation_failed", { errors: [{ pointer: "/name", code: "validation_failed" }] }),
      ),
      onGet("/api/client/servers", () => problem("rate_limited", { retryAfterSeconds: 7 })),
    );
    const invalid = await unwrap(
      api.POST("/api/application/nodes", { body: { name: "", public_url: "https://x" } }),
    ).catch((error: unknown) => error);
    expect(invalid).toBeInstanceOf(ApiError);
    expect(invalid).toMatchObject({ status: 422, code: "validation_failed" });
    expect((invalid as ApiError).fieldErrors).toEqual([
      { pointer: "/name", code: "validation_failed" },
    ]);

    const limited = await unwrap(api.GET("/api/client/servers")).catch((error: unknown) => error);
    expect(limited).toMatchObject({ status: 429, code: "rate_limited", retryAfterSeconds: 7 });
  });

  // AC: SPEC-0001 AC-45
  it("keeps an unparseable error body as a plain status error", async () => {
    server.use(
      onGet("/api/client/servers", () => new Response("<html>bad gateway</html>", { status: 502 })),
    );
    const error = await unwrap(api.GET("/api/client/servers")).catch((caught: unknown) => caught);
    expect(error).toMatchObject({ status: 502, code: undefined });
  });

  // AC: SPEC-0001 AC-45
  it("calls the unauthorized handler for a 401 of any operation except login and logout", async () => {
    const handler = vi.fn();
    setUnauthorizedHandler(handler);
    server.use(
      onGet("/api/client/servers", () => problem("unauthorized")),
      onPost("/api/client/auth/login", () => problem("invalid_credentials")),
      onPost("/api/client/auth/logout", () => problem("unauthorized")),
      onGet("/api/client/auth/session", () =>
        json({
          user: { id: "usr_x", username: "a", email: "a@b.c", root_admin: false },
          expires_at: "2026-12-07T10:00:00Z",
          idle_expires_at: "2026-11-24T10:00:00Z",
        }),
      ),
    );
    await unwrap(
      api.POST("/api/client/auth/login", { body: { identifier: "a", password: "b" } }),
    ).catch(() => {});
    await unwrap(api.POST("/api/client/auth/logout")).catch(() => {});
    await unwrap(api.GET("/api/client/auth/session"));
    expect(handler).not.toHaveBeenCalled();
    await unwrap(api.GET("/api/client/servers")).catch(() => {});
    expect(handler).toHaveBeenCalledOnce();
  });

  // AC: SPEC-0001 AC-45
  it("reports a 403 of a server-scoped client call with its server ID (D43)", async () => {
    const handler = vi.fn();
    setServerForbiddenHandler(handler);
    server.use(
      onGet("/api/client/servers/{server_id}", () => problem("forbidden")),
      onGet("/api/client/servers/{server_id}/startup", () => problem("forbidden")),
      onGet("/api/application/servers/{server_id}", () => problem("forbidden")),
    );
    const path = { server_id: "srv_01jd0000000000000000000009" };
    // The server itself: refetching it on its own 403 would loop.
    await unwrap(api.GET("/api/client/servers/{server_id}", { params: { path } })).catch(() => {});
    await unwrap(api.GET("/api/application/servers/{server_id}", { params: { path } })).catch(
      () => {},
    );
    expect(handler).not.toHaveBeenCalled();
    await unwrap(api.GET("/api/client/servers/{server_id}/startup", { params: { path } })).catch(
      () => {},
    );
    expect(handler).toHaveBeenCalledExactlyOnceWith("srv_01jd0000000000000000000009");
  });

  // AC: SPEC-0001 AC-45
  it("reads problem codes from problem type URIs", () => {
    expect(problemCodeFromType("urn:halvo:problem:start_timeout")).toBe("start_timeout");
    expect(problemCodeFromType("something-else")).toBe("something-else");
  });

  // AC: SPEC-0001 AC-45
  it("retries only network errors and 5xx, at most twice", () => {
    expect(shouldRetry(0, new ApiError(401, undefined))).toBe(false);
    expect(shouldRetry(0, new ApiError(404, undefined))).toBe(false);
    expect(shouldRetry(0, new ApiError(500, undefined))).toBe(true);
    expect(shouldRetry(1, new TypeError("network"))).toBe(true);
    expect(shouldRetry(2, new TypeError("network"))).toBe(false);
  });
});
