// People › Inbox: the shared WhatsApp inbox (specs-v2/58 §2d). Customers'
// messages to the store's WhatsApp number, answered by the team: assign,
// label, notes, quick replies, live updates and typing presence. WhatsApp
// allows free replies for 24 hours after the customer's last message; after
// that only the approved follow-up template goes out.
import { useEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Link } from "@tanstack/react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient, type InfiniteData } from "@tanstack/react-query";
import { AlertCircle, ArrowLeft, Check, CheckCheck, Clock, Link2, MessageCircle, Package, Search, Settings2, ShoppingCart, StickyNote, Truck, UserRound } from "lucide-react";
import { api, ApiError, newKey, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { meQuery, useStore } from "../../lib/store";
import { useStoreEvents } from "../../lib/realtime";
import { Badge, Banner, Button, cx, EmptyState, ErrorState, Skeleton, Textarea, useToast } from "../../components/ui";
import { TagsInput } from "../../components/TagsInput";
import { FeatureOffBanner } from "../online-store/Features";
import { useDebounced } from "../products/ProductList";
import { InboxSettings } from "./InboxSettings";
import type { Key } from "../../locales/en";

export type Conversation = {
  id: string; contact_phone: string; contact_name: string; customer_id: string | null; customer_name?: string;
  assigned_user_id: string | null; status: "open" | "pending" | "closed"; labels: string[]; unread: number;
  last_message_at: string; last_message_text: string; session_expires_at: string | null; session_open: boolean; version: number;
};
export type Message = {
  id: string; conversation_id: string; direction: "in" | "out" | "note"; type: string; text: string; body: Record<string, unknown>;
  status: string; error?: string; sent_by_user_id: string | null; client_id: string | null; created_at: string;
};
type ListPage = { data: Conversation[]; next_cursor?: string; counts: Record<string, number> };
type Agent = { user_id: string; name: string };
type QuickReply = { id: string; shortcut: string; body: string };
type Status = { enabled: boolean; connected: boolean; display_phone: string };
type Ctx = {
  customer: { id: string; name: string; email: string; phone: string; orders_count: number; total_spent: string; currency: string; tags: string[]; note: string } | null;
  orders: { id: string; name: string; created_at: string; total: string; currency: string; financial_status: string; fulfillment_status: string; cancelled: boolean; items: number; from_chat: boolean; token: string;
    tracking_number?: string; tracking_url?: string; tracking_company?: string }[];
  checkout: { id: string; total: string; currency: string; items: number; abandoned_at: string } | null;
  drafts: { id: string; name: string; currency: string; status: string }[];
};
type Tab = "mine" | "unassigned" | "open" | "pending" | "closed";

const tabQuery: Record<Tab, Record<string, string>> = {
  mine: { assigned: "me" }, unassigned: { assigned: "unassigned" }, open: { status: "open" }, pending: { status: "pending" }, closed: { status: "closed" },
};

export const displayName = (c: Conversation) => c.customer_name || c.contact_name || c.contact_phone;

export function InboxPage() {
  const { t, num } = useI18n();
  const { id, handle, can } = useStore();
  const qc = useQueryClient();
  const me = useQuery(meQuery);
  const [tab, setTab] = useState<Tab>("open");
  const [search, setSearch] = useState("");
  const q = useDebounced(search);
  // ?c=<conversation> opens one (links from an order).
  const [selected, setSelected] = useState<string | null>(() => new URLSearchParams(window.location.search).get("c"));
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [typing, setTyping] = useState<Record<string, { name: string; until: number; user: string }>>({});

  const status = useQuery({ queryKey: ["store", id, "inbox", "status"], enabled: !!id, queryFn: () => api<Status>(storePath(id!, "/inbox/status")) });
  const listKey = ["store", id, "inbox", "list", tab, q];
  const list = useInfiniteQuery({
    queryKey: listKey, enabled: !!id, initialPageParam: "",
    queryFn: ({ pageParam }) => api<ListPage>(storePath(id!, `/inbox/conversations?${new URLSearchParams({ ...tabQuery[tab], q, after: pageParam })}`)),
    getNextPageParam: (p) => p.next_cursor || undefined,
  });
  const agents = useQuery({ queryKey: ["store", id, "inbox", "agents"], enabled: !!id, staleTime: 60_000,
    queryFn: () => api<{ data: Agent[] }>(storePath(id!, "/inbox/agents")).then((r) => r.data) });
  const quick = useQuery({ queryKey: ["store", id, "inbox", "quick"], enabled: !!id,
    queryFn: () => api<{ data: QuickReply[] }>(storePath(id!, "/inbox/quick-replies")).then((r) => r.data) });

  const rows = useMemo(() => list.data?.pages.flatMap((p) => p.data) ?? [], [list.data]);
  const counts = list.data?.pages[0]?.counts;
  const current = rows.find((c) => c.id === selected);

  // Live updates: new messages, ticks, assignments, typing.
  useStoreEvents(id, (e) => {
    if (!e.type.startsWith("inbox.")) return;
    if (e.type === "inbox.typing") {
      const d = e.data as { conversation_id: string; user_id: string; name: string; until: string };
      if (d.user_id === me.data?.id) return;
      setTyping((m) => ({ ...m, [d.conversation_id]: { name: d.name, user: d.user_id, until: new Date(d.until).getTime() } }));
      return;
    }
    if (e.type === "inbox.message") {
      const m = e.data as Message;
      qc.setQueryData<InfiniteData<{ data: Message[] }>>(["store", id, "inbox", "messages", m.conversation_id], (old) => upsertMessage(old, m));
      if (m.direction === "in") setTyping((x) => { const n = { ...x }; delete n[m.conversation_id]; return n; });
    }
    void qc.invalidateQueries({ queryKey: ["store", id, "inbox", "list"] });
  });
  useEffect(() => {
    const timer = setInterval(() => setTyping((m) => {
      const now = Date.now();
      const next = Object.fromEntries(Object.entries(m).filter(([, v]) => v.until > now));
      return Object.keys(next).length === Object.keys(m).length ? m : next;
    }), 1500);
    return () => clearInterval(timer);
  }, []);

  const tabs: { value: Tab; label: string; count?: number }[] = [
    { value: "mine", label: t("inbox.tab.mine"), count: counts?.mine },
    { value: "unassigned", label: t("inbox.tab.unassigned"), count: counts?.unassigned },
    { value: "open", label: t("inbox.tab.open"), count: counts?.open },
    { value: "pending", label: t("inbox.tab.pending"), count: counts?.pending },
    { value: "closed", label: t("inbox.tab.closed") },
  ];

  return (
    <div className="flex h-[calc(100dvh-3.5rem)] flex-col">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-line px-4 py-3 sm:px-6">
        <div className="min-w-0">
          <h1 className="text-xl font-semibold tracking-[-0.02em] text-ink">{t("inbox.title")}</h1>
          <p className="truncate text-sm text-ink-muted">{status.data?.display_phone ? `WhatsApp · ${status.data.display_phone}` : t("inbox.description")}</p>
        </div>
        {(can("inbox.reply") || can("settings.notifications")) && (
          <Button onClick={() => setSettingsOpen(true)}><Settings2 className="size-4" />{t("inbox.settings")}</Button>
        )}
      </div>
      <div className="space-y-2 px-4 pt-3 sm:px-6 empty:hidden">
        <FeatureOffBanner feature="whatsapp_inbox" />
        {status.data && !status.data.connected && (
          <Banner tone="warning" action={can("settings.notifications") ? <Link to="/store/$handle/settings/notifications" params={{ handle }} className="font-medium underline">{t("inbox.connect")}</Link> : undefined}>
            {t("inbox.not_connected")}
          </Banner>
        )}
      </div>
      <div className="flex min-h-0 flex-1">
        {/* conversation list */}
        <aside className={cx("flex w-full flex-col border-e border-line md:w-80 md:shrink-0", selected && "hidden md:flex")}>
          <div className="space-y-2 border-b border-line p-3">
            <div className="flex gap-1 overflow-x-auto" role="tablist" aria-label={t("inbox.title")}>
              {tabs.map((tb) => (
                <button key={tb.value} type="button" role="tab" aria-selected={tab === tb.value} onClick={() => setTab(tb.value)}
                  className={cx("inline-flex h-7 shrink-0 items-center gap-1 rounded-full px-2.5 text-xs",
                    tab === tb.value ? "bg-brand-tint font-medium text-brand" : "text-ink-muted hover:bg-muted hover:text-ink")}>
                  {tb.label}{!!tb.count && <span className="font-mono">{num(tb.count)}</span>}
                </button>
              ))}
            </div>
            <label className="relative block">
              <Search className="pointer-events-none absolute start-2.5 top-1/2 size-4 -translate-y-1/2 text-ink-faint" />
              <input value={search} onChange={(e) => setSearch(e.target.value)} placeholder={t("inbox.search")}
                className="h-9 w-full rounded-lg border border-line bg-white ps-8 pe-3 text-sm outline-none focus:border-brand" />
            </label>
          </div>
          <div className="min-h-0 flex-1 overflow-y-auto">
            {list.isLoading ? <div className="p-4"><Skeleton lines={6} /></div>
              : list.isError ? <div className="p-4"><ErrorState error={list.error} retry={() => void list.refetch()} /></div>
              : rows.length === 0 ? <div className="p-6"><EmptyState icon={<MessageCircle className="size-6" />} title={t("inbox.empty_title")} body={t("inbox.empty_body")} /></div>
              : (
                <ul role="list">
                  {rows.map((c) => (
                    <li key={c.id}>
                      <ConversationRow c={c} active={c.id === selected} typing={typing[c.id]?.name}
                        agent={agents.data?.find((a) => a.user_id === c.assigned_user_id)?.name} onClick={() => setSelected(c.id)} />
                    </li>
                  ))}
                  {list.hasNextPage && (
                    <li className="p-3 text-center"><Button size="sm" loading={list.isFetchingNextPage} onClick={() => void list.fetchNextPage()}>{t("inbox.load_older")}</Button></li>
                  )}
                </ul>
              )}
          </div>
        </aside>
        {/* conversation */}
        <section className={cx("min-w-0 flex-1 flex-col", selected ? "flex" : "hidden md:flex")}>
          {selected ? (
            <Thread key={selected} storeId={id!} conversationId={selected} initial={current} agents={agents.data ?? []} quick={quick.data ?? []}
              meId={me.data?.id} typingName={typing[selected]?.name} onBack={() => setSelected(null)} />
          ) : (
            <div className="grid flex-1 place-items-center p-8 text-sm text-ink-muted">{t("inbox.pick")}</div>
          )}
        </section>
      </div>
      {settingsOpen && <InboxSettings storeId={id!} quick={quick.data ?? []} onClose={() => setSettingsOpen(false)} />}
    </div>
  );
}

function upsertMessage(old: InfiniteData<{ data: Message[] }> | undefined, m: Message) {
  if (!old) return old;
  let found = false;
  const pages = old.pages.map((p) => ({
    data: p.data.map((x) => (x.id === m.id || (m.client_id && x.client_id === m.client_id) ? ((found = true), m) : x)),
  }));
  if (!found && pages.length) pages[0] = { data: [m, ...pages[0].data] };
  return { ...old, pages };
}

function initials(s: string) {
  const parts = s.replace(/^\+/, "").trim().split(/\s+/);
  return (parts.length > 1 ? parts[0][0] + parts[1][0] : parts[0].slice(0, 2)).toUpperCase();
}

function ConversationRow({ c, active, typing, agent, onClick }: { c: Conversation; active: boolean; typing?: string; agent?: string; onClick: () => void }) {
  const { t, relative } = useI18n();
  return (
    <button type="button" onClick={onClick} aria-current={active}
      className={cx("flex w-full gap-3 border-b border-line px-3 py-3 text-start hover:bg-muted/60", active && "bg-brand-tint/60")}>
      <span className="grid size-9 shrink-0 place-items-center rounded-full bg-muted text-xs font-semibold text-ink-muted" aria-hidden>{initials(displayName(c))}</span>
      <span className="min-w-0 flex-1">
        <span className="flex items-baseline justify-between gap-2">
          <span className={cx("truncate text-sm", c.unread ? "font-semibold text-ink" : "font-medium text-ink")}>{displayName(c)}</span>
          <span className="shrink-0 text-[11px] text-ink-faint">{relative(c.last_message_at)}</span>
        </span>
        <span className="mt-0.5 flex items-center gap-2">
          <span className={cx("min-w-0 flex-1 truncate text-xs", typing ? "text-brand" : "text-ink-muted")}>
            {typing ? t("inbox.typing", { name: typing }) : c.last_message_text}
          </span>
          {c.unread > 0 && <span className="rounded-full bg-brand px-1.5 font-mono text-[10px] leading-4 text-white">{c.unread}</span>}
        </span>
        {(c.labels.length > 0 || agent) && (
          <span className="mt-1 flex flex-wrap items-center gap-1">
            {agent && <span className="inline-flex items-center gap-0.5 text-[11px] text-ink-faint"><UserRound className="size-3" />{agent}</span>}
            {c.labels.slice(0, 3).map((l) => <span key={l} className="rounded bg-muted px-1.5 text-[10px] text-ink-muted">{l}</span>)}
          </span>
        )}
      </span>
    </button>
  );
}

function windowLeft(c: Conversation | undefined) {
  if (!c?.session_expires_at) return 0;
  return Math.max(0, new Date(c.session_expires_at).getTime() - Date.now());
}

function Thread({ storeId, conversationId, initial, agents, quick, meId, typingName, onBack }: {
  storeId: string; conversationId: string; initial?: Conversation; agents: Agent[]; quick: QuickReply[]; meId?: string; typingName?: string; onBack: () => void;
}) {
  const { t, date, money } = useI18n();
  const { handle, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const base = storePath(storeId, `/inbox/conversations/${conversationId}`);
  const conv = useQuery({ queryKey: ["store", storeId, "inbox", "conv", conversationId], queryFn: () => api<Conversation>(base), initialData: initial });
  const msgs = useInfiniteQuery({
    queryKey: ["store", storeId, "inbox", "messages", conversationId], initialPageParam: "",
    queryFn: ({ pageParam }) => api<{ data: Message[] }>(`${base}/messages?${new URLSearchParams(pageParam ? { before: pageParam } : {})}`),
    getNextPageParam: (p) => (p.data.length >= 50 ? p.data[p.data.length - 1].created_at : undefined),
  });
  const side = useQuery({ queryKey: ["store", storeId, "inbox", "ctx", conversationId], queryFn: () => api<Ctx>(`${base}/context`) });
  const c = conv.data;
  const reply = can("inbox.reply");

  // Opening a conversation reads it.
  useEffect(() => {
    if (c && c.unread > 0) void api(`${base}/read`, { method: "POST" }).then(() => qc.invalidateQueries({ queryKey: ["store", storeId, "inbox", "list"] }));
  }, [c?.unread, base]); // eslint-disable-line react-hooks/exhaustive-deps

  const messages = useMemo(() => (msgs.data?.pages.flatMap((p) => p.data) ?? []).slice().reverse(), [msgs.data]);
  const scroller = useRef<HTMLDivElement>(null);
  const last = messages[messages.length - 1]?.id;
  useEffect(() => { const el = scroller.current; if (el) el.scrollTop = el.scrollHeight; }, [last]);

  const update = useMutation({
    mutationFn: (body: Record<string, unknown>) => api<Conversation>(base, { method: "PATCH", body: { ...body, version: c?.version ?? 0 } }),
    onSuccess: (r) => { qc.setQueryData(["store", storeId, "inbox", "conv", conversationId], r); void qc.invalidateQueries({ queryKey: ["store", storeId, "inbox", "list"] }); },
    onError: (e) => { toast((e as Error).message, true); void conv.refetch(); },
  });
  const retry = useMutation({
    mutationFn: (mid: string) => api<Message>(`${base}/messages/${mid}/retry`, { method: "POST" }),
    onError: (e) => toast((e as Error).message, true),
  });

  const left = windowLeft(c);
  const hours = Math.floor(left / 3_600_000);
  const mins = Math.floor((left % 3_600_000) / 60_000);
  const name = c ? displayName(c) : "";

  return (
    <div className="flex min-h-0 flex-1">
      <div className="flex min-w-0 flex-1 flex-col">
        <header className="flex flex-wrap items-center gap-2 border-b border-line px-3 py-2.5 sm:px-4">
          <button type="button" onClick={onBack} className="rounded-md p-1 text-ink-muted hover:bg-muted md:hidden" aria-label={t("inbox.back")}><ArrowLeft className="size-5 rtl:rotate-180" /></button>
          <div className="min-w-0 flex-1">
            <div className="truncate font-medium text-ink">{name}</div>
            <div className="flex flex-wrap items-center gap-x-2 text-xs text-ink-muted">
              <span dir="ltr">{c?.contact_phone}</span>
              {c && (c.session_open
                ? <span className="inline-flex items-center gap-1 text-success"><Clock className="size-3" />{t("inbox.window_open", { time: hours ? `${hours}h ${mins}m` : `${mins}m` })}</span>
                : <span className="inline-flex items-center gap-1 text-warning"><Clock className="size-3" />24h</span>)}
            </div>
          </div>
          {c && reply && (
            <div className="flex flex-wrap items-center gap-2">
              <select aria-label={t("inbox.assign")} value={c.assigned_user_id ?? ""} disabled={update.isPending}
                onChange={(e) => update.mutate(e.target.value ? { assigned_user_id: e.target.value } : { unassign: true })}
                className="h-8 rounded-lg border border-line bg-white px-2 text-sm">
                <option value="">{t("inbox.unassigned")}</option>
                {agents.map((a) => <option key={a.user_id} value={a.user_id}>{a.user_id === meId ? `${a.name} ✓` : a.name}</option>)}
              </select>
              {c.status !== "closed"
                ? <Button size="sm" onClick={() => update.mutate({ status: "closed" })} loading={update.isPending}><Check className="size-4" />{t("inbox.close")}</Button>
                : <Button size="sm" onClick={() => update.mutate({ status: "open" })} loading={update.isPending}>{t("inbox.reopen")}</Button>}
            </div>
          )}
        </header>
        <div ref={scroller} className="min-h-0 flex-1 space-y-2 overflow-y-auto bg-[#f4f1ec] px-3 py-4 sm:px-6">
          {msgs.hasNextPage && (
            <div className="text-center"><Button size="sm" loading={msgs.isFetchingNextPage} onClick={() => void msgs.fetchNextPage()}>{t("inbox.load_older")}</Button></div>
          )}
          {msgs.isLoading ? <Skeleton lines={5} /> : messages.map((m, i) => (
            <div key={m.id}>
              {(i === 0 || new Date(messages[i - 1].created_at).toDateString() !== new Date(m.created_at).toDateString()) && (
                <div className="my-3 text-center"><span className="rounded-full bg-white/80 px-3 py-0.5 text-[11px] text-ink-muted shadow-sm">{date(m.created_at)}</span></div>
              )}
              <Bubble m={m} agent={agents.find((a) => a.user_id === m.sent_by_user_id)?.name} onRetry={reply ? () => retry.mutate(m.id) : undefined} />
            </div>
          ))}
          {typingName && <div className="text-xs italic text-ink-muted">{t("inbox.typing", { name: typingName })}</div>}
        </div>
        {c && reply && <Composer base={base} storeId={storeId} conv={c} quick={quick} ctx={side.data} />}
      </div>
      {/* sidebar */}
      <aside className="hidden w-72 shrink-0 space-y-4 overflow-y-auto border-s border-line p-4 text-sm lg:block">
        <div>
          <h2 className="mb-2 text-xs font-semibold uppercase tracking-wide text-ink-faint">{t("inbox.customer")}</h2>
          {side.data?.customer ? (
            <div className="space-y-1">
              <div className="font-medium text-ink">{side.data.customer.name}</div>
              {side.data.customer.email && <div className="truncate text-ink-muted">{side.data.customer.email}</div>}
              <div className="text-ink-muted">{t("inbox.orders_count", { n: side.data.customer.orders_count, spent: money(Number(side.data.customer.total_spent), side.data.customer.currency) })}</div>
              {side.data.customer.tags.length > 0 && <div className="flex flex-wrap gap-1 pt-1">{side.data.customer.tags.map((tg) => <Badge key={tg}>{tg}</Badge>)}</div>}
              {side.data.customer.note && <p className="rounded-lg bg-muted p-2 text-xs text-ink-muted">{side.data.customer.note}</p>}
              <Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: side.data.customer.id }} className="inline-block pt-1 font-medium text-brand underline">{t("inbox.view_customer")}</Link>
            </div>
          ) : <p className="text-ink-muted">{t("inbox.no_customer")}</p>}
        </div>
        {can("orders.view") && (
          <div>
            <h2 className="mb-2 text-xs font-semibold uppercase tracking-wide text-ink-faint">{t("inbox.orders")}</h2>
            {(side.data?.orders.length ?? 0) === 0 ? <p className="text-ink-muted">{t("inbox.no_orders")}</p> : (
              <ul className="space-y-2">
                {side.data!.orders.map((o) => (
                  <li key={o.id}>
                    <Link to="/store/$handle/orders/$orderId" params={{ handle, orderId: o.id }} className="block rounded-lg border border-line p-2 hover:bg-muted/60">
                      <div className="flex justify-between gap-2"><span className="font-medium">{o.name}{o.from_chat && <span className="ms-1.5 rounded bg-[#25D366]/15 px-1.5 text-[11px] font-normal text-[#128C7E]">{t("inbox.from_chat")}</span>}</span><span className="num">{money(Number(o.total), o.currency)}</span></div>
                      <div className="text-xs text-ink-muted">{date(o.created_at)} · {o.cancelled ? "cancelled" : `${o.financial_status.replace(/_/g, " ")} · ${o.fulfillment_status.replace(/_/g, " ")}`}</div>
                    </Link>
                  </li>
                ))}
              </ul>
            )}
            {side.data?.checkout && (
              <div className="mt-3 flex items-start gap-2 rounded-lg bg-warning-bg p-2 text-xs">
                <ShoppingCart className="mt-0.5 size-4 shrink-0 text-warning" />
                <div><div className="font-medium text-ink">{t("inbox.checkout")}</div>
                  <div className="text-ink-muted">{t("inbox.checkout_items", { n: side.data.checkout.items, total: money(Number(side.data.checkout.total), side.data.checkout.currency) })}</div></div>
              </div>
            )}
          </div>
        )}
        {c && reply && (
          <div>
            <h2 className="mb-2 text-xs font-semibold uppercase tracking-wide text-ink-faint">{t("inbox.labels")}</h2>
            <TagsInput value={c.labels} onChange={(labels) => update.mutate({ labels })} placeholder={t("inbox.labels_hint")} />
            {c.status === "open" && <button type="button" className="mt-3 text-xs text-ink-muted underline" onClick={() => update.mutate({ status: "pending" })}>{t("inbox.mark_pending")}</button>}
          </div>
        )}
      </aside>
    </div>
  );
}

function Bubble({ m, agent, onRetry }: { m: Message; agent?: string; onRetry?: () => void }) {
  const { t, date } = useI18n();
  const out = m.direction !== "in";
  const note = m.direction === "note";
  const media = ["image", "video", "audio", "document", "sticker", "location", "contacts"].includes(m.type);
  const text = m.type === "unsupported" ? t("inbox.unsupported")
    : media && !m.text ? t("inbox.media", { kind: m.type })
    : m.text;
  return (
    <div className={cx("flex", out ? "justify-end" : "justify-start")}>
      <div className={cx("max-w-[80%] rounded-2xl px-3 py-2 text-sm shadow-sm",
        note ? "border border-amber-200 bg-amber-50 text-ink" : out ? "bg-[#d9fdd3] text-ink" : "bg-white text-ink")}>
        {(note || m.body?.auto === "away" || m.type === "template") && (
          <div className="mb-0.5 flex items-center gap-1 text-[11px] font-medium text-ink-muted">
            {note && <StickyNote className="size-3" />}{note ? t("inbox.note_label") : m.body?.auto === "away" ? t("inbox.auto_away") : "WhatsApp template"}
          </div>
        )}
        {media && m.text && <div className="mb-1 text-[11px] text-ink-muted">{t("inbox.media", { kind: m.type })}</div>}
        <div className="whitespace-pre-wrap break-words" dir="auto">{text}</div>
        <div className="mt-1 flex items-center justify-end gap-1 text-[10px] text-ink-faint">
          {agent && out && <span>{agent} ·</span>}
          <span>{date(m.created_at, { timeStyle: "short" })}</span>
          {m.direction === "out" && <Tick status={m.status} />}
        </div>
        {m.status === "failed" && (
          <div className="mt-1 flex flex-wrap items-center gap-2 text-[11px] text-danger">
            <AlertCircle className="size-3" />{t("inbox.failed")}{m.error ? `: ${m.error}` : ""}
            {onRetry && <button type="button" onClick={onRetry} className="font-medium underline">{t("inbox.retry")}</button>}
          </div>
        )}
      </div>
    </div>
  );
}

function Tick({ status }: { status: string }) {
  const { t } = useI18n();
  const label = ["queued", "sent", "delivered", "read"].includes(status) ? t(`inbox.status_msg.${status}` as Key) : status;
  if (status === "queued") return <Clock className="size-3" aria-label={label} />;
  if (status === "sent") return <Check className="size-3" aria-label={label} />;
  if (status === "delivered") return <CheckCheck className="size-3" aria-label={label} />;
  if (status === "read") return <CheckCheck className="size-3 text-sky-500" aria-label={label} />;
  return null;
}

function Composer({ base, storeId, conv, quick, ctx }: { base: string; storeId: string; conv: Conversation; quick: QuickReply[]; ctx?: Ctx }) {
  const { t } = useI18n();
  const [insert, setInsert] = useState<"" | "product" | "link" | "order">("");
  const put = (s: string) => { setText((v) => (v.trim() ? v.replace(/\s*$/, "") + "\n\n" : "") + s); setInsert(""); };
  const toast = useToast();
  const qc = useQueryClient();
  const [text, setText] = useState("");
  const [note, setNote] = useState(false);
  const lastTyping = useRef(0);
  const clientId = useRef(newKey());
  const slash = text.startsWith("/") ? text.slice(1).toLowerCase() : null;
  const matches = slash === null ? [] : quick.filter((q) => q.shortcut.startsWith(slash)).slice(0, 6);

  const send = useMutation({
    mutationFn: (body: { kind: string; text?: string }) => api<Message>(`${base}/messages`, { body: { ...body, client_id: clientId.current } }),
    onSuccess: (m, body) => {
      qc.setQueryData<InfiniteData<{ data: Message[] }>>(["store", storeId, "inbox", "messages", conv.id], (old) => upsertMessage(old, m));
      void qc.invalidateQueries({ queryKey: ["store", storeId, "inbox", "list"] });
      clientId.current = newKey();
      if (body.kind === "followup") toast(t("inbox.followup_sent"));
      else setText("");
    },
    onError: (e) => {
      // A rejected send isn't sent: a fresh id lets the next attempt through.
      if (e instanceof ApiError && e.status < 500) clientId.current = newKey();
      toast((e as Error).message, true);
    },
  });

  const onChange = (v: string) => {
    setText(v);
    if (!note && Date.now() - lastTyping.current > 3000) {
      lastTyping.current = Date.now();
      void api(`${base}/typing`, { method: "POST" }).catch(() => undefined);
    }
  };
  const submit = () => {
    const v = text.trim();
    if (!v || send.isPending) return;
    send.mutate({ kind: note ? "note" : "text", text: v });
  };
  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      if (matches.length > 0 && slash !== null) { setText(matches[0].body); return; }
      submit();
    }
  };

  if (!conv.session_open && !note) {
    return (
      <div className="space-y-2 border-t border-line bg-white p-3">
        <p className="text-sm text-ink-muted">{t("inbox.window_closed")}</p>
        <div className="flex flex-wrap gap-2">
          <Button variant="primary" loading={send.isPending} onClick={() => send.mutate({ kind: "followup" })}>{t("inbox.send_followup")}</Button>
          <Button onClick={() => setNote(true)}><StickyNote className="size-4" />{t("inbox.note")}</Button>
        </div>
      </div>
    );
  }
  return (
    <div className="relative border-t border-line bg-white p-3">
      {matches.length > 0 && (
        <ul className="absolute inset-x-3 bottom-full mb-1 max-h-56 overflow-y-auto rounded-lg border border-line bg-white shadow-lg" role="listbox">
          {matches.map((q) => (
            <li key={q.id}>
              <button type="button" className="block w-full px-3 py-2 text-start text-sm hover:bg-muted" onClick={() => setText(q.body)}>
                <span className="font-mono text-xs text-brand">/{q.shortcut}</span> <span className="text-ink-muted">{q.body.slice(0, 80)}</span>
              </button>
            </li>
          ))}
        </ul>
      )}
      <div className="mb-2 flex gap-1 text-xs">
        <button type="button" onClick={() => setNote(false)} className={cx("rounded-full px-2.5 py-1", !note ? "bg-brand-tint font-medium text-brand" : "text-ink-muted hover:bg-muted")}>{t("inbox.reply")}</button>
        <button type="button" onClick={() => setNote(true)} className={cx("inline-flex items-center gap-1 rounded-full px-2.5 py-1", note ? "bg-amber-100 font-medium text-amber-800" : "text-ink-muted hover:bg-muted")}><StickyNote className="size-3" />{t("inbox.note")}</button>
        {!note && <span className="ms-auto flex gap-1">
          {([["product", Package, "inbox.insert_product"], ["link", Link2, "inbox.insert_pay"], ["order", Truck, "inbox.insert_order"]] as const).map(([k, Icon, label]) => (
            <button key={k} type="button" onClick={() => setInsert(insert === k ? "" : k)} title={t(label)} aria-label={t(label)}
              className={cx("inline-flex items-center gap-1 rounded-full px-2 py-1", insert === k ? "bg-muted text-ink" : "text-ink-muted hover:bg-muted")}>
              <Icon className="size-3.5" /><span className="hidden lg:inline">{t(label)}</span></button>
          ))}
        </span>}
      </div>
      {insert && <InsertPanel kind={insert} storeId={storeId} ctx={ctx} onPick={put} onClose={() => setInsert("")} />}
      <div className="flex items-end gap-2">
        <Textarea rows={2} value={text} onChange={(e) => onChange(e.target.value)} onKeyDown={onKey} dir="auto" maxLength={4096}
          placeholder={note ? t("inbox.placeholder_note") : t("inbox.placeholder")} className={cx("min-h-[44px] flex-1 resize-none", note && "bg-amber-50")} />
        <Button variant="primary" loading={send.isPending} disabled={!text.trim()} onClick={submit}>{t("inbox.send")}</Button>
      </div>
      <p className="mt-1 hidden text-[11px] text-ink-faint sm:block">{t("inbox.enter_hint")}</p>
    </div>
  );
}

// InsertPanel: a product, a payment link or an order's status to drop into
// the reply (staff can still edit it before sending).
function InsertPanel({ kind, storeId, ctx, onPick, onClose }: { kind: "product" | "link" | "order"; storeId: string; ctx?: Ctx; onPick: (s: string) => void; onClose: () => void }) {
  const { t, money } = useI18n();
  const { summary } = useStore();
  const toast = useToast();
  const [q, setQ] = useState("");
  const dq = useDebounced(q);
  const shop = (summary.data?.storefront_url ?? "").replace(/\/$/, "");
  const products = useQuery({ queryKey: ["store", storeId, "inbox", "products", dq], enabled: kind === "product",
    queryFn: () => api<{ data: { id: string; title: string; handle: string; price_min: string; price_max: string; image?: string }[] }>(
      storePath(storeId, `/products?${new URLSearchParams({ q: dq, status: "active", limit: "8" })}`)).then((r) => r.data) });
  const link = useMutation({
    mutationFn: (draftId: string) => api<{ name: string; total: string; currency: string; invoice_url?: string }>(storePath(storeId, `/draft-orders/${draftId}/payment-link`), { method: "POST" }),
    onSuccess: (d) => onPick(t("inbox.link_text", { name: d.name, total: money(Number(d.total), d.currency), link: d.invoice_url ?? "" })),
    onError: (e) => toast((e as Error).message, true),
  });
  const cur = summary.data?.currency ?? "QAR";
  let body: ReactNode;
  if (kind === "product") {
    body = (
      <>
        <input autoFocus value={q} onChange={(e) => setQ(e.target.value)} placeholder={t("inbox.search_products")}
          className="mb-2 w-full rounded-lg border border-line px-2.5 py-1.5 text-sm outline-none focus:border-brand" />
        {products.isPending ? <Skeleton lines={2} /> : (products.data ?? []).length === 0 ? <p className="text-sm text-ink-muted">{t("common.none")}</p> : (
          <ul className="max-h-48 space-y-1 overflow-y-auto">
            {products.data!.map((p) => (
              <li key={p.id}><button type="button" className="flex w-full items-center gap-2 rounded-lg p-1.5 text-start text-sm hover:bg-muted"
                onClick={() => onPick(`${p.title} · ${money(Number(p.price_min), cur)}${p.price_max !== p.price_min ? "+" : ""}\n${shop}/products/${p.handle}`)}>
                <span className="size-8 shrink-0 overflow-hidden rounded bg-muted">{p.image && <img src={p.image} alt="" className="size-full object-cover" />}</span>
                <span className="min-w-0 flex-1 truncate">{p.title}</span><span className="num text-ink-muted">{money(Number(p.price_min), cur)}</span>
              </button></li>
            ))}
          </ul>
        )}
      </>
    );
  } else if (kind === "link") {
    body = (ctx?.drafts ?? []).length === 0 ? <p className="text-sm text-ink-muted">{t("inbox.no_drafts")}</p> : (
      <ul className="space-y-1">
        {ctx!.drafts.map((d) => (
          <li key={d.id}><button type="button" disabled={link.isPending} className="w-full rounded-lg p-1.5 text-start text-sm hover:bg-muted" onClick={() => link.mutate(d.id)}>
            <span className="font-medium">{d.name}</span> <span className="text-ink-muted">· {t(d.status === "invoice_sent" ? "inbox.draft_sent" : "inbox.draft_open")}</span>
          </button></li>
        ))}
      </ul>
    );
  } else {
    body = (ctx?.orders ?? []).length === 0 ? <p className="text-sm text-ink-muted">{t("inbox.no_orders")}</p> : (
      <ul className="space-y-1">
        {ctx!.orders.map((o) => (
          <li key={o.id}><button type="button" className="w-full rounded-lg p-1.5 text-start text-sm hover:bg-muted" onClick={() => onPick(
            t("inbox.order_text", { name: o.name, link: `${shop}/orders/${o.token}` }) +
            (o.tracking_number ? "\n" + t("inbox.tracking_text", { company: o.tracking_company || "", number: o.tracking_number }) + (o.tracking_url ? "\n" + o.tracking_url : "") : ""))}>
            <span className="font-medium">{o.name}</span> <span className="text-ink-muted">· {o.tracking_number ? t("inbox.has_tracking") : o.fulfillment_status.replace(/_/g, " ")}</span>
          </button></li>
        ))}
      </ul>
    );
  }
  return (
    <div className="mb-2 rounded-lg border border-line bg-subtle/60 p-2">
      <div className="mb-1 flex justify-end"><button type="button" onClick={onClose} className="text-xs text-ink-muted hover:text-ink">{t("common.cancel")}</button></div>
      {body}
    </div>
  );
}
