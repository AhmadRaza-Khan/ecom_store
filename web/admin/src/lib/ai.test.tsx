import { describe, expect, it } from "vitest";
import { http, HttpResponse } from "msw";
import { render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { API, server } from "../test/server";
import { useAIEnabled } from "./ai";

function Probe({ store }: { store: string }) {
  return <p data-testid="ai">{useAIEnabled(store) ? "on" : "off"}</p>;
}

const wrap = (ui: React.ReactNode) =>
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{ui}</QueryClientProvider>);

describe("useAIEnabled", () => {
  it("shows the AI Builder only when the store's status says it's on", async () => {
    server.use(http.get(`${API}/admin/v1/stores/on/ai/status`, () => HttpResponse.json({ enabled: true })),
      http.get(`${API}/admin/v1/stores/off/ai/status`, () => HttpResponse.json({ enabled: false, reason: "no_key" })));
    wrap(<><Probe store="on" /><Probe store="off" /></>);
    const [on, off] = screen.getAllByTestId("ai");
    expect(off).toHaveTextContent("off");
    expect(await screen.findByText("on")).toBe(on);
    expect(off).toHaveTextContent("off");
  });

  it("stays hidden when the status can't be loaded", async () => {
    server.use(http.get(`${API}/admin/v1/stores/err/ai/status`, () => HttpResponse.json({ code: "internal_error" }, { status: 500 })));
    wrap(<Probe store="err" />);
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.getByTestId("ai")).toHaveTextContent("off");
  });
});
