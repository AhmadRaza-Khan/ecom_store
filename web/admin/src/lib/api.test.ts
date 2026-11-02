import { describe, expect, it, vi } from "vitest";
import { http, HttpResponse } from "msw";
import { API, BFF, server } from "../test/server";
import { api, ApiError, onAuthPrompt, storePath } from "./api";

describe("api", () => {
  it("sends the session's token and the UI language, and returns the JSON body", async () => {
    document.documentElement.lang = "ar";
    let seen: Headers | undefined;
    server.use(http.get(`${API}/admin/v1/stores/s1/products`, ({ request }) => {
      seen = request.headers;
      return HttpResponse.json({ data: [{ id: "p1" }] });
    }));
    await expect(api(storePath("s1", "/products"))).resolves.toEqual({ data: [{ id: "p1" }] });
    expect(seen?.get("Authorization")).toMatch(/^Bearer /);
    expect(seen?.get("Accept-Language")).toBe("ar");
  });

  it("posts JSON bodies and returns nothing for 204", async () => {
    let body: unknown;
    server.use(http.post(`${API}/admin/v1/x`, async ({ request }) => {
      body = await request.json();
      return new HttpResponse(null, { status: 204 });
    }));
    await expect(api("/admin/v1/x", { body: { a: 1 } })).resolves.toBeUndefined();
    expect(body).toEqual({ a: 1 });
  });

  it("refreshes an expired token once, then retries the request", async () => {
    let calls = 0;
    let tokens = 0;
    server.use(
      http.post(`${BFF}/bff/token`, () => HttpResponse.json({ access_token: `tok-${++tokens}`, expires_in: 600 })),
      http.get(`${API}/admin/v1/me`, ({ request }) => {
        calls++;
        return calls === 1 ? HttpResponse.json({ code: "unauthorized" }, { status: 401 }) : HttpResponse.json({ ok: request.headers.get("Authorization") });
      }),
    );
    const out = await api<{ ok: string }>("/admin/v1/me");
    expect(calls).toBe(2);
    expect(out.ok).toBe(`Bearer tok-${tokens}`);
  });

  it("turns problem responses into ApiError with the field errors", async () => {
    server.use(http.post(`${API}/admin/v1/products`, () => HttpResponse.json(
      { code: "invalid_input", detail: "Check the title.", errors: [{ field: "title", code: "required", message: "Enter a title." }] },
      { status: 422 })));
    const err = (await api("/admin/v1/products", { body: {} }).catch((e: unknown) => e)) as ApiError;
    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(422);
    expect(err.message).toBe("Check the title.");
    expect(err.errors[0]).toMatchObject({ field: "title", code: "required" });
  });

  it("asks for re-authentication on step-up errors, unless told not to", async () => {
    server.use(http.post(`${API}/admin/v1/payments`, () => HttpResponse.json({ code: "step_up_required" }, { status: 401 })));
    const prompt = vi.fn();
    const off = onAuthPrompt(prompt);
    await expect(api("/admin/v1/payments", { body: {} })).rejects.toMatchObject({ code: "step_up_required" });
    expect(prompt).toHaveBeenCalledWith("step_up_required");
    prompt.mockClear();
    await expect(api("/admin/v1/payments", { body: {}, authPrompt: false })).rejects.toBeInstanceOf(ApiError);
    expect(prompt).not.toHaveBeenCalled();
    off();
  });

  it("retries reads through a restart (503), but never plain writes", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    let reads = 0;
    let writes = 0;
    server.use(
      http.get(`${API}/admin/v1/orders`, () => (++reads < 3 ? new HttpResponse(null, { status: 503 }) : HttpResponse.json({ data: [] }))),
      http.post(`${API}/admin/v1/orders`, () => { writes++; return HttpResponse.json({ code: "unavailable" }, { status: 503 }); }),
    );
    await expect(api("/admin/v1/orders")).resolves.toEqual({ data: [] });
    expect(reads).toBe(3);
    await expect(api("/admin/v1/orders", { body: {} })).rejects.toMatchObject({ status: 503 });
    expect(writes).toBe(1);
    vi.useRealTimers();
  });
});
