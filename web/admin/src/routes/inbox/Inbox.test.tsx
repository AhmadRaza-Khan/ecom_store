import { describe, expect, it } from "vitest";
import { http, HttpResponse } from "msw";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from "@tanstack/react-router";
import { API, server } from "../../test/server";
import { I18nProvider } from "../../lib/i18n";
import { ToastProvider } from "../../components/ui";
import { InboxPage } from "./Inbox";

const S = `${API}/admin/v1/stores/st1`;
const later = new Date(Date.now() + 5 * 3600_000).toISOString();
const conv = (over: Record<string, unknown> = {}) => ({
  id: "c1", contact_phone: "+97455501234", contact_name: "Noor H", customer_id: "cu1", customer_name: "Noor Hassan", assigned_user_id: null,
  status: "open", labels: ["vip"], unread: 1, last_message_at: new Date().toISOString(), last_message_text: "Is the black abaya available?",
  session_expires_at: later, session_open: true, version: 2, ...over,
});

function mount() {
  const root = createRootRoute();
  const page = createRoute({ getParentRoute: () => root, path: "/store/$handle/inbox", component: InboxPage });
  const router = createRouter({ routeTree: root.addChildren([page]), history: createMemoryHistory({ initialEntries: ["/store/shop/inbox"] }) });
  return render(
    <I18nProvider>
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <ToastProvider><RouterProvider router={router} /></ToastProvider>
      </QueryClientProvider>
    </I18nProvider>,
  );
}

function base(c = conv()) {
  const sent: Record<string, unknown>[] = [];
  server.use(
    http.get(`${API}/admin/v1/me`, () => HttpResponse.json({ id: "u1", email: "o@x.test", name: "Owner", locale: "en", email_verified: true, mfa_enabled: false })),
    http.get(`${API}/admin/v1/me/stores`, () => HttpResponse.json({ stores: [{ id: "st1", handle: "shop", name: "Shop" }] })),
    http.get(`${S}/summary`, () => HttpResponse.json({ id: "st1", handle: "shop", currency: "QAR", me: { kind: "owner", owner: true, permissions: ["inbox.view", "inbox.reply", "settings.notifications", "orders.view", "customers.view"], location_ids: [] } })),
    http.get(`${S}/features`, () => HttpResponse.json({ data: [{ key: "whatsapp_inbox", enabled: true }] })),
    http.get(`${S}/inbox/status`, () => HttpResponse.json({ enabled: true, connected: true, display_phone: "+974 5000 0000" })),
    http.get(`${S}/inbox/conversations`, () => HttpResponse.json({ data: [c], counts: { open: 1, mine: 0, unassigned: 1, pending: 0, unread: 1 } })),
    http.get(`${S}/inbox/conversations/c1`, () => HttpResponse.json(c)),
    http.get(`${S}/inbox/conversations/c1/messages`, () => HttpResponse.json({ data: [
      { id: "m1", conversation_id: "c1", direction: "in", type: "text", text: "Is the black abaya available?", body: {}, status: "received", sent_by_user_id: null, client_id: null, created_at: new Date().toISOString() },
    ] })),
    http.get(`${S}/inbox/conversations/c1/context`, () => HttpResponse.json({ customer: { id: "cu1", name: "Noor Hassan", email: "noor@x.test", phone: "+97455501234", orders_count: 3, total_spent: "1600.00", currency: "QAR", tags: [], note: "" },
      orders: [{ id: "o1", name: "#1042", created_at: new Date().toISOString(), total: "1600.00", currency: "QAR", financial_status: "paid", fulfillment_status: "unfulfilled", cancelled: false, items: 1 }], checkout: null })),
    http.post(`${S}/inbox/conversations/c1/read`, () => new HttpResponse(null, { status: 204 })),
    http.post(`${S}/inbox/conversations/c1/typing`, () => new HttpResponse(null, { status: 204 })),
    http.get(`${S}/inbox/agents`, () => HttpResponse.json({ data: [{ user_id: "u1", name: "Owner" }, { user_id: "u2", name: "Sara" }] })),
    http.get(`${S}/inbox/quick-replies`, () => HttpResponse.json({ data: [{ id: "q1", shortcut: "delivery", body: "Delivery takes 1–2 days in Doha." }] })),
    http.post(`${S}/events/ticket`, () => HttpResponse.json({ code: "x" }, { status: 503 })),
    http.post(`${S}/inbox/conversations/c1/messages`, async ({ request }) => {
      const b = (await request.json()) as Record<string, unknown>;
      sent.push(b);
      return HttpResponse.json({ id: `m${sent.length + 1}`, conversation_id: "c1", direction: b.kind === "note" ? "note" : "out", type: b.kind === "followup" ? "template" : "text",
        text: b.text ?? "Hi Noor, Shop replied to your message.", body: {}, status: b.kind === "note" ? "note" : "queued", sent_by_user_id: "u1", client_id: b.client_id, created_at: new Date().toISOString() }, { status: 201 });
    }),
  );
  return sent;
}

describe("InboxPage", () => {
  it("lists conversations, opens one with the customer beside it, and sends a reply once", async () => {
    const sent = base();
    const user = userEvent.setup();
    mount();
    await user.click(await screen.findByText("Noor Hassan"));
    expect(await screen.findByText("#1042")).toBeInTheDocument();
    expect(screen.getByText(/You can reply for/)).toBeInTheDocument();

    const box = screen.getByPlaceholderText(/Write a reply/);
    // "/" offers quick replies; Enter takes the first.
    await user.type(box, "/deliv");
    expect(await screen.findByText("/delivery")).toBeInTheDocument();
    await user.keyboard("{Enter}");
    expect(box).toHaveValue("Delivery takes 1–2 days in Doha.");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ kind: "text", text: "Delivery takes 1–2 days in Doha." });
    expect(String(sent[0].client_id)).toHaveLength(36);
    expect(await screen.findAllByText("Delivery takes 1–2 days in Doha.")).not.toHaveLength(0);
    await waitFor(() => expect(box).toHaveValue(""));

    // Notes go to the team only.
    await user.click(screen.getByRole("button", { name: /^Note$/ }));
    await user.type(screen.getByPlaceholderText(/note for the team/), "VIP{Enter}");
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]).toMatchObject({ kind: "note", text: "VIP" });
    expect(sent[1].client_id).not.toBe(sent[0].client_id);
  });

  it("offers only the follow-up template once the 24-hour window has closed", async () => {
    const sent = base(conv({ session_open: false, session_expires_at: new Date(Date.now() - 3600_000).toISOString() }));
    const user = userEvent.setup();
    mount();
    await user.click(await screen.findByText("Noor Hassan"));
    expect(await screen.findByText(/only lets you send the approved follow-up/)).toBeInTheDocument();
    expect(screen.queryByPlaceholderText(/Write a reply/)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Send follow-up message" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ kind: "followup" });
    const thread = screen.getByText(/Shop replied to your message/).closest("div")!;
    expect(within(thread).getByText(/Shop replied/)).toBeInTheDocument();
  });
});
