// Catalog › Gift cards (specs 16 §4): cards customers bought, cards staff
// issued and refunds given as gift cards. The code is shown once, when a
// card is issued; afterwards only its last 4 characters.
import { useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Ban, CheckCircle2, Copy, Gift, Plus, RotateCcw, Scale } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { major } from "../../lib/orders";
import type { Ref } from "../../lib/discounts";
import { Badge, Banner, Button, Card, confirmDialog, EmptyState, ErrorState, Field, fieldError, Input, Modal, Page, Skeleton, Textarea, useToast } from "../../components/ui";
import { FeatureOffBanner, useFeature } from "../online-store/Features";
import { ResourcePicker } from "../discounts/Pickers";
import { useDebounced } from "./ProductList";
import type { Key } from "../../locales/en";

type Txn = { id: string; kind: string; amount: number; balance_after: number; order_id: string | null; order_name?: string; note: string; actor: string; created_at: string };
type GiftCard = {
  id: string; last4: string; initial_value: number; balance: number; currency: string; status: "active" | "disabled" | "expired" | "used";
  expires_on: string | null; customer_id: string | null; customer_name?: string; customer_email?: string; recipient_email: string; recipient_name: string;
  message: string; send_at: string | null; sent_at: string | null; source: "purchase" | "manual" | "refund"; order_id: string | null; order_name?: string;
  note: string; created_by: string; created_at: string; disabled_at: string | null; version: number; transactions?: Txn[]; code?: string;
};

const tone = { active: "success", disabled: "critical", expired: "warning", used: undefined } as const;
const FILTERS = ["", "active", "used", "expired", "disabled"] as const;

function Status({ g }: { g: Pick<GiftCard, "status"> }) {
  const { t } = useI18n();
  return <Badge tone={tone[g.status]}>{t(`gc.status.${g.status}` as Key)}</Badge>;
}

export function GiftCardList() {
  const { t, date, money } = useI18n();
  const { id, handle, can } = useStore();
  const navigate = useNavigate();
  const { feature } = useFeature("gift_cards");
  const [status, setStatus] = useState("");
  const [search, setSearch] = useState("");
  const q = useDebounced(search);
  const [issuing, setIssuing] = useState(false);
  const list = useInfiniteQuery({
    queryKey: ["store", id, "gift-cards", status, q], enabled: !!id, initialPageParam: "",
    queryFn: ({ pageParam }) => api<{ data: GiftCard[]; page_info: { has_next_page: boolean; end_cursor: string } }>(storePath(id!,
      `/gift-cards?limit=50&status=${status}&q=${encodeURIComponent(q)}${pageParam ? `&after=${encodeURIComponent(pageParam)}` : ""}`)),
    getNextPageParam: (last) => (last.page_info.has_next_page ? last.page_info.end_cursor : undefined),
  });
  const rows = list.data?.pages.flatMap((p) => p.data) ?? [];
  const issue = can("gift_cards.issue") && feature?.enabled && <Button variant="primary" onClick={() => setIssuing(true)}><Plus className="size-4" />{t("gc.issue")}</Button>;
  const m = (n: number, c: string) => money(major(n, c), c);
  return (
    <Page title={t("gc.title")} description={t("gc.description")} actions={issue}>
      <FeatureOffBanner feature="gift_cards" />
      {list.isSuccess && rows.length === 0 && !q && !status ? (
        <Card><EmptyState icon={<Gift className="size-5" />} title={t("gc.empty")} body={t("gc.empty_body")} action={issue || undefined} /></Card>
      ) : (
        <Card className="overflow-hidden">
          <div className="-m-5">
            <div className="flex flex-wrap items-center gap-2 border-b border-line p-3">
              <div className="flex gap-1">
                {FILTERS.map((f) => (
                  <button key={f} type="button" onClick={() => setStatus(f)}
                    className={`rounded-lg px-2.5 py-1 text-sm ${status === f ? "bg-muted font-medium text-ink" : "text-ink-muted hover:bg-muted/60"}`}>
                    {t(f ? `gc.status.${f}` as Key : "gc.all")}
                  </button>
                ))}
              </div>
              <Input type="search" className="min-w-48 flex-1" placeholder={t("gc.search")} value={search} onChange={(e) => setSearch(e.target.value)} />
            </div>
            {list.isPending ? <div className="p-4"><Skeleton lines={5} /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div> : rows.length === 0 ? (
              <p className="p-6 text-center text-sm text-ink-muted">{t("gc.none")}</p>
            ) : (
              <div className="overflow-x-auto"><table className="data-table w-full text-sm">
                <thead className="hidden bg-muted/60 text-xs text-ink-muted md:table-header-group">
                  <tr>
                    <th className="px-4 py-2 text-start font-medium">{t("gc.col.code")}</th>
                    <th className="px-3 py-2 text-start font-medium">{t("gc.col.status")}</th>
                    <th className="px-3 py-2 text-start font-medium">{t("gc.col.customer")}</th>
                    <th className="px-3 py-2 text-start font-medium">{t("gc.col.date")}</th>
                    <th className="px-4 py-2 text-end font-medium">{t("gc.col.balance")}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-line">
                  {rows.map((g) => (
                    <tr key={g.id} className="cursor-pointer hover:bg-muted/50" onClick={() => navigate({ to: "/store/$handle/gift_cards/$giftCardId", params: { handle, giftCardId: g.id } })}>
                      <td className="px-4 py-2.5 font-mono font-medium" dir="ltr">•••• {g.last4}</td>
                      <td className="px-3 py-2.5"><Status g={g} /></td>
                      <td className="px-3 py-2.5"><div className="truncate">{g.customer_name || g.recipient_email || "—"}</div>
                        <div className="text-xs text-ink-muted">{t(`gc.source.${g.source}` as Key)}{g.order_name ? ` · ${g.order_name}` : ""}</div></td>
                      <td className="px-3 py-2.5 text-ink-muted">{date(g.created_at)}</td>
                      <td className="px-4 py-2.5 text-end tabular-nums"><span className="font-medium">{m(g.balance, g.currency)}</span>
                        <span className="text-ink-muted"> / {m(g.initial_value, g.currency)}</span></td>
                    </tr>
                  ))}
                </tbody>
              </table></div>
            )}
            {list.hasNextPage && <div className="border-t border-line p-3 text-center"><Button onClick={() => list.fetchNextPage()} loading={list.isFetchingNextPage}>{t("products.load_more")}</Button></div>}
          </div>
        </Card>
      )}
      <p className="text-[13px] text-ink-muted">{t("gc.selling_hint")}</p>
      {issuing && <IssueModal onClose={() => setIssuing(false)} />}
    </Page>
  );
}

function IssueModal({ onClose }: { onClose: () => void }) {
  const { t } = useI18n();
  const { id, summary, handle } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();
  const [v, setV] = useState({ value: "", code: "", recipient_email: "", recipient_name: "", message: "", expires_on: "", no_expiry: false, note: "", notify: true });
  const [customer, setCustomer] = useState<Ref[]>([]);
  const [issued, setIssued] = useState<GiftCard | null>(null);
  const save = useMutation({
    mutationFn: () => api<GiftCard>(storePath(id!, "/gift-cards"), { method: "POST", body: { ...v, customer_id: customer[0]?.id ?? null } }),
    onSuccess: (g) => { setIssued(g); void qc.invalidateQueries({ queryKey: ["store", id, "gift-cards"] }); },
  });
  const err = save.error;
  if (issued) {
    return (
      <Modal open title={t("gc.issued")} onClose={onClose}
        footer={<><Button onClick={onClose}>{t("mkt.done")}</Button>
          <Button variant="primary" onClick={() => navigate({ to: "/store/$handle/gift_cards/$giftCardId", params: { handle, giftCardId: issued.id } })}>{t("gc.view")}</Button></>}>
        <Banner tone="warning">{t("gc.code_once")}</Banner>
        <div className="flex items-center gap-2">
          <code className="flex-1 rounded-lg bg-muted px-3 py-2.5 text-center font-mono text-lg tracking-wider" dir="ltr">{issued.code}</code>
          <Button onClick={() => { void navigator.clipboard.writeText(issued.code ?? ""); toast(t("ab.copied")); }}><Copy className="size-4" />{t("ab.copy")}</Button>
        </div>
        {issued.sent_at && <p className="text-[13px] text-ink-muted">{t("gc.emailed")}</p>}
      </Modal>
    );
  }
  return (
    <Modal open title={t("gc.issue")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("gc.issue")}</Button></>}>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      <Field label={t("gc.value")} error={fieldError(err, "value")}>
        <div className="flex items-center gap-2"><span className="text-sm text-ink-muted">{summary.data?.currency}</span>
          <Input inputMode="decimal" dir="ltr" value={v.value} onChange={(e) => setV({ ...v, value: e.target.value })} /></div>
      </Field>
      <Field label={t("gc.code")} optional hint={t("gc.code_hint")} error={fieldError(err, "code")}>
        <Input dir="ltr" value={v.code} maxLength={24} onChange={(e) => setV({ ...v, code: e.target.value.toUpperCase() })} />
      </Field>
      <Field label={t("gc.customer")} optional error={fieldError(err, "customer_id")}>
        <ResourcePicker kind="customer" value={customer} onChange={(x) => setCustomer(x.slice(-1))} />
      </Field>
      <Field label={t("gc.recipient_email")} optional hint={t("gc.recipient_hint")} error={fieldError(err, "recipient_email")}>
        <Input type="email" dir="ltr" value={v.recipient_email} onChange={(e) => setV({ ...v, recipient_email: e.target.value })} />
      </Field>
      <Field label={t("gc.message")} optional error={fieldError(err, "message")}>
        <Textarea rows={2} maxLength={1000} value={v.message} onChange={(e) => setV({ ...v, message: e.target.value })} />
      </Field>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("gc.expires_on")} optional hint={t("gc.expires_hint")} error={fieldError(err, "expires_on")}>
          <Input type="date" disabled={v.no_expiry} value={v.expires_on} onChange={(e) => setV({ ...v, expires_on: e.target.value })} />
        </Field>
        <label className="flex items-center gap-2 self-center text-sm"><input type="checkbox" checked={v.no_expiry} onChange={(e) => setV({ ...v, no_expiry: e.target.checked, expires_on: "" })} />{t("gc.no_expiry")}</label>
      </div>
      <Field label={t("gc.note")} optional hint={t("gc.note_hint")}><Input value={v.note} onChange={(e) => setV({ ...v, note: e.target.value })} /></Field>
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={v.notify} onChange={(e) => setV({ ...v, notify: e.target.checked })} />{t("gc.notify")}</label>
    </Modal>
  );
}

export function GiftCardDetail() {
  const { t, date, money } = useI18n();
  const { id, handle, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const { giftCardId } = useParams({ strict: false }) as { giftCardId: string };
  const q = useQuery({ queryKey: ["store", id, "gift-card", giftCardId], enabled: !!id, queryFn: () => api<GiftCard>(storePath(id!, `/gift-cards/${giftCardId}`)) });
  const [adjusting, setAdjusting] = useState(false);
  const [note, setNote] = useState<string | null>(null);
  const [expires, setExpires] = useState<string | null>(null);
  const done = (g: GiftCard) => { qc.setQueryData(["store", id, "gift-card", giftCardId], g); void qc.invalidateQueries({ queryKey: ["store", id, "gift-cards"] }); };
  const toggle = useMutation({
    mutationFn: (disable: boolean) => api<GiftCard>(storePath(id!, `/gift-cards/${giftCardId}/${disable ? "disable" : "enable"}`), { method: "POST" }),
    onSuccess: (g) => { done(g); toast(t(g.disabled_at ? "gc.disabled_toast" : "gc.enabled_toast")); },
  });
  const save = useMutation({
    mutationFn: () => api<GiftCard>(storePath(id!, `/gift-cards/${giftCardId}`), { method: "PUT", body: {
      version: q.data!.version, ...(note !== null ? { note } : {}), ...(expires !== null ? { expires_on: expires } : {}) } }),
    onSuccess: (g) => { done(g); setNote(null); setExpires(null); toast(t("common.saved")); },
    onError: (e) => toast((e as Error).message, true),
  });
  const back = <Link to="/store/$handle/gift_cards" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-muted" aria-label={t("gc.title")}>←</Link>;
  if (q.isError) return <Page title={t("gc.title")} back={back}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!q.data) return <Page title="…" back={back}><Card><Skeleton lines={6} /></Card></Page>;
  const g = q.data;
  const m = (n: number) => money(major(n, g.currency), g.currency);
  const dirty = note !== null || expires !== null;
  return (
    <Page sticky back={back} title={<span className="flex items-center gap-3"><span className="font-mono" dir="ltr">•••• {g.last4}</span><Status g={g} /></span>}
      actions={<div className="flex gap-2">
        {can("gift_cards.issue") && <Button onClick={() => setAdjusting(true)}><Scale className="size-4" />{t("gc.adjust")}</Button>}
        {can("gift_cards.deactivate") && (g.disabled_at
          ? <Button onClick={() => toggle.mutate(false)} loading={toggle.isPending}><RotateCcw className="size-4" />{t("gc.enable")}</Button>
          : <Button onClick={async () => { if (await confirmDialog({ title: t("gc.disable_title"), body: t("gc.disable_body"), tone: "critical", confirmLabel: t("gc.disable") })) toggle.mutate(true); }}>
            <Ban className="size-4" />{t("gc.disable")}</Button>)}
        {dirty && <Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>}
      </div>}>
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          <Card>
            <div className="flex flex-wrap items-end gap-6">
              <div><div className="text-xs text-ink-muted">{t("gc.balance")}</div><div className="text-3xl font-semibold tabular-nums">{m(g.balance)}</div></div>
              <div className="text-sm text-ink-muted">{t("gc.of_initial", { amount: m(g.initial_value) })}</div>
            </div>
          </Card>
          <Card title={t("gc.history")}>
            <ul className="-mx-5 -mb-5 divide-y divide-line border-t border-line">
              {g.transactions?.map((x) => (
                <li key={x.id} className="flex flex-wrap items-center gap-3 px-5 py-2.5 text-sm">
                  <div className="min-w-0 flex-1">
                    <div className="font-medium">{t(`gc.txn.${x.kind}` as Key)}{x.order_id && x.order_name && <> · <Link to="/store/$handle/orders/$orderId" params={{ handle, orderId: x.order_id }} className="text-brand hover:underline">{x.order_name}</Link></>}</div>
                    <div className="text-xs text-ink-muted">{date(x.created_at, { dateStyle: "medium", timeStyle: "short" })}{x.actor ? ` · ${x.actor}` : ""}{x.note ? ` · ${x.note}` : ""}</div>
                  </div>
                  <div className={`tabular-nums ${x.amount < 0 ? "" : "text-success"}`}>{x.amount < 0 ? "−" : "+"}{m(Math.abs(x.amount))}</div>
                  <div className="w-28 text-end text-xs tabular-nums text-ink-muted">{t("gc.after", { amount: m(x.balance_after) })}</div>
                </li>
              ))}
            </ul>
          </Card>
        </div>
        <div className="space-y-5">
          <Card title={t("gc.details")}>
            <dl className="space-y-2 text-sm">
              <div><dt className="text-xs text-ink-muted">{t("gc.col.source")}</dt><dd>{t(`gc.source.${g.source}` as Key)}{g.order_id && g.order_name && <> · <Link to="/store/$handle/orders/$orderId" params={{ handle, orderId: g.order_id }} className="text-brand hover:underline">{g.order_name}</Link></>}</dd></div>
              <div><dt className="text-xs text-ink-muted">{t("gc.created")}</dt><dd>{date(g.created_at)}{g.created_by ? ` · ${g.created_by}` : ""}</dd></div>
              {g.customer_id && <div><dt className="text-xs text-ink-muted">{t("gc.customer")}</dt><dd><Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: g.customer_id }} className="text-brand hover:underline">{g.customer_name || g.customer_email}</Link></dd></div>}
              {g.recipient_email && <div><dt className="text-xs text-ink-muted">{t("gc.recipient_email")}</dt><dd dir="ltr" className="text-start">{g.recipient_name ? `${g.recipient_name} · ` : ""}{g.recipient_email}</dd>
                <dd className="text-xs text-ink-muted">{g.sent_at ? t("gc.sent_on", { when: date(g.sent_at) }) : g.send_at ? t("gc.sending_on", { when: date(g.send_at) }) : ""}</dd></div>}
              {g.message && <div><dt className="text-xs text-ink-muted">{t("gc.message")}</dt><dd className="whitespace-pre-line">{g.message}</dd></div>}
            </dl>
          </Card>
          <Card title={t("gc.expires_on")}>
            <Input type="date" disabled={!can("gift_cards.issue")} value={expires ?? g.expires_on ?? ""} onChange={(e) => setExpires(e.target.value)} />
            <p className="mt-1 text-[13px] text-ink-muted">{(expires ?? g.expires_on) ? t("gc.expiry_set") : t("gc.never_expires")}</p>
          </Card>
          <Card title={t("gc.note")}>
            <Textarea rows={3} disabled={!can("gift_cards.issue")} value={note ?? g.note} onChange={(e) => setNote(e.target.value)} placeholder={t("gc.note_hint")} />
          </Card>
        </div>
      </div>
      {adjusting && <AdjustModal g={g} onClose={() => setAdjusting(false)} onDone={done} />}
    </Page>
  );
}

function AdjustModal({ g, onClose, onDone }: { g: GiftCard; onClose: () => void; onDone: (g: GiftCard) => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const [dir, setDir] = useState<"+" | "-">("+");
  const [amount, setAmount] = useState("");
  const [reason, setReason] = useState("");
  const save = useMutation({
    mutationFn: () => api<GiftCard>(storePath(id!, `/gift-cards/${g.id}/adjust`), { method: "POST", body: { amount: dir + amount, reason, version: g.version } }),
    onSuccess: (out) => { onDone(out); onClose(); },
  });
  return (
    <Modal open title={t("gc.adjust")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}><CheckCircle2 className="size-4" />{t("common.save")}</Button></>}>
      {save.error && !(save.error instanceof ApiError && save.error.errors.length) && <Banner tone="critical">{save.error.message}</Banner>}
      <div className="flex gap-2">
        {(["+", "-"] as const).map((d) => (
          <label key={d} className="flex items-center gap-2 text-sm"><input type="radio" checked={dir === d} onChange={() => setDir(d)} />{t(d === "+" ? "gc.add_balance" : "gc.remove_balance")}</label>
        ))}
      </div>
      <Field label={t("gc.amount")} error={fieldError(save.error, "amount")}>
        <div className="flex items-center gap-2"><span className="text-sm text-ink-muted">{g.currency}</span>
          <Input inputMode="decimal" dir="ltr" value={amount} onChange={(e) => setAmount(e.target.value)} /></div>
      </Field>
      <Field label={t("gc.reason")} hint={t("gc.reason_hint")} error={fieldError(save.error, "reason")}>
        <Input value={reason} maxLength={500} onChange={(e) => setReason(e.target.value)} />
      </Field>
    </Modal>
  );
}
