// Marketing › Campaigns (specs 27 §3): email campaigns to subscribed
// customers, built with blocks, sent now or scheduled, with results.
import { useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { CalendarClock, Copy, Mail, Plus, Send, Trash2, Users, XCircle } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { major } from "../../lib/orders";
import { useSegments } from "../../lib/customers";
import { cleanContent, type Audience, type Campaign, type Content } from "../../lib/marketing";
import { Badge, Banner, Button, Card, confirmDialog, EmptyState, ErrorState, Field, fieldError, Input, Modal, Page, Select, Skeleton, useToast } from "../../components/ui";
import { EmailEditor, newBlock, type EmailValue } from "./EmailEditor";
import { MarketingTabs } from "./Marketing";
import type { Key } from "../../locales/en";

const statusTone = { draft: undefined, scheduled: "info", sending: "warning", sent: "success", cancelled: "critical" } as const;

export function CampaignStatus({ c }: { c: Pick<Campaign, "status"> }) {
  const { t } = useI18n();
  return <Badge tone={statusTone[c.status]}>{t(`mkt.status.${c.status}` as Key)}</Badge>;
}

export const langName = (l: string, ui: string) => new Intl.DisplayNames([ui], { type: "language" }).of(l) ?? l;

const pct = (n: number, d: number) => (d > 0 ? `${Math.round((1000 * n) / d) / 10}%` : "—");

export function CampaignList() {
  const { t, date, money, num } = useI18n();
  const { id, handle, can, summary } = useStore();
  const navigate = useNavigate();
  const cur = summary.data?.currency ?? "QAR";
  const q = useQuery({ queryKey: ["store", id, "campaigns"], enabled: !!id,
    queryFn: () => api<{ data: Campaign[] }>(storePath(id!, "/campaigns")).then((r) => r.data) });
  const create = can("marketing.manage") && (
    <Link to="/store/$handle/marketing/campaigns/new" params={{ handle }}><Button variant="primary"><Plus className="size-4" />{t("mkt.new_campaign")}</Button></Link>
  );
  return (
    <Page title={t("mkt.campaigns")} actions={create}>
      <MarketingTabs />
      {q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : !q.data ? <Card><Skeleton lines={6} /></Card> : q.data.length === 0 ? (
        <Card><EmptyState icon={<Mail className="size-5" />} title={t("mkt.no_campaigns")} body={t("mkt.no_campaigns_body")} action={create || undefined} /></Card>
      ) : (
        <Card className="overflow-hidden">
          <div className="-m-5 overflow-x-auto">
            <table className="data-table w-full text-sm">
              <thead className="hidden bg-muted/60 text-xs text-ink-muted md:table-header-group">
                <tr>
                  <th className="px-4 py-2 text-start font-medium">{t("mkt.col.campaign")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("mkt.col.status")}</th>
                  <th className="px-3 py-2 text-end font-medium">{t("mkt.col.sent")}</th>
                  <th className="px-3 py-2 text-end font-medium">{t("mkt.col.open_rate")}</th>
                  <th className="px-3 py-2 text-end font-medium">{t("mkt.col.click_rate")}</th>
                  <th className="px-4 py-2 text-end font-medium">{t("mkt.col.sales")}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {q.data.map((c) => (
                  <tr key={c.id} className="cursor-pointer hover:bg-muted/50" onClick={() => navigate({ to: "/store/$handle/marketing/campaigns/$campaignId", params: { handle, campaignId: c.id } })}>
                    <td className="px-4 py-2.5"><div className="font-medium">{c.name}</div>
                      <div className="text-xs text-ink-muted">{c.status === "scheduled" && c.scheduled_at ? t("mkt.scheduled_for", { when: date(c.scheduled_at, { dateStyle: "medium", timeStyle: "short" }) })
                        : c.sent_at ? t("mkt.sent_on", { when: date(c.sent_at) }) : t("mkt.edited", { when: date(c.updated_at) })}</div></td>
                    <td className="px-3 py-2.5"><CampaignStatus c={c} /></td>
                    <td className="px-3 py-2.5 text-end tabular-nums">{num(c.stats.sent)}</td>
                    <td className="px-3 py-2.5 text-end tabular-nums">{pct(c.stats.opened, c.stats.sent)}</td>
                    <td className="px-3 py-2.5 text-end tabular-nums">{pct(c.stats.clicked, c.stats.sent)}</td>
                    <td className="px-4 py-2.5 text-end tabular-nums">{money(major(c.stats.sales, cur), cur)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}
    </Page>
  );
}

type Draft = EmailValue & { name: string; segment_id: string | null; exclude_recent_days: number };

export function CampaignEditor() {
  const { t, date, money, num, locale } = useI18n();
  const { id, handle, can, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();
  const { campaignId } = useParams({ strict: false }) as { campaignId?: string };
  const isNew = !campaignId;
  const q = useQuery({ queryKey: ["store", id, "campaign", campaignId], enabled: !!id && !isNew,
    queryFn: () => api<Campaign>(storePath(id!, `/campaigns/${campaignId}`)),
    refetchInterval: (query) => (query.state.data?.status === "sending" ? 5000 : false) });
  const c = q.data;
  const [d, setD] = useState<Draft | null>(null);
  useEffect(() => {
    if (isNew && !d && summary.data) {
      setD({ name: "", subject: "", preheader: "", locale: summary.data.primary_locale, segment_id: null, exclude_recent_days: 0,
        content: { style: {}, blocks: [newBlock("header", t), newBlock("heading", t), newBlock("text", t), newBlock("button", t)] } });
    }
    if (c) setD({ name: c.name, subject: c.subject, preheader: c.preheader, locale: c.locale, segment_id: c.segment_id, exclude_recent_days: c.exclude_recent_days, content: c.content });
  }, [c, isNew, summary.data]); // eslint-disable-line react-hooks/exhaustive-deps
  const editable = can("marketing.manage") && (isNew || c?.status === "draft" || c?.status === "scheduled");
  const body = () => ({ ...d!, content: cleanContent(d!.content) as Content, version: c?.version ?? 0 });
  const save = useMutation({
    mutationFn: () => isNew ? api<Campaign>(storePath(id!, "/campaigns"), { method: "POST", body: body() })
      : api<Campaign>(storePath(id!, `/campaigns/${campaignId}`), { method: "PUT", body: body() }),
    onSuccess: (out) => {
      qc.setQueryData(["store", id, "campaign", out.id], out);
      void qc.invalidateQueries({ queryKey: ["store", id, "campaigns"] });
      toast(t("common.saved"));
      if (isNew) void navigate({ to: "/store/$handle/marketing/campaigns/$campaignId", params: { handle, campaignId: out.id }, replace: true });
    },
  });
  const action = useMutation({
    mutationFn: (a: "cancel" | "duplicate" | "delete") => a === "delete" ? api(storePath(id!, `/campaigns/${campaignId}`), { method: "DELETE" })
      : api<Campaign>(storePath(id!, `/campaigns/${campaignId}/${a}`), { method: "POST" }),
    onSuccess: (out, a) => {
      void qc.invalidateQueries({ queryKey: ["store", id, "campaigns"] });
      if (a === "delete") void navigate({ to: "/store/$handle/marketing/campaigns", params: { handle } });
      else if (a === "duplicate") void navigate({ to: "/store/$handle/marketing/campaigns/$campaignId", params: { handle, campaignId: (out as Campaign).id } });
      else qc.setQueryData(["store", id, "campaign", campaignId], out);
    },
    onError: (e) => toast((e as Error).message, true),
  });
  const [scheduling, setScheduling] = useState(false);
  const back = <Link to="/store/$handle/marketing/campaigns" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-muted" aria-label={t("mkt.campaigns")}>←</Link>;
  if (q.isError) return <Page title={t("mkt.campaigns")} back={back}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!d) return <Page title="…" back={back}><Card><Skeleton lines={8} /></Card></Page>;
  const cur = summary.data?.currency ?? "QAR";
  const err = save.error;
  return (
    <Page sticky back={back} title={<span className="flex items-center gap-3">{c?.name || t("mkt.new_campaign")}{c && <CampaignStatus c={c} />}</span>}
      actions={<div className="flex flex-wrap gap-2">
        {c && can("marketing.manage") && <Button onClick={() => action.mutate("duplicate")}><Copy className="size-4" />{t("mkt.duplicate")}</Button>}
        {c && can("marketing.manage") && (c.status === "scheduled" || c.status === "sending") && <Button onClick={async () => {
          if (await confirmDialog({ title: t("mkt.cancel_campaign"), body: t(c.status === "sending" ? "mkt.stop_body" : "mkt.unschedule_body"), tone: "critical", confirmLabel: t("mkt.cancel_campaign") })) action.mutate("cancel");
        }}><XCircle className="size-4" />{t(c.status === "sending" ? "mkt.stop" : "mkt.unschedule")}</Button>}
        {c && can("marketing.manage") && c.status !== "sending" && <Button variant="plain" aria-label={t("common.delete")} onClick={async () => {
          if (await confirmDialog({ title: t("mkt.delete_campaign"), body: t("mkt.delete_campaign_body"), tone: "critical", confirmLabel: t("common.delete") })) action.mutate("delete");
        }}><Trash2 className="size-4 text-danger" /></Button>}
        {editable && <Button loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>}
        {editable && c && <Button variant="primary" onClick={() => setScheduling(true)}><Send className="size-4" />{t("mkt.review_send")}</Button>}
      </div>}>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      {c?.error && c.status === "draft" && <Banner tone="warning">{t(`mkt.error.${c.error}` as Key)}</Banner>}
      {c && (c.status === "sent" || c.status === "sending" || c.status === "cancelled") && (
        <Card title={t("mkt.results")}>
          <div className="grid grid-cols-2 gap-4 sm:grid-cols-4">
            <Stat label={t("mkt.stat.delivered")} value={num(c.stats.sent)} sub={c.stats.queued ? t("mkt.stat.queued", { n: num(c.stats.queued) }) : undefined} />
            <Stat label={t("mkt.stat.opened")} value={pct(c.stats.opened, c.stats.sent)} sub={num(c.stats.opened)} />
            <Stat label={t("mkt.stat.clicked")} value={pct(c.stats.clicked, c.stats.sent)} sub={num(c.stats.clicked)} />
            <Stat label={t("mkt.stat.sales")} value={money(major(c.stats.sales, cur), cur)} sub={t("mkt.stat.orders", { n: num(c.stats.orders) })} />
          </div>
          <p className="mt-4 text-[13px] text-ink-muted">{t("mkt.results_note", { unsub: num(c.stats.unsubscribed), failed: num(c.stats.failed + c.stats.suppressed) })}</p>
        </Card>
      )}
      <Card>
        <div className="grid gap-4 md:grid-cols-2">
          <Field label={t("mkt.campaign_name")} hint={t("mkt.campaign_name_hint")} error={fieldError(err, "name")}>
            <Input value={d.name} disabled={!editable} maxLength={200} onChange={(e) => setD({ ...d, name: e.target.value })} />
          </Field>
          <Field label={t("mkt.language")} error={fieldError(err, "locale")}>
            <Select value={d.locale} disabled={!editable} onChange={(e) => setD({ ...d, locale: e.target.value })}>
              {(summary.data?.enabled_locales ?? ["en"]).map((l) => <option key={l} value={l}>{langName(l, locale)}</option>)}
            </Select>
          </Field>
        </div>
      </Card>
      <AudienceCard d={d} setD={setD} disabled={!editable} errors={err} />
      <EmailEditor value={d} onChange={(v) => setD({ ...d, ...v })} disabled={!editable} errors={err} />
      {scheduling && c && <ScheduleModal c={c} draft={d} onClose={() => setScheduling(false)} saveFirst={() => save.mutateAsync()} />}
      {c?.sent_at && <p className="text-center text-xs text-ink-subtle">{t("mkt.sent_on", { when: date(c.sent_at, { dateStyle: "medium", timeStyle: "short" }) })}</p>}
    </Page>
  );
}

function Stat({ label, value, sub }: { label: string; value: string; sub?: string }) {
  return <div><div className="text-xs text-ink-muted">{label}</div><div className="mt-1 text-xl font-semibold tabular-nums">{value}</div>{sub && <div className="text-xs text-ink-subtle">{sub}</div>}</div>;
}

function useAudience(segmentId: string | null, exclude: number) {
  const { id } = useStore();
  return useQuery({ queryKey: ["store", id, "audience", segmentId, exclude], enabled: !!id, placeholderData: (p) => p,
    queryFn: () => api<Audience>(storePath(id!, `/marketing/audience?${new URLSearchParams({ ...(segmentId ? { segment_id: segmentId } : {}), exclude_recent_days: String(exclude) })}`)) });
}

function AudienceCard({ d, setD, disabled, errors }: { d: Draft; setD: (d: Draft) => void; disabled: boolean; errors: unknown }) {
  const { t, num } = useI18n();
  const { id } = useStore();
  const segments = useSegments(id);
  const aud = useAudience(d.segment_id, d.exclude_recent_days);
  return (
    <Card title={<span className="inline-flex items-center gap-2"><Users className="size-4" />{t("mkt.audience")}</span>} description={t("mkt.audience_hint")}>
      <div className="grid gap-4 md:grid-cols-2">
        <Field label={t("mkt.send_to")} error={fieldError(errors, "segment_id")}>
          <Select value={d.segment_id ?? ""} disabled={disabled} onChange={(e) => setD({ ...d, segment_id: e.target.value || null })}>
            <option value="">{t("mkt.all_subscribers")}</option>
            {segments.data?.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
          </Select>
        </Field>
        <Field label={t("mkt.exclude_recent")} hint={t("mkt.exclude_recent_hint")}>
          <Select value={String(d.exclude_recent_days)} disabled={disabled} onChange={(e) => setD({ ...d, exclude_recent_days: Number(e.target.value) })}>
            {[0, 3, 7, 14, 30, 60, 90].map((n) => <option key={n} value={n}>{n === 0 ? t("mkt.exclude_none") : t("mkt.exclude_days", { n: String(n) })}</option>)}
          </Select>
        </Field>
      </div>
      {aud.data && (
        <p className="mt-3 text-sm">
          <span className="font-semibold">{t("mkt.audience_count", { n: num(aud.data.count) })}</span>{" "}
          <span className="text-ink-muted">{t("mkt.audience_of", { n: num(aud.data.subscribed) })}</span>
          {aud.data.limit > 0 && <span className="block text-xs text-ink-muted">{t("mkt.quota_left", { n: num(Math.max(0, aud.data.limit - aud.data.used)), limit: num(aud.data.limit) })}</span>}
        </p>
      )}
    </Card>
  );
}

function ScheduleModal({ c, draft, onClose, saveFirst }: { c: Campaign; draft: Draft; onClose: () => void; saveFirst: () => Promise<Campaign> }) {
  const { t, num } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [when, setWhen] = useState<"now" | "later">(c.scheduled_at ? "later" : "now");
  const [at, setAt] = useState(() => {
    const base = c.scheduled_at ? new Date(c.scheduled_at) : new Date(Date.now() + 3600_000);
    const off = base.getTimezoneOffset() * 60_000;
    return new Date(base.getTime() - off).toISOString().slice(0, 16);
  });
  const aud = useAudience(draft.segment_id, draft.exclude_recent_days);
  const go = useMutation({
    mutationFn: async () => {
      const saved = await saveFirst();
      return api<Campaign>(storePath(id!, `/campaigns/${c.id}/schedule`), { method: "POST", body: {
        version: saved.version, scheduled_at: when === "later" ? new Date(at).toISOString() : null } });
    },
    onSuccess: (out) => {
      qc.setQueryData(["store", id, "campaign", c.id], out);
      void qc.invalidateQueries({ queryKey: ["store", id, "campaigns"] });
      toast(t(when === "now" ? "mkt.sending_now" : "mkt.scheduled"));
      onClose();
    },
  });
  return (
    <Modal open title={t("mkt.review_send")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={go.isPending} onClick={() => go.mutate()}>{when === "now" ? <><Send className="size-4" />{t("mkt.send_now")}</> : <><CalendarClock className="size-4" />{t("mkt.schedule")}</>}</Button></>}>
      {go.error && <Banner tone="critical">{go.error.message}</Banner>}
      <dl className="mb-4 space-y-1.5 text-sm">
        <div className="flex justify-between gap-3"><dt className="text-ink-muted">{t("mkt.subject")}</dt><dd className="truncate font-medium">{draft.subject || "—"}</dd></div>
        <div className="flex justify-between gap-3"><dt className="text-ink-muted">{t("mkt.audience")}</dt><dd className="font-medium">{aud.data ? t("mkt.audience_count", { n: num(aud.data.count) }) : "…"}</dd></div>
      </dl>
      <div className="space-y-2">
        <label className="flex items-center gap-2 text-sm"><input type="radio" checked={when === "now"} onChange={() => setWhen("now")} />{t("mkt.send_now")}</label>
        <label className="flex items-center gap-2 text-sm"><input type="radio" checked={when === "later"} onChange={() => setWhen("later")} />{t("mkt.schedule_later")}</label>
        {when === "later" && (
          <Field label={t("mkt.send_at")} hint={t("mkt.send_at_hint")} error={fieldError(go.error, "scheduled_at")}>
            <Input type="datetime-local" value={at} onChange={(e) => setAt(e.target.value)} />
          </Field>
        )}
      </div>
      <p className="mt-4 text-[13px] text-ink-muted">{t("mkt.compliance_note")}</p>
    </Modal>
  );
}
