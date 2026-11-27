// Insights › Analytics (specs 26): the dashboard, the report library, a
// report viewer with export and schedules, and live view.
import { useEffect, useMemo, useState } from "react";
import { Link, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Activity, ArrowDownRight, ArrowUpRight, CalendarClock, Download, Gauge, Radio } from "lucide-react";
import { api, download, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { useStoreEvents } from "../../lib/realtime";
import { Badge, Banner, Button, Card, ErrorState, Field, Input, Modal, Page, Select, Skeleton, cx, useToast } from "../../components/ui";
import { BarList, Funnel, LineChart } from "../../components/charts";
import type { Key } from "../../locales/en";
import { SampleReportsNotice } from "../../components/SampleData";

type Metric = { value: number; compare: number | null; change: number | null };
type Row = { key: string; label?: string; count: number; value: number };
type Dashboard = {
  range: { from: string; to: string }; compare: { from: string; to: string }; currency: string; decimals: number;
  metrics: Record<string, Metric>; series: { day: string; sales: number; orders: number; sessions: number }[];
  series_previous: { day: string; sales: number; orders: number; sessions: number }[]; funnel: Row[];
  top_products: Row[]; by_channel: Row[]; by_device: Row[]; by_country: Row[]; by_referrer: Row[]; landing_pages: Row[];
  top_searches: Row[]; marketing: Row[]; speed: { samples: number; score: number | null; lcp: number | null; inp: number | null; cls: number | null; ttfb: number | null };
};
export type Column = { key: string; type: "text" | "money" | "int" | "number" | "percent" | "date" | "hours" | "days" };
export type ReportDef = { key: string; category: string; columns: Column[]; group_by?: string[]; chart: "line" | "bar" | "none" };
type Result = { report: ReportDef; range: { from: string; to: string }; group_by?: string; currency: string; rows: (string | number | null)[][]; totals: (number | null)[] };

const iso = (d: Date) => d.toISOString().slice(0, 10);
export const PRESETS = ["today", "yesterday", "last_7_days", "last_30_days", "last_90_days", "this_month", "last_month", "this_year"] as const;
type Preset = (typeof PRESETS)[number];

export function presetRange(p: Preset): { from: string; to: string } {
  const now = new Date();
  const today = new Date(Date.UTC(now.getFullYear(), now.getMonth(), now.getDate()));
  const days = (n: number) => new Date(today.getTime() - n * 864e5);
  switch (p) {
    case "today": return { from: iso(today), to: iso(today) };
    case "yesterday": return { from: iso(days(1)), to: iso(days(1)) };
    case "last_7_days": return { from: iso(days(6)), to: iso(today) };
    case "last_90_days": return { from: iso(days(89)), to: iso(today) };
    case "this_month": return { from: iso(new Date(Date.UTC(now.getFullYear(), now.getMonth(), 1))), to: iso(today) };
    case "last_month": return { from: iso(new Date(Date.UTC(now.getFullYear(), now.getMonth() - 1, 1))), to: iso(new Date(Date.UTC(now.getFullYear(), now.getMonth(), 0))) };
    case "this_year": return { from: iso(new Date(Date.UTC(now.getFullYear(), 0, 1))), to: iso(today) };
  }
  return { from: iso(days(29)), to: iso(today) };
}

// RangePicker: presets plus custom dates, one row above the charts.
export function RangePicker({ value, onChange }: { value: { from: string; to: string; preset: string }; onChange: (v: { from: string; to: string; preset: string }) => void }) {
  const { t } = useI18n();
  return (
    <div className="flex flex-wrap items-center gap-2">
      <Select aria-label={t("an.range")} value={value.preset} className="w-auto" onChange={(e) => {
        const p = e.target.value;
        if (p === "custom") onChange({ ...value, preset: "custom" });
        else onChange({ ...presetRange(p as Preset), preset: p });
      }}>
        {PRESETS.map((p) => <option key={p} value={p}>{t(`an.preset.${p}` as Key)}</option>)}
        <option value="custom">{t("an.preset.custom")}</option>
      </Select>
      {value.preset === "custom" && <>
        <Input type="date" aria-label={t("an.from")} className="w-auto" value={value.from} max={value.to} onChange={(e) => onChange({ ...value, from: e.target.value })} />
        <Input type="date" aria-label={t("an.to")} className="w-auto" value={value.to} min={value.from} onChange={(e) => onChange({ ...value, to: e.target.value })} />
      </>}
    </div>
  );
}

export function useRange(initial: Preset = "last_30_days") {
  const [range, setRange] = useState(() => {
    const q = new URLSearchParams(location.search);
    if (q.get("from") && q.get("to")) return { from: q.get("from")!, to: q.get("to")!, preset: "custom" };
    return { ...presetRange(initial), preset: initial as string };
  });
  return [range, setRange] as const;
}

// textValue: a text cell holding a code (a customer's cancel reason) shows
// its label when the admin has one ("an.v.<column>.<value>").
function textValue(v: unknown, c: Column, t: (key: Key) => string): string | undefined {
  if (c.type !== "text" || typeof v !== "string" || !/^[a-z_]+$/.test(v)) return undefined;
  const key = `an.v.${c.key}.${v}` as Key;
  const label = t(key);
  return label === key ? undefined : label;
}

export function formatValue(v: unknown, type: Column["type"], currency: string, t: ReturnType<typeof useI18n>) {
  if (v === null || v === undefined || v === "") return "—";
  const n = Number(v);
  switch (type) {
    case "money": return t.money(n, currency);
    case "int": return t.num(n);
    case "percent": return `${t.num(n)}%`;
    case "number": return t.num(n);
    case "hours": return `${t.num(n)} h`;
    case "days": return `${t.num(n)} d`;
    case "date": return t.date(String(v), { dateStyle: "medium" });
  }
  return String(v);
}

function Change({ m }: { m: Metric }) {
  if (m.change === null || m.change === undefined) return null;
  const up = m.change >= 0;
  return (
    <span className={cx("inline-flex items-center gap-0.5 text-xs font-medium", up ? "text-success" : "text-danger")}>
      {up ? <ArrowUpRight className="size-3" /> : <ArrowDownRight className="size-3" />}{Math.abs(m.change)}%
    </span>
  );
}

const CARDS: { key: string; kind: "money" | "int" | "percent" }[] = [
  { key: "total_sales", kind: "money" }, { key: "orders", kind: "int" }, { key: "average_order_value", kind: "money" }, { key: "sessions", kind: "int" },
  { key: "conversion_rate", kind: "percent" }, { key: "returning_customer_rate", kind: "percent" }, { key: "net_sales", kind: "money" }, { key: "returns", kind: "money" },
];

export function AnalyticsDashboard() {
  const i = useI18n();
  const { t, num, money } = i;
  const { id, handle } = useStore();
  const [range, setRange] = useRange();
  const q = useQuery({ queryKey: ["store", id, "analytics", "dashboard", range.from, range.to], enabled: !!id, placeholderData: (p) => p,
    queryFn: () => api<Dashboard>(storePath(id!, `/analytics/dashboard?from=${range.from}&to=${range.to}`)) });
  const d = q.data;
  const fmt = (kind: string, v: number) => (kind === "money" ? money(v, d?.currency ?? "QAR") : kind === "percent" ? `${num(v)}%` : num(v));
  const points = useMemo(() => d?.series.map((p, k) => ({ label: i.date(p.day, { month: "short", day: "numeric" }), value: p.sales, compare: d.series_previous[k]?.sales })) ?? [], [d, i]);
  const rows = (list: Row[] | undefined, money?: boolean) => (list ?? []).map((r) => ({ key: r.key, label: r.label || r.key, value: money ? r.value : r.count }));
  return (
    <Page title={t("an.title")} actions={<div className="flex gap-2">
      <Link to="/store/$handle/analytics/live" params={{ handle }}><Button><Radio className="size-4" />{t("an.live")}</Button></Link>
      <Link to="/store/$handle/analytics/reports" params={{ handle }}><Button>{t("an.reports")}</Button></Link>
    </div>}>
      <RangePicker value={range} onChange={setRange} />
      <SampleReportsNotice />
      {q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : !d ? <Card><Skeleton lines={8} /></Card> : <>
        <p className="-mt-2 text-xs text-ink-muted">{t("an.compared", { from: i.date(d.compare.from), to: i.date(d.compare.to) })}</p>
        <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
          {CARDS.map((c) => {
            const m = d.metrics[c.key];
            return (
              <Card key={c.key}>
                <div className="text-xs text-ink-muted">{t(`an.metric.${c.key}` as Key)}</div>
                <div className="mt-1 flex items-baseline gap-2"><span className="text-xl font-semibold tabular-nums">{fmt(c.kind, m?.value ?? 0)}</span>{m && <Change m={m} />}</div>
              </Card>
            );
          })}
        </div>
        <Card title={t("an.sales_over_time")}>
          <LineChart points={points} format={(n) => money(n, d.currency)} label={t("an.this_period")} compareLabel={t("an.previous_period")} />
        </Card>
        <Card title={t("an.funnel")} description={t("an.funnel_hint")}>
          <Funnel num={num} steps={d.funnel.map((f) => ({ label: t(`an.funnel.${f.key}` as Key), count: f.count }))} />
        </Card>
        <div className="grid gap-4 lg:grid-cols-2">
          <Card title={t("an.top_products")}><BarList rows={rows(d.top_products, true).map((r) => ({ ...r, label: d.top_products.find((x) => x.key === r.key)?.label || "—" }))}
            format={(n) => money(n, d.currency)} empty={t("an.no_data")} /></Card>
          <Card title={t("an.by_channel")}><BarList rows={rows(d.by_channel).map((r) => ({ ...r, label: t(`an.channel.${r.key}` as Key) }))} format={num} empty={t("an.no_data")} /></Card>
          <Card title={t("an.by_device")}><BarList rows={rows(d.by_device).map((r) => ({ ...r, label: t(`an.device.${r.key || "other"}` as Key) }))} format={num} empty={t("an.no_data")} /></Card>
          <Card title={t("an.by_country")}><BarList rows={rows(d.by_country)} format={num} empty={t("an.no_data")} /></Card>
          <Card title={t("an.by_referrer")}><BarList rows={rows(d.by_referrer)} format={num} empty={t("an.no_data")} /></Card>
          <Card title={t("an.landing_pages")}><BarList rows={rows(d.landing_pages)} format={num} empty={t("an.no_data")} /></Card>
          <Card title={t("an.top_searches")}><BarList rows={rows(d.top_searches)} format={num} empty={t("an.no_data")} /></Card>
          <Card title={t("an.marketing")}><BarList rows={rows(d.marketing, true)} format={(n) => money(n, d.currency)} empty={t("an.no_campaigns")} /></Card>
        </div>
        <SpeedCard s={d.speed} />
      </>}
    </Page>
  );
}

function SpeedCard({ s }: { s: Dashboard["speed"] }) {
  const { t, num } = useI18n();
  const tone = s.score === null ? undefined : s.score >= 90 ? "success" : s.score >= 50 ? "warning" : "critical";
  return (
    <Card title={<span className="inline-flex items-center gap-2"><Gauge className="size-4" />{t("an.speed")}</span>} description={t("an.speed_hint")}>
      {!s.samples ? <p className="text-sm text-ink-muted">{t("an.speed_none")}</p> : (
        <div className="flex flex-wrap items-center gap-6 text-sm">
          <div><div className="text-3xl font-semibold tabular-nums">{s.score ?? "—"}</div><Badge tone={tone}>{t(s.score !== null && s.score >= 90 ? "an.speed_good" : s.score !== null && s.score >= 50 ? "an.speed_ok" : "an.speed_poor")}</Badge></div>
          {([["lcp", "ms"], ["inp", "ms"], ["cls", ""], ["ttfb", "ms"]] as const).map(([k, u]) => (
            <div key={k}><div className="text-xs uppercase text-ink-muted">{k}</div><div className="font-medium tabular-nums">{s[k] === null ? "—" : `${num(Math.round((s[k] as number) * (k === "cls" ? 1000 : 1)) / (k === "cls" ? 1000 : 1))}${u}`}</div></div>
          ))}
          <div className="text-xs text-ink-subtle">{t("an.speed_samples", { n: num(s.samples) })}</div>
        </div>
      )}
    </Card>
  );
}

// ---------- report library ----------

const CATEGORIES = ["sales", "finance", "orders", "customers", "inventory", "behavior", "marketing"];

export function ReportsLibrary() {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const [q, setQ] = useState("");
  const list = useQuery({ queryKey: ["store", id, "analytics", "reports"], enabled: !!id,
    queryFn: () => api<{ data: ReportDef[] }>(storePath(id!, "/analytics/reports")).then((r) => r.data) });
  const back = <Link to="/store/$handle/analytics" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-muted" aria-label={t("an.title")}>←</Link>;
  return (
    <Page title={t("an.reports")} back={back}>
      <Input type="search" className="max-w-sm" placeholder={t("an.search_reports")} aria-label={t("an.search_reports")} value={q} onChange={(e) => setQ(e.target.value)} />
      {!list.data ? <Card><Skeleton lines={8} /></Card> : (
        <div className="grid gap-4 md:grid-cols-2">
          {CATEGORIES.map((cat) => {
            const items = list.data.filter((r) => r.category === cat && (!q || t(`an.report.${r.key}` as Key).toLowerCase().includes(q.toLowerCase())));
            if (!items.length) return null;
            return (
              <Card key={cat} title={t(`an.category.${cat}` as Key)}>
                <ul className="-my-1 divide-y divide-line">
                  {items.map((r) => (
                    <li key={r.key}><Link to="/store/$handle/analytics/reports/$reportKey" params={{ handle, reportKey: r.key }} className="block py-2 text-sm font-medium text-ink hover:text-brand">
                      {t(`an.report.${r.key}` as Key)}</Link></li>
                  ))}
                </ul>
              </Card>
            );
          })}
        </div>
      )}
    </Page>
  );
}

export function ReportView() {
  const i = useI18n();
  const { t } = i;
  const { id, handle } = useStore();
  const toast = useToast();
  const { reportKey } = useParams({ strict: false }) as { reportKey: string };
  const [range, setRange] = useRange();
  const [group, setGroup] = useState(new URLSearchParams(location.search).get("group_by") ?? "");
  const [scheduling, setScheduling] = useState(false);
  const q = useQuery({ queryKey: ["store", id, "analytics", "report", reportKey, range.from, range.to, group], enabled: !!id, placeholderData: (p) => p,
    queryFn: () => api<Result>(storePath(id!, `/analytics/reports/${reportKey}?from=${range.from}&to=${range.to}&group_by=${group}`)) });
  useEffect(() => { if (q.data?.group_by && !group) setGroup(q.data.group_by); }, [q.data?.group_by, group]);
  const res = q.data;
  const back = <Link to="/store/$handle/analytics/reports" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-muted" aria-label={t("an.reports")}>←</Link>;
  const exportAs = async (format: "csv" | "xlsx") => {
    try {
      await download(storePath(id!, `/analytics/reports/${reportKey}/export?from=${range.from}&to=${range.to}&group_by=${group}&format=${format}`), `${reportKey}.${format}`);
    } catch (e) { toast((e as Error).message, true); }
  };
  const chartCol = res?.report.columns.findIndex((c, k) => k > 0 && (c.type === "money" || c.type === "int")) ?? -1;
  return (
    <Page title={t(`an.report.${reportKey}` as Key)} back={back} actions={<div className="flex gap-2">
      <Button onClick={() => setScheduling(true)}><CalendarClock className="size-4" />{t("an.schedule")}</Button>
      <Button onClick={() => void exportAs("csv")}><Download className="size-4" />CSV</Button>
      <Button onClick={() => void exportAs("xlsx")}><Download className="size-4" />Excel</Button>
    </div>}>
      <SampleReportsNotice />
      <div className="flex flex-wrap items-center gap-2">
        <RangePicker value={range} onChange={setRange} />
        {res?.report.group_by && (
          <Select aria-label={t("an.group_by")} className="w-auto" value={group} onChange={(e) => setGroup(e.target.value)}>
            {res.report.group_by.map((g) => <option key={g} value={g}>{t(`an.group.${g}` as Key)}</option>)}
          </Select>
        )}
      </div>
      {q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : !res ? <Card><Skeleton lines={8} /></Card> : <>
        {res.report.chart !== "none" && chartCol > 0 && res.rows.length > 0 && (
          <Card>
            {res.report.chart === "line" ? (
              <LineChart label={t(`an.col.${res.report.columns[chartCol].key}` as Key)}
                points={res.rows.map((r) => ({ label: res.report.columns[0].type === "date" ? i.date(String(r[0]), { month: "short", day: "numeric" }) : String(r[0]), value: Number(r[chartCol] ?? 0) }))}
                format={(n) => formatValue(n, res.report.columns[chartCol].type, res.currency, i)} />
            ) : (
              <BarList rows={res.rows.slice(0, 10).map((r, k) => ({ key: String(k), label: String(r[0] ?? "—"), value: Number(r[chartCol] ?? 0) }))}
                format={(n) => formatValue(n, res.report.columns[chartCol].type, res.currency, i)} empty={t("an.no_data")} />
            )}
          </Card>
        )}
        <Card className="overflow-hidden">
          <div className="-m-5 overflow-x-auto">
            <table className="data-table w-full text-sm">
              <thead className="bg-subtle text-xs text-ink-muted"><tr>
                {res.report.columns.map((c, k) => <th key={c.key} className={cx("whitespace-nowrap px-3 py-2 font-medium", k === 0 ? "text-start" : "text-end")}>{t(`an.col.${c.key}` as Key)}</th>)}
              </tr></thead>
              <tbody className="divide-y divide-line">
                {res.rows.length === 0 && <tr><td colSpan={res.report.columns.length} className="p-6 text-center text-ink-muted">{t("an.no_data")}</td></tr>}
                {res.rows.map((r, k) => (
                  <tr key={k}>{r.map((v, j) => <td key={j} className={cx("whitespace-nowrap px-3 py-2", j === 0 ? "text-start" : "text-end tabular-nums")}>
                    {textValue(v, res.report.columns[j], t) ?? formatValue(v, res.report.columns[j].type, res.currency, i)}</td>)}</tr>
                ))}
              </tbody>
              {res.rows.length > 1 && res.totals.some((v) => v !== null) && (
                <tfoot className="border-t border-line-strong font-semibold"><tr>
                  {res.totals.map((v, j) => <td key={j} className={cx("px-3 py-2", j === 0 ? "text-start" : "text-end tabular-nums")}>{j === 0 ? t("an.total") : v === null ? "" : formatValue(v, res.report.columns[j].type, res.currency, i)}</td>)}
                </tr></tfoot>
              )}
            </table>
          </div>
        </Card>
        <p className="text-xs text-ink-subtle">{res.report.columns.some((c) => c.type === "money") && t("an.money_note", { currency: res.currency })}</p>
      </>}
      {scheduling && <ScheduleModal report={reportKey} onClose={() => setScheduling(false)} />}
    </Page>
  );
}

function ScheduleModal({ report, onClose }: { report: string; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const qc = useQueryClient();
  const [f, setF] = useState({ period: "last_7_days", frequency: "weekly", recipients: "" });
  const save = useMutation({
    mutationFn: () => api(storePath(id!, "/analytics/schedules"), { body: { report, period: f.period, frequency: f.frequency,
      recipients: f.recipients.split(/[\s,;]+/).filter(Boolean) } }),
    onSuccess: () => { toast(t("an.scheduled")); void qc.invalidateQueries({ queryKey: ["store", id, "analytics", "schedules"] }); onClose(); },
  });
  return (
    <Modal open title={t("an.schedule_title")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("an.schedule")}</Button></>}>
      {save.error && <Banner tone="critical">{save.error.message}</Banner>}
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("an.frequency")}><Select value={f.frequency} onChange={(e) => setF({ ...f, frequency: e.target.value })}>
          {["daily", "weekly", "monthly"].map((x) => <option key={x} value={x}>{t(`an.frequency.${x}` as Key)}</option>)}</Select></Field>
        <Field label={t("an.period")}><Select value={f.period} onChange={(e) => setF({ ...f, period: e.target.value })}>
          {["yesterday", "last_7_days", "last_30_days", "last_month"].map((x) => <option key={x} value={x}>{t(`an.preset.${x}` as Key)}</option>)}</Select></Field>
      </div>
      <Field label={t("an.recipients")} hint={t("an.recipients_hint")}><Input value={f.recipients} onChange={(e) => setF({ ...f, recipients: e.target.value })} placeholder="owner@example.com" dir="ltr" /></Field>
    </Modal>
  );
}

// ---------- live view ----------

type Live = { visitors: number; carts: number; checkout: number; purchased: number; locations: Row[]; today: Record<string, Metric>; currency: string; updated_at: string };

export function LiveView() {
  const { t, num, money, date } = useI18n();
  const { id, handle } = useStore();
  const qc = useQueryClient();
  const key = ["store", id, "analytics", "live"];
  const q = useQuery({ queryKey: key, enabled: !!id, refetchInterval: 30_000, queryFn: () => api<Live>(storePath(id!, "/analytics/live")) });
  useStoreEvents(id ?? undefined, (ev) => { if (ev.type === "analytics.live") void qc.invalidateQueries({ queryKey: key }); });
  const l = q.data;
  const back = <Link to="/store/$handle/analytics" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-muted" aria-label={t("an.title")}>←</Link>;
  return (
    <Page title={t("an.live")} back={back} description={t("an.live_hint")}>
      {q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : !l ? <Card><Skeleton lines={6} /></Card> : <>
        <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
          {([["visitors", l.visitors], ["carts", l.carts], ["checkout", l.checkout], ["purchased", l.purchased]] as const).map(([k, v]) => (
            <Card key={k}><div className="flex items-center gap-1.5 text-xs text-ink-muted">{k === "visitors" && <Activity className="size-3.5 text-success" />}{t(`an.live.${k}` as Key)}</div>
              <div className="mt-1 text-2xl font-semibold tabular-nums">{num(v)}</div></Card>
          ))}
        </div>
        <div className="grid gap-4 lg:grid-cols-2">
          <Card title={t("an.live.today")}>
            <dl className="space-y-2 text-sm">
              {(["total_sales", "orders", "sessions"] as const).map((k) => (
                <div key={k} className="flex items-center justify-between"><dt className="text-ink-muted">{t(`an.metric.${k}` as Key)}</dt>
                  <dd className="flex items-center gap-2 font-medium tabular-nums">{k === "total_sales" ? money(l.today[k]?.value ?? 0, l.currency) : num(l.today[k]?.value ?? 0)}{l.today[k] && <Change m={l.today[k]} />}</dd></div>
              ))}
            </dl>
            <p className="mt-3 text-xs text-ink-subtle">{t("an.live.vs_yesterday")}</p>
          </Card>
          <Card title={t("an.live.locations")}><BarList rows={l.locations.map((r) => ({ key: r.key + r.label, label: [r.key, r.label].filter(Boolean).join(" · "), value: r.count }))} format={num} empty={t("an.live.nobody")} /></Card>
        </div>
        <p className="text-xs text-ink-subtle">{t("an.live.updated", { at: date(l.updated_at, { timeStyle: "medium" }) })}</p>
      </>}
    </Page>
  );
}
