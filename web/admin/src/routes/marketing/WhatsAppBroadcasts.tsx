// Marketing › WhatsApp (specs-v2/58 g): broadcasts to customers who agreed
// to WhatsApp marketing. Each is the store's own template: written here,
// approved by WhatsApp, then sent now or at a time.
import { useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { MessageCircle, Plus, Send, Trash2 } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { useSegments } from "../../lib/customers";
import { Badge, Banner, Button, Card, confirmDialog, EmptyState, ErrorState, Field, fieldError, Input, Page, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { MarketingTabs } from "./Marketing";
import { langName } from "./Campaigns";
import { FeatureOffBanner } from "../online-store/Features";
import type { Key } from "../../locales/en";

export type Broadcast = {
  id: string; name: string; locale: string; body: string; button_text: string; button_path: string; segment_id: string | null;
  exclude_recent_days: number; status: "draft" | "pending" | "rejected" | "approved" | "scheduled" | "sending" | "sent" | "cancelled";
  rejected_reason?: string; scheduled_at: string | null; sent_at: string | null; error?: string;
  stats: { recipients: number; queued: number; sent: number; delivered: number; read: number; failed: number; orders: number; sales: string };
  created_at: string; version: number;
};

const tone = (s: Broadcast["status"]) =>
  (s === "sent" || s === "approved" ? "success" : s === "rejected" ? "critical" : s === "pending" || s === "scheduled" || s === "sending" ? "warning" : "neutral") as "success";

export function BroadcastList() {
  const { t, date, num } = useI18n();
  const { id, handle, can } = useStore();
  const q = useQuery({ queryKey: ["store", id, "broadcasts"], enabled: !!id,
    queryFn: () => api<{ data: Broadcast[] }>(storePath(id!, "/whatsapp/broadcasts")).then((r) => r.data) });
  const create = can("marketing.manage") && (
    <Link to="/store/$handle/marketing/whatsapp/new" params={{ handle }}><Button variant="primary"><Plus className="size-4" />{t("bc.new")}</Button></Link>
  );
  return (
    <Page title={t("nav.marketing")} actions={create}>
      <MarketingTabs />
      {can("analytics.view") && <WhatsAppResults />}
      <FeatureOffBanner feature="whatsapp_broadcasts" />
      {q.isError ? <ErrorState error={q.error} /> : q.isPending ? <Card><Skeleton lines={4} /></Card> : q.data.length === 0 ? (
        <Card><EmptyState icon={<MessageCircle className="size-6" />} title={t("bc.empty_title")} body={t("bc.empty_body")} action={create || undefined} /></Card>
      ) : (
        <Card className="overflow-hidden p-0">
          <table className="w-full text-sm">
            <thead className="bg-subtle text-ink-muted"><tr>
              <th className="px-4 py-2 text-start font-medium">{t("bc.col.name")}</th>
              <th className="px-4 py-2 text-start font-medium">{t("bc.col.status")}</th>
              <th className="px-4 py-2 text-end font-medium">{t("bc.col.recipients")}</th>
              <th className="px-4 py-2 text-end font-medium">{t("bc.col.read")}</th>
              <th className="px-4 py-2 text-end font-medium">{t("bc.col.orders")}</th>
            </tr></thead>
            <tbody className="divide-y divide-line">
              {q.data.map((b) => (
                <tr key={b.id} className="hover:bg-subtle/60">
                  <td className="px-4 py-2.5"><Link to="/store/$handle/marketing/whatsapp/$broadcastId" params={{ handle, broadcastId: b.id }} className="font-medium hover:underline">{b.name}</Link>
                    <div className="text-xs text-ink-muted">{b.sent_at ? date(b.sent_at) : b.scheduled_at ? t("bc.scheduled_for", { date: date(b.scheduled_at, { dateStyle: "medium", timeStyle: "short" }) }) : date(b.created_at)}</div></td>
                  <td className="px-4 py-2.5"><Badge tone={tone(b.status)}>{t(`bc.status.${b.status}` as Key)}</Badge></td>
                  <td className="px-4 py-2.5 text-end num">{num(b.stats.recipients)}</td>
                  <td className="px-4 py-2.5 text-end num">{b.stats.sent ? `${Math.round((100 * b.stats.read) / b.stats.sent)}%` : "—"}</td>
                  <td className="px-4 py-2.5 text-end num">{num(b.stats.orders)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </Card>
      )}
    </Page>
  );
}

type Form = { name: string; locale: string; body: string; button_text: string; button_path: string; segment_id: string; exclude_recent_days: number };

export function BroadcastEditor() {
  const { t, locale: ui, date, num, money } = useI18n();
  const { id, handle, can, summary } = useStore();
  const { broadcastId } = useParams({ strict: false }) as { broadcastId?: string };
  const isNew = !broadcastId;
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();
  const segments = useSegments(id);
  const key = ["store", id, "broadcasts", broadcastId];
  const q = useQuery({ queryKey: key, enabled: !!id && !isNew, queryFn: () => api<Broadcast>(storePath(id!, `/whatsapp/broadcasts/${broadcastId}`)),
    refetchInterval: (qq) => (["pending", "sending"].includes(qq.state.data?.status ?? "") ? 15_000 : false) });
  const b = q.data;
  const [f, setF] = useState<Form>({ name: "", locale: "en", body: "", button_text: "", button_path: "", segment_id: "", exclude_recent_days: 0 });
  const [when, setWhen] = useState("");
  useEffect(() => {
    if (b) setF({ name: b.name, locale: b.locale, body: b.body, button_text: b.button_text, button_path: b.button_path, segment_id: b.segment_id ?? "", exclude_recent_days: b.exclude_recent_days });
  }, [b]);
  const audience = useQuery({
    queryKey: ["store", id, "broadcasts", "audience", f.segment_id, f.exclude_recent_days], enabled: !!id,
    queryFn: () => api<{ count: number; subscribed: number }>(storePath(id!, `/whatsapp/broadcasts/audience?${new URLSearchParams({ segment_id: f.segment_id, exclude_recent_days: String(f.exclude_recent_days) })}`)),
  });
  const set = (v: Broadcast) => { qc.setQueryData(["store", id, "broadcasts", v.id], v); void qc.invalidateQueries({ queryKey: ["store", id, "broadcasts"], exact: true }); };
  const body = () => ({ ...f, segment_id: f.segment_id || null, version: b?.version ?? 0 });
  const save = useMutation({
    mutationFn: () => isNew ? api<Broadcast>(storePath(id!, "/whatsapp/broadcasts"), { body: body() })
      : api<Broadcast>(storePath(id!, `/whatsapp/broadcasts/${broadcastId}`), { method: "PUT", body: body() }),
    onSuccess: (v) => { set(v); toast(t("common.saved")); if (isNew) navigate({ to: "/store/$handle/marketing/whatsapp/$broadcastId", params: { handle, broadcastId: v.id }, replace: true }); },
  });
  const act = useMutation({
    mutationFn: ({ path, payload }: { path: string; payload?: unknown }) => api<Broadcast>(storePath(id!, `/whatsapp/broadcasts/${broadcastId}/${path}`), { body: payload ?? {} }),
    onSuccess: (v) => { set(v); },
    onError: (e) => toast((e as Error).message, true),
  });
  const del = useMutation({
    mutationFn: () => api(storePath(id!, `/whatsapp/broadcasts/${broadcastId}`), { method: "DELETE" }),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id, "broadcasts"] }); navigate({ to: "/store/$handle/marketing/whatsapp", params: { handle } }); },
    onError: (e) => toast((e as Error).message, true),
  });
  const back = <Link to="/store/$handle/marketing/whatsapp" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200" aria-label={t("bc.title")}>←</Link>;
  if (!isNew && q.isError) return <Page title={t("bc.title")} back={back}><ErrorState error={q.error} /></Page>;
  if (!isNew && !b) return <Page title="…" back={back}><Card><Skeleton lines={6} /></Card></Page>;
  const manage = can("marketing.manage");
  const locked = !!b && ["scheduled", "sending", "sent", "cancelled"].includes(b.status);
  const edit = manage && !locked;
  const err = save.error;
  const preview = f.body.replace("{name}", t("bc.sample_name"));
  return (
    <Page title={isNew ? t("bc.new") : b!.name} back={back}
      actions={!isNew && manage && b!.status !== "sending" && b!.status !== "sent" && (
        <Button variant="plain" aria-label={t("common.delete")} onClick={async () => {
          if (await confirmDialog({ title: t("bc.delete_title"), body: t("bc.delete_body"), tone: "critical", confirmLabel: t("common.delete") })) del.mutate();
        }}><Trash2 className="size-4" /></Button>
      )}>
      <FeatureOffBanner feature="whatsapp_broadcasts" />
      {b?.status === "rejected" && <Banner tone="critical">{t("bc.rejected", { reason: b.rejected_reason || "—" })}</Banner>}
      {b?.status === "pending" && <Banner tone="info">{t("bc.pending")}</Banner>}
      {b?.error === "no_recipients" && b.status === "approved" && <Banner tone="warning">{t("bc.no_recipients")}</Banner>}
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          {b && (b.status === "sending" || b.status === "sent") && (
            <Card title={t("bc.results")}>
              <dl className="grid grid-cols-2 gap-4 text-sm sm:grid-cols-4">
                {([["bc.st.sent", b.stats.sent], ["bc.st.delivered", b.stats.delivered], ["bc.st.read", b.stats.read], ["bc.st.failed", b.stats.failed]] as const).map(([k, v]) => (
                  <div key={k}><dt className="text-ink-muted">{t(k)}</dt><dd className="text-lg font-semibold num">{num(v)}</dd></div>
                ))}
                <div><dt className="text-ink-muted">{t("bc.st.orders")}</dt><dd className="text-lg font-semibold num">{num(b.stats.orders)}</dd></div>
                <div><dt className="text-ink-muted">{t("bc.st.sales")}</dt><dd className="text-lg font-semibold num">{money(Number(b.stats.sales), summary.data?.currency ?? "QAR")}</dd></div>
              </dl>
              <p className="mt-3 text-xs text-ink-muted">{t("bc.results_hint")}</p>
            </Card>
          )}
          <Card title={t("bc.message")}>
            {err && !(err instanceof ApiError && err.errors.length) && <div className="mb-3"><Banner tone="critical">{err.message}</Banner></div>}
            <div className="space-y-4">
              <div className="grid gap-3 sm:grid-cols-2">
                <Field label={t("bc.name")} hint={t("bc.name_hint")} error={fieldError(err, "name")}>
                  <Input disabled={!edit} value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} />
                </Field>
                <Field label={t("bc.language")}>
                  <Select disabled={!edit} value={f.locale} onChange={(e) => setF({ ...f, locale: e.target.value })}>
                    {(summary.data?.enabled_locales ?? ["en"]).map((l) => <option key={l} value={l}>{langName(l, ui)}</option>)}
                  </Select>
                </Field>
              </div>
              <Field label={t("bc.body")} hint={t("bc.body_hint")} error={fieldError(err, "body")}>
                <Textarea rows={6} maxLength={900} disabled={!edit} value={f.body} onChange={(e) => setF({ ...f, body: e.target.value })} dir="auto" />
              </Field>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field label={t("bc.button_text")} hint={t("bc.button_hint")} error={fieldError(err, "button_text")}>
                  <Input disabled={!edit} maxLength={25} value={f.button_text} onChange={(e) => setF({ ...f, button_text: e.target.value })} />
                </Field>
                <Field label={t("bc.button_path")} error={fieldError(err, "button_path")}>
                  <Input disabled={!edit} dir="ltr" placeholder="collections/eid" value={f.button_path} onChange={(e) => setF({ ...f, button_path: e.target.value })} />
                </Field>
              </div>
              {b && ["pending", "approved"].includes(b.status) && edit && <p className="text-xs text-amber-700">{t("bc.edit_resubmit")}</p>}
            </div>
          </Card>
          <Card title={t("bc.audience")}>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label={t("bc.segment")}>
                <Select disabled={!edit} value={f.segment_id} onChange={(e) => setF({ ...f, segment_id: e.target.value })}>
                  <option value="">{t("bc.everyone")}</option>
                  {segments.data?.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
                </Select>
              </Field>
              <Field label={t("bc.exclude")} hint={t("bc.exclude_hint")} error={fieldError(err, "exclude_recent_days")}>
                <Input type="number" min={0} max={365} disabled={!edit} value={f.exclude_recent_days} onChange={(e) => setF({ ...f, exclude_recent_days: Math.max(0, Number(e.target.value) || 0) })} />
              </Field>
            </div>
            <p className="mt-3 text-sm">{audience.data ? t("bc.audience_count", { n: num(audience.data.count), all: num(audience.data.subscribed) }) : "…"}</p>
            <p className="mt-1 text-xs text-ink-muted">{t("bc.consent_hint")}</p>
          </Card>
          {edit && <div className="flex justify-end"><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></div>}
        </div>
        <div className="space-y-5">
          <Card title={t("bc.preview")}>
            <div className="rounded-xl bg-[#e7ddd3] p-3">
              <div className="max-w-[260px] rounded-lg bg-white p-2.5 text-[13px] shadow-sm" dir="auto">
                <p className="whitespace-pre-wrap">{preview || <span className="text-ink-muted">{t("bc.preview_empty")}</span>}</p>
                <p className="mt-1.5 text-[11px] text-ink-muted">{f.locale === "ar" ? "أرسل STOP لإلغاء الاشتراك." : "Reply STOP to unsubscribe."}</p>
                {f.button_text && <div className="mt-2 border-t border-line pt-2 text-center text-[13px] font-medium text-[#128C7E]">{f.button_text}</div>}
              </div>
            </div>
          </Card>
          {b && manage && (
            <Card title={t("bc.send")}>
              <div className="space-y-3 text-sm">
                <p><Badge tone={tone(b.status)}>{t(`bc.status.${b.status}` as Key)}</Badge></p>
                {(b.status === "draft" || b.status === "rejected") && (
                  <>
                    <p className="text-ink-muted">{t("bc.submit_hint")}</p>
                    <Button variant="primary" loading={act.isPending} onClick={() => act.mutate({ path: "submit" })}><Send className="size-4" />{t("bc.submit")}</Button>
                  </>
                )}
                {b.status === "approved" && (
                  <>
                    <Button variant="primary" loading={act.isPending} onClick={async () => {
                      if (await confirmDialog({ title: t("bc.send_now_title"), body: t("bc.send_now_body", { n: num(audience.data?.count ?? 0) }), confirmLabel: t("bc.send_now") }))
                        act.mutate({ path: "schedule", payload: { version: b.version } });
                    }}>{t("bc.send_now")}</Button>
                    <Field label={t("bc.schedule_at")}>
                      <Input type="datetime-local" value={when} onChange={(e) => setWhen(e.target.value)} />
                    </Field>
                    <Button disabled={!when} loading={act.isPending} onClick={() => act.mutate({ path: "schedule", payload: { version: b.version, scheduled_at: new Date(when).toISOString() } })}>{t("bc.schedule")}</Button>
                  </>
                )}
                {b.status === "scheduled" && (
                  <>
                    <p>{t("bc.scheduled_for", { date: date(b.scheduled_at!, { dateStyle: "medium", timeStyle: "short" }) })}</p>
                    <Button loading={act.isPending} onClick={() => act.mutate({ path: "cancel" })}>{t("bc.unschedule")}</Button>
                  </>
                )}
              </div>
            </Card>
          )}
        </div>
      </div>
    </Page>
  );
}

type WAReport = {
  conversations: number; chat_orders: number; chat_sales: string; cod_orders: number; cod_asked: number; cod_confirmed: number; cod_declined: number;
  cod_no_answer: number; shipped_confirmed: number; refused_confirmed: number; shipped_not_asked: number; refused_not_asked: number;
  broadcasts_sent: number; broadcast_messages: number;
};

const pct = (a: number, b: number) => (b > 0 ? `${Math.round((100 * a) / b)}%` : "—");

// WhatsAppResults: the last 30 days of WhatsApp (chats, COD confirmations,
// refused deliveries with and without confirmation).
function WhatsAppResults() {
  const { t, num, money } = useI18n();
  const { id, summary } = useStore();
  const q = useQuery({ queryKey: ["store", id, "whatsapp", "report"], enabled: !!id, queryFn: () => api<WAReport>(storePath(id!, "/whatsapp/report")) });
  const r = q.data;
  if (!r) return null;
  const cur = summary.data?.currency ?? "QAR";
  const tiles: [Key, string, string?][] = [
    ["wr.conversations", num(r.conversations)],
    ["wr.chat_orders", num(r.chat_orders), money(Number(r.chat_sales), cur)],
    ["wr.cod_confirmed", pct(r.cod_confirmed, r.cod_asked), t("wr.cod_of", { n: num(r.cod_asked) })],
    ["wr.refused", pct(r.refused_confirmed, r.shipped_confirmed), t("wr.refused_vs", { rate: pct(r.refused_not_asked, r.shipped_not_asked) })],
    ["wr.broadcasts", num(r.broadcast_messages), t("wr.broadcasts_n", { n: num(r.broadcasts_sent) })],
  ];
  return (
    <Card title={t("wr.title")} className="mb-5">
      <dl className="grid grid-cols-2 gap-4 sm:grid-cols-5">
        {tiles.map(([k, v, sub]) => (
          <div key={k}><dt className="text-xs text-ink-muted">{t(k)}</dt><dd className="text-xl font-semibold num">{v}</dd>{sub && <dd className="text-xs text-ink-muted">{sub}</dd>}</div>
        ))}
      </dl>
    </Card>
  );
}
